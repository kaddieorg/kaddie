package chart

import (
	"maps"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"testing"

	"helm.sh/helm/v4/pkg/chart/common"
	"helm.sh/helm/v4/pkg/chart/common/util"
	"helm.sh/helm/v4/pkg/chart/v2/loader"
	"helm.sh/helm/v4/pkg/engine"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/dynamic"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/ownership"
)

const (
	agentRead        = "kaddie-agent-read"
	agentReadTracked = "ops:rbac.authorization.k8s.io/ClusterRole:kaddie/" + agentRead
)

var clusterRoleKind = rbacv1.SchemeGroupVersion.WithKind("ClusterRole")

// liveCluster serves ClusterRoles to the templates' lookup.
type liveCluster struct{ client dynamic.Interface }

func (c liveCluster) GetClientFor(string, string) (dynamic.NamespaceableResourceInterface, bool, error) {
	return c.client.Resource(rbacv1.SchemeGroupVersion.WithResource("clusterroles")), false, nil
}

// upgrade renders an upgrade of the chart that can read the cluster, where
// live is the ClusterRole kaddie-agent-read, or nil for none. It returns that
// role as rendered, or nil when the manifest leaves it out, and the notes.
func upgrade(t *testing.T, live *rbacv1.ClusterRole, extraResources ...any) (*unstructured.Unstructured, string) {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := rbacv1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	var objects []runtime.Object
	if live != nil {
		objects = append(objects, live)
	}
	chart, err := loader.LoadDir(chartDir)
	if err != nil {
		t.Fatal(err)
	}
	kube, err := common.ParseKubeVersion(minKube)
	if err != nil {
		t.Fatal(err)
	}
	caps := &common.Capabilities{KubeVersion: *kube, APIVersions: common.VersionSet{certManagerAPI}}
	values, err := util.ToRenderValues(chart, map[string]any{"agentRead": map[string]any{"extraResources": extraResources}},
		common.ReleaseOptions{Name: "kaddie", Namespace: "default", Revision: 2, IsUpgrade: true}, caps)
	if err != nil {
		t.Fatal(err)
	}
	out, err := engine.RenderWithClientProvider(chart, values, liveCluster{dynamicfake.NewSimpleDynamicClient(scheme, objects...)})
	if err != nil {
		t.Fatal(err)
	}
	templates := path.Join("kaddie", "templates")
	return find(decode(t, []byte(out[path.Join(templates, "roles-agent.yaml")])), "ClusterRole", agentRead), out[path.Join(templates, "NOTES.txt")]
}

func liveAgentRead(annotations, labels map[string]string) *rbacv1.ClusterRole {
	return &rbacv1.ClusterRole{
		TypeMeta:   metav1.TypeMeta{APIVersion: rbacv1.SchemeGroupVersion.String(), Kind: "ClusterRole"},
		ObjectMeta: metav1.ObjectMeta{Name: agentRead, Annotations: annotations, Labels: labels},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{"example.com"}, Resources: []string{"widgets"}, Verbs: []string{"get"}}},
	}
}

func TestT27_AReconcilersMarkOnTheLiveRoleDecidesWhetherItRenders(t *testing.T) {
	certificates := map[string]any{"group": "cert-manager.io", "resource": "certificates"}
	want := append(rules(t, find(render(t, chartDir), "ClusterRole", agentRead)),
		rbacv1.PolicyRule{APIGroups: []string{"cert-manager.io"}, Resources: []string{"certificates"}, Verbs: []string{"get", "list", "watch"}})

	type live struct {
		name string
		role *rbacv1.ClusterRole
	}
	tracked := func(id string) *rbacv1.ClusterRole {
		return liveAgentRead(map[string]string{"argocd.argoproj.io/tracking-id": id}, nil)
	}
	cases := []live{
		{"none", nil},
		{"unmarked", liveAgentRead(nil, nil)},
		{"what Helm itself sets", liveAgentRead(
			map[string]string{"helm.sh/resource-policy": "keep", "meta.helm.sh/release-name": "kaddie", "meta.helm.sh/release-namespace": "default"},
			map[string]string{"app.kubernetes.io/managed-by": "Helm", "app.kubernetes.io/instance": "kaddie"})},
		{"a tracking id with no application", tracked(strings.TrimPrefix(agentReadTracked, "ops"))},
		{"the tracking id of another role", tracked(agentReadTracked + "-2")},
		{"the tracking id of another kind", tracked("ops:rbac.authorization.k8s.io/ClusterRoleBinding:kaddie/" + agentRead)},
		{"a tracking id with no namespace", tracked("ops:rbac.authorization.k8s.io/ClusterRole:" + agentRead)},
	}
	marked := 0
	for _, m := range ownership.Marks() {
		if m.Annotation != "" {
			cases = append(cases, live{m.Reconciler, liveAgentRead(map[string]string{m.Annotation: agentReadTracked}, nil)})
			marked++
			continue
		}
		both := map[string]string{m.NameLabel: "kaddie", m.NamespaceLabel: "flux-system"}
		cases = append(cases, live{m.Reconciler, liveAgentRead(nil, both)})
		marked++
		for key := range both {
			half := maps.Clone(both)
			half[key] = ""
			cases = append(cases, live{m.Reconciler + " without " + key, liveAgentRead(nil, half)})
		}
	}
	if marked == 0 {
		t.Fatal("pkg/ownership knows no mark")
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			var owner ownership.Owner
			owned := false
			if tc.role != nil {
				owner, owned = ownership.Of(tc.role, clusterRoleKind)
			}
			role, notes := upgrade(t, tc.role, certificates)
			if included, wanted := role != nil, tc.role == nil || owned; included != wanted {
				t.Fatalf("the manifest includes the role: %v, want %v (pkg/ownership says owned: %v)", included, wanted, owned)
			}
			if role != nil {
				if got := rules(t, role); !reflect.DeepEqual(got, want) {
					t.Errorf("rules = %+v, want the shipped allowlist and the extra entry", got)
				}
				if role.GetAnnotations()["helm.sh/resource-policy"] != "keep" {
					t.Error("the role lacks helm.sh/resource-policy: keep")
				}
			}
			leftAlone := strings.Contains(notes, "left the rules of kaddie-agent-read as they are") && strings.Contains(notes, "- batch/cronjobs")
			written := owned && strings.Contains(notes, owner.Reconciler+" deploys kaddie-agent-read")
			if leftAlone != (tc.role != nil && !owned) || written != owned {
				t.Errorf("the notes say the role was left alone: %v, written: %v\n%s", leftAlone, written, notes)
			}
		})
	}
}

func TestOwnershipMarksAreThoseOfPkgOwnership(t *testing.T) {
	dir := t.TempDir()
	copyDir(t, chartDir, dir)
	const probe = `apiVersion: v1
kind: ConfigMap
metadata:
  name: marks-probe
data:
  marks: |
    {{- include "kaddie.ownershipMarks" . | nindent 4 }}
`
	if err := os.WriteFile(filepath.Join(dir, "templates", "zz-marks-probe.yaml"), []byte(probe), 0o600); err != nil {
		t.Fatal(err)
	}
	text, _, _ := unstructured.NestedString(find(render(t, dir), "ConfigMap", "marks-probe").Object, "data", "marks")
	var marks []ownership.Mark
	if err := yaml.UnmarshalStrict([]byte(text), &marks); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(marks, ownership.Marks()) {
		t.Errorf("the chart's marks are %+v, want those of pkg/ownership, %+v", marks, ownership.Marks())
	}
}
