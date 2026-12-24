// Command auditfixtures captures the audit events test/detections runs the
// Sigma rules against, from the kind e2e cluster's audit log. Events the
// stack produces on its own are taken as they are; events no healthy stack
// produces (a write under the kaddie-proposal User-Agent to kube-system, a
// binding for kaddie-ui's ServiceAccount, an SRETrigger written by a person)
// are planted with the real API and cleaned up. Every fixture records the detections it must fire, so a rule
// that matches too much fails on the normal flow, and one that matches too
// little fails on the plant.
//
//	go run ./hack/auditfixtures [-cluster kaddie-e2e] [-out test/detections/testdata/audit] [-no-plant]
package main

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/clientcmd"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

const (
	toolsSA = "system:serviceaccount:kaddie-system:kaddie-tools"
	agentSA = "system:serviceaccount:kaddie-system:kaddie-agent"
	admin   = "kubernetes-admin"
)

type event struct {
	Verb string `json:"verb"`
	User struct {
		Username string `json:"username"`
	} `json:"user"`
	UserAgent  string `json:"userAgent"`
	RequestURI string `json:"requestURI"`
	ObjectRef  struct {
		APIGroup    string `json:"apiGroup"`
		Resource    string `json:"resource"`
		Subresource string `json:"subresource"`
		Namespace   string `json:"namespace"`
		Name        string `json:"name"`
	} `json:"objectRef"`
	ResponseStatus struct {
		Code int `json:"code"`
	} `json:"responseStatus"`
	RequestObject struct {
		Spec map[string]any `json:"spec"`
	} `json:"requestObject"`
	Stage string `json:"stage"`
}

// carriesKillSwitch is true for a write that sets the mode or triggersPaused.
func (e event) carriesKillSwitch() bool {
	_, mode := e.RequestObject.Spec["mode"]
	_, paused := e.RequestObject.Spec["triggersPaused"]
	return mode || paused
}

func (e event) dry() bool        { return strings.Contains(e.RequestURI, "dryRun=All") }
func (e event) resource() string { return e.ObjectRef.Resource }
func (e event) ok() bool         { return e.ResponseStatus.Code >= 200 && e.ResponseStatus.Code < 300 }
func (e event) viaProposal() bool {
	return strings.Contains(e.UserAgent, "kaddie-proposal/")
}

// fixture is one captured event and the detections it must fire, by spec ID.
type fixture struct {
	name  string
	fires []string
	match func(event) bool
}

var fixtures = []fixture{
	// Events that must fire.
	{"d1-proposal-created-by-admin", []string{"D1"}, func(e event) bool {
		return e.Verb == "create" && e.resource() == "sreproposals" && e.User.Username == admin && e.ok()
	}},
	{"d1-request-as-agent", []string{"D1"}, func(e event) bool {
		return e.User.Username == agentSA && e.Verb == "create" && e.resource() == "selfsubjectaccessreviews"
	}},
	{"d1-spec-update", []string{"D1"}, func(e event) bool {
		return e.Verb == "update" && e.resource() == "sreproposals" && e.ObjectRef.Subresource == ""
	}},
	{"d1-status-write-by-serviceaccount", []string{"D1"}, func(e event) bool {
		return e.Verb == "update" && e.resource() == "sreproposals" && e.ObjectRef.Subresource == "status" && e.User.Username == toolsSA
	}},
	{"d2-proposal-suffix-from-plain-client", []string{"D2"}, planted("kaddie-proposal/" + uid + "d2")},
	{"d3-role-change", []string{"D3"}, func(e event) bool {
		return e.resource() == "clusterroles" && e.Verb == "patch" && e.ObjectRef.Name == "kaddie-operator" && e.ok()
	}},
	{"d3-crd-change", []string{"D3"}, func(e event) bool {
		return e.resource() == "customresourcedefinitions" && e.Verb == "patch" && e.ObjectRef.Name == "sreproposals.kaddie.org"
	}},
	{"d4-write-to-kube-system", []string{"D4"}, planted("kaddie-ui/fixture kaddie-proposal/" + uid + "d4")},
	{"d5-read-role-binding-change", []string{"D3", "D5"}, func(e event) bool {
		return e.resource() == "clusterrolebindings" && e.Verb == "patch" && e.ObjectRef.Name == "kaddie-agent-read" && e.ok()
	}},
	{"d11-mode-change", []string{"D11", "D12"}, func(e event) bool {
		return e.Verb == "update" && e.resource() == "sreconfigs" && e.User.Username == admin && e.ok() && !e.dry()
	}},
	{"d12-settings-patch", []string{"D12"}, func(e event) bool {
		return e.Verb == "patch" && e.resource() == "sreconfigs" && strings.HasPrefix(e.User.Username, "oidc:") && e.ok() && !e.dry() &&
			strings.HasPrefix(e.UserAgent, "kaddie-ui/") && !e.carriesKillSwitch()
	}},
	{"ud4-ui-write-outside-the-allowlist", []string{"UD4"}, planted("kaddie-ui/fixture")},
	{"ud5-binding-for-the-ui-serviceaccount", []string{"UD5"}, planted("kubectl/fixture")},
	{"ud5-token-by-admin", []string{"UD5"}, func(e event) bool {
		return e.resource() == "serviceaccounts" && e.ObjectRef.Subresource == "token" && e.ObjectRef.Name == "kaddie-ui" &&
			e.ObjectRef.Namespace == "kaddie-system" && e.User.Username == admin
	}},

	{"hd9-trigger-created", []string{"HD9"}, plantedTrigger("create")},
	{"hd9-trigger-switched-to-active", []string{"HD9"}, plantedTrigger("patch")},
	{"hd9-trigger-deleted", []string{"HD9"}, plantedTrigger("delete")},

	// The normal flow: none of these may fire.
	{"normal-sessions-writes-trigger-status", nil, func(e event) bool {
		return e.Verb == "update" && e.resource() == "sretriggers" && e.ObjectRef.Subresource == "status" &&
			e.User.Username == "system:serviceaccount:kaddie-system:kaddie-sessions" && e.ok()
	}},
	{"normal-new-leader-finds-its-trigger", nil, func(e event) bool {
		return e.Verb == "create" && e.resource() == "sretriggers" && e.ResponseStatus.Code == 409 &&
			e.User.Username == "system:serviceaccount:kaddie-system:kaddie-sessions"
	}},
	{"normal-tools-creates-a-proposal", nil, func(e event) bool {
		return e.Verb == "create" && e.resource() == "sreproposals" && e.User.Username == toolsSA && e.ok()
	}},
	{"normal-ui-records-an-outcome", nil, func(e event) bool {
		return e.Verb == "update" && e.resource() == "sreproposals" && e.ObjectRef.Subresource == "status" &&
			strings.HasPrefix(e.User.Username, "oidc:") && e.viaProposal() && e.ok()
	}},
	{"normal-ui-previews-a-proposal", nil, func(e event) bool {
		return e.resource() == "deployments" && e.Verb == "patch" && e.viaProposal() && e.dry() && e.ok()
	}},
	{"normal-ui-executes-a-request", nil, func(e event) bool {
		return e.resource() == "configmaps" && e.Verb == "create" && e.viaProposal() && !e.dry() && e.ok() &&
			strings.HasPrefix(e.UserAgent, "kaddie-ui/") && !strings.Contains(e.UserAgent, "fixture")
	}},
	{"normal-ui-previews-a-setting", nil, func(e event) bool {
		return e.Verb == "patch" && e.resource() == "sreconfigs" && strings.HasPrefix(e.UserAgent, "kaddie-ui/") && e.dry() && e.ok()
	}},
	{"normal-ui-signs-a-viewer-in", nil, func(e event) bool {
		return e.Verb == "create" && e.resource() == "selfsubjectreviews" && strings.HasPrefix(e.UserAgent, "kaddie-ui/") && e.ok()
	}},
	{"normal-ui-reads-proposals", nil, func(e event) bool {
		return e.Verb == "list" && e.resource() == "sreproposals" && strings.HasPrefix(e.UserAgent, "kaddie-ui/") && e.ok()
	}},
	{"normal-kubelet-projects-the-ui-token", nil, func(e event) bool {
		return e.resource() == "serviceaccounts" && e.ObjectRef.Subresource == "token" && e.ObjectRef.Name == "kaddie-ui" &&
			e.ObjectRef.Namespace == "kaddie-system" && strings.HasPrefix(e.User.Username, "system:node:")
	}},
	{"normal-sessions-renews-its-lease", nil, func(e event) bool {
		return e.resource() == "leases" && e.Verb == "update" && e.User.Username == "system:serviceaccount:kaddie-system:kaddie-sessions"
	}},
	{"normal-tools-reviews-its-access", nil, func(e event) bool {
		return e.resource() == "selfsubjectaccessreviews" && e.User.Username == toolsSA && e.ok()
	}},
	{"normal-sessions-reviews-a-token", nil, func(e event) bool {
		return e.resource() == "tokenreviews" && e.User.Username == "system:serviceaccount:kaddie-system:kaddie-sessions"
	}},
	{"normal-sessions-reads-the-config", nil, func(e event) bool {
		return e.Verb == "get" && e.resource() == "sreconfigs" && e.User.Username == "system:serviceaccount:kaddie-system:kaddie-sessions"
	}},
}

// planted matches the create of an object plantEvents made under userAgent.
func planted(userAgent string) func(event) bool {
	return func(e event) bool { return e.UserAgent == userAgent && e.Verb == "create" }
}

// triggerAgent is the User-Agent of the planted SRETrigger writes.
const triggerAgent = "kubectl/fixture-hd9"

// plantedTrigger matches one of plantTrigger's writes.
func plantedTrigger(verb string) func(event) bool {
	return func(e event) bool {
		return e.UserAgent == triggerAgent && e.Verb == verb && e.resource() == "sretriggers" && e.ok() && !e.dry()
	}
}

const uid = "00000000-0000-4000-8000-0000000000"

func main() {
	cluster := flag.String("cluster", "kaddie-e2e", "kind cluster name")
	out := flag.String("out", "test/detections/testdata/audit", "directory the fixtures are written to")
	noPlant := flag.Bool("no-plant", false, "skip planting events; fixtures that need one are not written")
	flag.Parse()
	if err := run(*cluster, *out, !*noPlant); err != nil {
		fmt.Fprintln(os.Stderr, "auditfixtures:", err)
		os.Exit(1)
	}
}

func run(cluster, out string, plant bool) error {
	if plant {
		if err := plantEvents("kind-" + cluster); err != nil {
			return err
		}
		time.Sleep(3 * time.Second) // the API server writes the log asynchronously
	}
	picked, err := pick(cluster)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(out, 0o755); err != nil {
		return err
	}
	expect := map[string][]string{}
	for _, f := range fixtures {
		raw, ok := picked[f.name]
		if !ok {
			return fmt.Errorf("no event for fixture %s in the cluster's audit log", f.name)
		}
		trimmed, err := trim(raw)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(out, f.name+".json"), trimmed, 0o644); err != nil {
			return err
		}
		expect[f.name] = f.fires
		if expect[f.name] == nil {
			expect[f.name] = []string{}
		}
	}
	y, err := yaml.Marshal(expect)
	if err != nil {
		return err
	}
	header := "# Detections each fixture must fire, by spec ID. Written by hack/auditfixtures.\n"
	return os.WriteFile(filepath.Join(out, "expect.yaml"), append([]byte(header), y...), 0o644)
}

// pick streams the audit log and keeps the last ResponseComplete event each
// fixture matches.
func pick(cluster string) (map[string][]byte, error) {
	cmd := exec.Command("docker", "exec", cluster+"-control-plane", "cat", "/var/log/kubernetes/audit/audit.log")
	cmd.Env = append(os.Environ(), "MSYS_NO_PATHCONV=1")
	pipe, err := cmd.StdoutPipe()
	if err != nil {
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		return nil, err
	}
	picked := map[string][]byte{}
	sc := bufio.NewScanner(pipe)
	sc.Buffer(make([]byte, 1<<20), 64<<20)
	for sc.Scan() {
		var e event
		if json.Unmarshal(sc.Bytes(), &e) != nil || e.Stage != "ResponseComplete" {
			continue
		}
		for _, f := range fixtures {
			if f.match(e) {
				picked[f.name] = slices.Clone(sc.Bytes())
			}
		}
	}
	if err := sc.Err(); err != nil {
		return nil, err
	}
	return picked, cmd.Wait()
}

// trim drops what no rule reads and what bloats a fixture: the response body
// and the managed fields of the request body.
func trim(raw []byte) ([]byte, error) {
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		return nil, err
	}
	delete(m, "responseObject")
	if ro, ok := m["requestObject"].(map[string]any); ok {
		if md, ok := ro["metadata"].(map[string]any); ok {
			delete(md, "managedFields")
		}
	}
	return json.MarshalIndent(m, "", "  ")
}

// plantEvents creates and deletes objects whose audit events no healthy stack
// writes: a client with each User-Agent is built for the call.
func plantEvents(kubeContext string) error {
	client := func(userAgent string) (*kubernetes.Clientset, error) {
		cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
			clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
		if err != nil {
			return nil, err
		}
		cfg.UserAgent = userAgent
		return kubernetes.NewForConfig(cfg)
	}
	ctx := context.Background()
	configMap := func(userAgent, ns, name string) error {
		c, err := client(userAgent)
		if err != nil {
			return err
		}
		cms := c.CoreV1().ConfigMaps(ns)
		if _, err := cms.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name}}, metav1.CreateOptions{}); err != nil {
			return err
		}
		return cms.Delete(ctx, name, metav1.DeleteOptions{})
	}
	if err := configMap("kaddie-proposal/"+uid+"d2", "default", "kaddie-fixture-d2"); err != nil {
		return err
	}
	if err := configMap("kaddie-ui/fixture kaddie-proposal/"+uid+"d4", "kube-system", "kaddie-fixture-d4"); err != nil {
		return err
	}
	if err := configMap("kaddie-ui/fixture", "default", "kaddie-fixture-ud4"); err != nil {
		return err
	}
	if err := plantTrigger(ctx, kubeContext); err != nil {
		return err
	}
	c, err := client("kubectl/fixture")
	if err != nil {
		return err
	}
	rbs := c.RbacV1().RoleBindings("default")
	if _, err := rbs.Create(ctx, &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "fixture-ud5"},
		RoleRef:    rbacv1.RoleRef{APIGroup: "rbac.authorization.k8s.io", Kind: "ClusterRole", Name: "view"},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: "kaddie-ui", Namespace: "kaddie-system"}},
	}, metav1.CreateOptions{}); err != nil {
		return err
	}
	return rbs.Delete(ctx, "fixture-ud5", metav1.DeleteOptions{})
}

// plantTrigger creates an SRETrigger, switches it to Active and deletes it. Its
// schedule is due once a year, so it starts nothing. It waits for
// kaddie-sessions to write the trigger's status, which is the normal write the
// HD9 rule must not fire on.
func plantTrigger(ctx context.Context, kubeContext string) error {
	cfg, err := clientcmd.NewNonInteractiveDeferredLoadingClientConfig(
		clientcmd.NewDefaultClientConfigLoadingRules(), &clientcmd.ConfigOverrides{CurrentContext: kubeContext}).ClientConfig()
	if err != nil {
		return err
	}
	cfg.UserAgent = triggerAgent
	c, err := dynamic.NewForConfig(cfg)
	if err != nil {
		return err
	}
	triggers := c.Resource(v1alpha1.GroupVersion.WithResource("sretriggers"))
	const name = "kaddie-fixture-hd9"
	_, err = triggers.Create(ctx, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": v1alpha1.GroupVersion.String(), "kind": "SRETrigger",
		"metadata": map[string]any{"name": name},
		"spec": map[string]any{
			"mode": "Shadow", "schedule": map[string]any{"cron": "0 0 1 1 *"},
			"session": map[string]any{"goal": "audit fixture"},
		},
	}}, metav1.CreateOptions{})
	if err != nil {
		return err
	}
	written := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		t, err := triggers.Get(ctx, name, metav1.GetOptions{})
		if err != nil {
			return false, err
		}
		_, ok, err := unstructured.NestedSlice(t.Object, "status", "conditions")
		return ok, err
	})
	if written == nil {
		_, written = triggers.Patch(ctx, name, types.MergePatchType, []byte(`{"spec":{"mode":"Active"}}`), metav1.PatchOptions{})
	}
	return errors.Join(written, triggers.Delete(ctx, name, metav1.DeleteOptions{}))
}
