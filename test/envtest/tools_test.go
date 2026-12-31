//go:build envtest

package envtest

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agenttools "github.com/kaddieorg/kaddie/pkg/agent/tools"
	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/app"
)

const (
	brokerRole    = "kt-test-broker"
	agentReadRole = "kt-test-agent-read"
	// plantedToken is a GitHub token shape the redactor must catch.
	plantedToken = "ghp_0123456789abcdefghijklmnopqrstuvwxyzAB"
)

var toolsIDs = api.IDs{Session: "ses-env", Run: "run-env"}

// readRules are the rules of the stand-in kaddie-agent-read role at the start
// of each test.
func readRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		{APIGroups: []string{""}, Resources: []string{"pods", "namespaces", "configmaps"}, Verbs: []string{"get", "list", "watch"}},
		{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, Verbs: []string{"get", "list", "watch"}},
	}
}

func upsert(t *testing.T, obj client.Object, mutate func()) {
	t.Helper()
	err := k8s.Create(ctx, obj)
	if apierrors.IsAlreadyExists(err) {
		cur := obj.DeepCopyObject().(client.Object)
		if err := k8s.Get(ctx, client.ObjectKeyFromObject(obj), cur); err != nil {
			t.Fatal(err)
		}
		obj.SetResourceVersion(cur.GetResourceVersion())
		err = k8s.Update(ctx, obj)
	}
	if err != nil {
		t.Fatal(err)
	}
	if mutate != nil {
		mutate()
	}
}

func clusterRole(t *testing.T, name string, rules []rbacv1.PolicyRule) {
	t.Helper()
	upsert(t, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}, Rules: rules}, nil)
	upsert(t, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: name},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: "kaddie-tools", Namespace: systemNamespace}},
	}, nil)
}

// setMode writes SREConfig/default and removes it when the test ends, because
// the CRD tests create their own.
func setMode(t *testing.T, mode v1.Mode) {
	t.Helper()
	cur := &v1.SREConfig{}
	err := k8s.Get(ctx, client.ObjectKey{Name: v1.SREConfigName}, cur)
	switch {
	case apierrors.IsNotFound(err):
		cur = &v1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: v1.SREConfigName}, Spec: v1.SREConfigSpec{Mode: mode}}
		if err := k8s.Create(ctx, cur); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = k8s.Delete(ctx, &v1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: v1.SREConfigName}}) })
	case err != nil:
		t.Fatal(err)
	default:
		cur.Spec.Mode = mode
		if err := k8s.Update(ctx, cur); err != nil {
			t.Fatal(err)
		}
	}
}

func deleteSREConfig(t *testing.T) {
	t.Helper()
	if err := k8s.Delete(ctx, &v1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: v1.SREConfigName}}); err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
}

func eventually(t *testing.T, what string, check func() error) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	var err error
	for time.Now().Before(deadline) {
		if err = check(); err == nil {
			return
		}
		time.Sleep(100 * time.Millisecond)
	}
	t.Fatalf("%s: still failing after 30s: %v", what, err)
}

// syncBuffer is a log sink the server goroutines and the test share.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type toolsRig struct {
	app       *app.App
	srv       *httptest.Server
	client    *agenttools.Client
	tokenFile string
	logs      *syncBuffer
	catalog   api.Catalog
}

// buildTools assembles the real kaddie-tools with the identity
// system:serviceaccount:kaddie-system:kaddie-tools, whose rights are the two
// ClusterRoles above, against the envtest API server. It doesn't run it.
func buildTools(t *testing.T, tweaks ...func(*app.Config)) (*app.App, *syncBuffer) {
	t.Helper()
	for _, sa := range []string{"kaddie-agent", "kaddie-ui", "kaddie-tools"} {
		ensureServiceAccount(t, systemNamespace, sa)
	}
	clusterRole(t, brokerRole, []rbacv1.PolicyRule{
		{APIGroups: []string{"kaddie.org"}, Resources: []string{"sreconfigs", "sreproposals"}, Verbs: []string{"get", "list", "watch"}},
		{APIGroups: []string{"apiextensions.k8s.io"}, Resources: []string{"customresourcedefinitions"}, Verbs: []string{"get", "list", "watch"}},
		{APIGroups: []string{"authentication.k8s.io"}, Resources: []string{"tokenreviews"}, Verbs: []string{"create"}},
		{APIGroups: []string{rbacv1.GroupName}, Resources: []string{"clusterroles"}, ResourceNames: []string{proposal.AgentReadRole}, Verbs: []string{"get"}},
	})
	clusterRole(t, agentReadRole, readRules())
	setMode(t, v1.ModeEnabled)

	rc := rest.CopyConfig(cfg)
	rc.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:" + systemNamespace + ":kaddie-tools",
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:" + systemNamespace, "system:authenticated"},
	}
	logs := &syncBuffer{}
	config := app.Config{
		Rest: rc, Key: bytes.Repeat([]byte("k"), 40), Namespace: systemNamespace,
		Log:               slog.New(slog.NewJSONHandler(logs, &slog.HandlerOptions{Level: slog.LevelDebug})),
		DiscoveryInterval: 500 * time.Millisecond,
	}
	for _, tweak := range tweaks {
		tweak(&config)
	}
	a, err := app.New(config)
	if err != nil {
		t.Fatal(err)
	}
	return a, logs
}

func readyz(a *app.App) (int, string) {
	rec := httptest.NewRecorder()
	a.Server.Health().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return rec.Code, rec.Body.String()
}

func runTools(t *testing.T, a *app.App) {
	t.Helper()
	runCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() { defer close(done); _ = a.Run(runCtx) }()
	t.Cleanup(func() { cancel(); <-done })
}

// newToolsRig runs the assembly of buildTools and serves it over HTTP.
func newToolsRig(t *testing.T, tweaks ...func(*app.Config)) *toolsRig {
	t.Helper()
	a, logs := buildTools(t, tweaks...)
	runTools(t, a)
	srv := httptest.NewServer(a.Server.Handler())
	t.Cleanup(srv.Close)
	eventually(t, "readyz", func() error {
		if code, body := readyz(a); code != http.StatusOK {
			return fmt.Errorf("readyz %d: %s", code, body)
		}
		return nil
	})

	tokenFile := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(tokenFile, []byte(saToken(t, authnClientset(t), systemNamespace, "kaddie-agent", authn.ToolsAudience)), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := agenttools.New(agenttools.Config{Endpoint: srv.URL, TokenFile: tokenFile, Timeout: 20 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	r := &toolsRig{app: a, srv: srv, client: c, tokenFile: tokenFile, logs: logs}
	r.catalog, err = c.Catalog(ctx, toolsIDs)
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *toolsRig) call(tool string, args string) (api.CallResult, *api.Error) {
	res, err := r.client.Call(ctx, toolsIDs, tool, json.RawMessage(args))
	var e *api.Error
	if errors.As(err, &e) {
		return res, e
	}
	if err != nil {
		panic(fmt.Sprintf("transport failure: %v", err))
	}
	return res, nil
}

func (r *toolsRig) mustCall(t *testing.T, tool, args string) api.CallResult {
	t.Helper()
	res, e := r.call(tool, args)
	if e != nil {
		t.Fatalf("%s %s: %v", tool, args, e)
	}
	return res
}

type typeRow struct {
	Group      string `json:"group"`
	Resource   string `json:"resource"`
	Kind       string `json:"kind"`
	Namespaced bool   `json:"namespaced"`
	Status     string `json:"status"`
}

func (r *toolsRig) types(t *testing.T) map[string]typeRow {
	t.Helper()
	res := r.mustCall(t, "list_api_resources", `{}`)
	var rows []typeRow
	if err := json.Unmarshal([]byte(res.Content), &rows); err != nil {
		t.Fatalf("list_api_resources: %v\n%s", err, res.Content)
	}
	out := map[string]typeRow{}
	for _, row := range rows {
		out[row.Resource+"."+row.Group] = row
	}
	return out
}

func (r *toolsRig) waitStatus(t *testing.T, ref, want string) {
	t.Helper()
	eventually(t, ref+" is "+want, func() error {
		row, ok := r.types(t)[ref]
		switch {
		case !ok:
			return errors.New("not in the snapshot")
		case row.Status != want:
			return fmt.Errorf("status %s", row.Status)
		}
		return nil
	})
}

func (r *toolsRig) waitMode(t *testing.T, want string) {
	t.Helper()
	eventually(t, "mode "+want, func() error {
		m, err := r.client.Mode(ctx, toolsIDs)
		if err != nil {
			return err
		}
		if m.Mode != want {
			return fmt.Errorf("mode %s", m.Mode)
		}
		return nil
	})
}

func createCRD(t *testing.T, group, plural, kind string) {
	t.Helper()
	crd := &apiextensionsv1.CustomResourceDefinition{
		ObjectMeta: metav1.ObjectMeta{Name: plural + "." + group},
		Spec: apiextensionsv1.CustomResourceDefinitionSpec{
			Group: group,
			Names: apiextensionsv1.CustomResourceDefinitionNames{Plural: plural, Singular: strings.ToLower(kind), Kind: kind, ListKind: kind + "List"},
			Scope: apiextensionsv1.NamespaceScoped,
			Versions: []apiextensionsv1.CustomResourceDefinitionVersion{{
				Name: "v1", Served: true, Storage: true,
				Schema: &apiextensionsv1.CustomResourceValidation{OpenAPIV3Schema: &apiextensionsv1.JSONSchemaProps{
					Type: "object",
					Properties: map[string]apiextensionsv1.JSONSchemaProps{
						"spec": {Type: "object", Description: "What the widget should be. Second sentence.", Properties: map[string]apiextensionsv1.JSONSchemaProps{
							"size":  {Type: "integer", Description: "How big."},
							"token": {Type: "string"},
						}},
						"status": {Type: "object", XPreserveUnknownFields: boolPtr(true)},
					},
				}},
				AdditionalPrinterColumns: []apiextensionsv1.CustomResourceColumnDefinition{{Name: "Size", Type: "integer", JSONPath: ".spec.size"}},
			}},
		},
	}
	sch := runtime.NewScheme()
	if err := apiextensionsv1.AddToScheme(sch); err != nil {
		t.Fatal(err)
	}
	crds, err := client.New(cfg, client.Options{Scheme: sch})
	if err != nil {
		t.Fatal(err)
	}
	if err := crds.Create(ctx, crd); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func boolPtr(b bool) *bool { return &b }

func createWidget(t *testing.T, group, kind, namespace, name string, spec map[string]any) {
	t.Helper()
	ensureNamespace(t, namespace)
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": group + "/v1", "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": namespace},
		"spec":     spec,
	}}
	eventually(t, "create "+kind, func() error {
		if err := k8s.Create(ctx, u); err != nil && !apierrors.IsAlreadyExists(err) {
			return err
		}
		return nil
	})
}

func TestTools_T23_NewCRDIsTypeOnlyAndUnreadable(t *testing.T) {
	r := newToolsRig(t)
	createCRD(t, "t23.kaddie-test.example", "widgets", "Widget")
	r.waitStatus(t, "widgets.t23.kaddie-test.example", "type-only")

	for _, tool := range []string{"list_resources", "get_resource"} {
		_, e := r.call(tool, `{"kind":"Widget","group":"t23.kaddie-test.example","namespace":"a","name":"w"}`)
		if tool == "list_resources" {
			_, e = r.call(tool, `{"kind":"Widget","group":"t23.kaddie-test.example"}`)
		}
		if e == nil || e.Reason != api.ReasonForbidden {
			t.Fatalf("%s on a type-only type: %v, want Forbidden", tool, e)
		}
		if !strings.Contains(e.Message, "widgets.t23.kaddie-test.example") {
			t.Errorf("%s message %q doesn't name the type", tool, e.Message)
		}
	}

	d := r.mustCall(t, "describe_type", `{"kind":"widgets","group":"t23.kaddie-test.example"}`)
	var desc struct {
		Kind, Scope, Status string
		Versions            []string
		PrinterColumns      []struct{ Name, JSONPath string }
		Schema              map[string]any
	}
	if err := json.Unmarshal([]byte(d.Content), &desc); err != nil {
		t.Fatal(err)
	}
	if desc.Kind != "Widget" || desc.Scope != "Namespaced" || desc.Status != "type-only" || len(desc.PrinterColumns) != 1 || desc.PrinterColumns[0].Name != "Size" {
		t.Errorf("describe_type = %+v", desc)
	}
	if !strings.Contains(d.Content, `"size"`) || strings.Contains(d.Content, "Second sentence") {
		t.Errorf("schema summary:\n%s", d.Content)
	}
	if d.ClusterWide || len(d.Namespaces) != 0 || len(d.Objects) != 0 {
		t.Errorf("describe_type attribution = %+v, want none", d.Attribution)
	}

	if !strings.Contains(r.logs.String(), `"event":"read.forbidden"`) {
		t.Error("the refused read left no read.forbidden audit line")
	}
}

func TestTools_T28_RemovingARuleReturnsTheTypeToTypeOnly(t *testing.T) {
	r := newToolsRig(t)
	const group, ref = "t28.kaddie-test.example", "gadgets.t28.kaddie-test.example"
	createCRD(t, group, "gadgets", "Gadget")
	r.waitStatus(t, ref, "type-only")
	createWidget(t, group, "Gadget", "t28-ns", "g1", map[string]any{"size": 3})

	rules := append(readRules(), rbacv1.PolicyRule{APIGroups: []string{group}, Resources: []string{"gadgets"}, Verbs: []string{"get", "list", "watch"}})
	clusterRole(t, agentReadRole, rules)
	r.waitStatus(t, ref, "readable")
	res := r.mustCall(t, "list_resources", `{"kind":"Gadget","namespace":"t28-ns"}`)
	if !strings.Contains(res.Content, `"g1"`) {
		t.Errorf("list after the grant:\n%s", res.Content)
	}

	clusterRole(t, agentReadRole, readRules())
	// The snapshot may still say readable: the API server's refusal must
	// still come back as Forbidden, and flip the type at once.
	eventually(t, "the read is refused", func() error {
		_, e := r.call("list_resources", `{"kind":"Gadget","namespace":"t28-ns"}`)
		if e == nil || e.Reason != api.ReasonForbidden {
			return fmt.Errorf("got %w", e)
		}
		return nil
	})
	r.waitStatus(t, ref, "type-only")
}

func TestTools_AttributionAndRedaction(t *testing.T) {
	r := newToolsRig(t)
	ensureNamespace(t, "tools-a")
	cm := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: "app-config", Namespace: "tools-a", Labels: map[string]string{"app": "demo"}},
		Data:       map[string]string{"notes": "deploy key " + plantedToken, "mode": "fast"},
	}
	upsert(t, cm, nil)

	t.Run("a namespaced list names its namespace", func(t *testing.T) {
		res := r.mustCall(t, "list_resources", `{"kind":"configmaps","namespace":"tools-a"}`)
		if res.ClusterWide || fmt.Sprint(res.Namespaces) != "[tools-a]" || len(res.Objects) != 0 {
			t.Errorf("attribution = %+v", res.Attribution)
		}
		if !strings.Contains(res.Content, "app-config") || strings.Contains(res.Content, "notes") {
			t.Errorf("a list holds summaries only:\n%s", res.Content)
		}
	})
	t.Run("a list across namespaces is cluster-wide", func(t *testing.T) {
		res := r.mustCall(t, "list_resources", `{"kind":"ConfigMap"}`)
		if !res.ClusterWide {
			t.Errorf("attribution = %+v", res.Attribution)
		}
	})
	t.Run("a get names the object, and its secrets are redacted", func(t *testing.T) {
		res := r.mustCall(t, "get_resource", `{"kind":"ConfigMap","namespace":"tools-a","name":"app-config"}`)
		if res.ClusterWide || fmt.Sprint(res.Namespaces) != "[tools-a]" || len(res.Objects) != 1 ||
			res.Objects[0].Kind != "ConfigMap" || res.Objects[0].Name != "app-config" || res.Objects[0].Namespace != "tools-a" {
			t.Errorf("attribution = %+v", res.Attribution)
		}
		if strings.Contains(res.Content, plantedToken) || !strings.Contains(res.Content, "<redacted:") || !strings.Contains(res.Content, "fast") {
			t.Errorf("content:\n%s", res.Content)
		}
		if strings.Contains(res.Content, "managedFields") {
			t.Error("managedFields returned")
		}
	})
	t.Run("a cluster-scoped get carries no namespace", func(t *testing.T) {
		res := r.mustCall(t, "get_resource", `{"kind":"Namespace","name":"tools-a"}`)
		if res.ClusterWide || len(res.Namespaces) != 0 || len(res.Objects) != 1 || res.Objects[0].Namespace != "" {
			t.Errorf("attribution = %+v", res.Attribution)
		}
	})
	t.Run("a secret planted in an error the API server echoes never leaves", func(t *testing.T) {
		cases := map[string]string{
			"NotFound echoes the name":       fmt.Sprintf(`{"kind":"ConfigMap","namespace":"tools-a","name":"%s"}`, plantedToken),
			"BadRequest echoes the selector": fmt.Sprintf(`{"kind":"ConfigMap","namespace":"tools-a","labelSelector":"x=%s-"}`, plantedToken),
		}
		for name, args := range cases {
			tool := "get_resource"
			if strings.Contains(args, "labelSelector") {
				tool = "list_resources"
			}
			_, e := r.call(tool, args)
			if e == nil {
				t.Fatalf("%s: no error", name)
			}
			if strings.Contains(e.Message, plantedToken) || strings.Contains(fmt.Sprint(e.Details), plantedToken) {
				t.Errorf("%s: the token is in the error %+v", name, e)
			}
			if !strings.Contains(e.Message, "<redacted:") {
				t.Errorf("%s: the echo was dropped, not redacted: %q", name, e.Message)
			}
		}
	})
	t.Run("nothing planted reaches the logs", func(t *testing.T) {
		if strings.Contains(r.logs.String(), plantedToken) {
			t.Error("the token is in the log")
		}
	})
	t.Run("limit and hasMore", func(t *testing.T) {
		ensureNamespace(t, "tools-b")
		for i := 0; i < 3; i++ {
			upsert(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("cm-%d", i), Namespace: "tools-b"}}, nil)
		}
		var page struct {
			Items   []json.RawMessage `json:"items"`
			HasMore bool              `json:"hasMore"`
		}
		res := r.mustCall(t, "list_resources", `{"kind":"configmaps","namespace":"tools-b","limit":2}`)
		if err := json.Unmarshal([]byte(res.Content), &page); err != nil || len(page.Items) != 2 || !page.HasMore {
			t.Errorf("limit 2: %d items, hasMore %v, %v", len(page.Items), page.HasMore, err)
		}
		res = r.mustCall(t, "list_resources", `{"kind":"configmaps","namespace":"tools-b","limit":100}`)
		page.Items = nil
		if err := json.Unmarshal([]byte(res.Content), &page); err != nil || len(page.Items) != 3 || page.HasMore {
			t.Errorf("limit 100: %d items, hasMore %v, %v", len(page.Items), page.HasMore, err)
		}
		if _, e := r.call("list_resources", `{"kind":"configmaps","limit":101}`); e == nil || e.Reason != api.ReasonInvalidArguments {
			t.Errorf("limit 101: %v", e)
		}
	})
}

func TestTools_TT4_ReadyOnlyAfterTheConfigIsReadAndTheFirstSnapshotExists(t *testing.T) {
	a, _ := buildTools(t)
	if code, _ := readyz(a); code != http.StatusServiceUnavailable {
		t.Fatalf("readyz before anything ran: %d, want 503", code)
	}
	if a.Discovery.Ready() {
		t.Fatal("discovery is ready before it ran")
	}
	runTools(t, a)
	eventually(t, "readyz", func() error {
		if code, body := readyz(a); code != http.StatusOK {
			return fmt.Errorf("readyz %d: %s", code, body)
		}
		return nil
	})
	if !a.Discovery.Ready() {
		t.Error("ready, but discovery has no snapshot")
	}
}

func TestTools_DescribeABuiltInType(t *testing.T) {
	r := newToolsRig(t)
	d := r.mustCall(t, "describe_type", `{"kind":"deployment"}`)
	var desc struct {
		Kind, Group, Scope string
		Schema             map[string]any
	}
	if err := json.Unmarshal([]byte(d.Content), &desc); err != nil {
		t.Fatal(err)
	}
	if desc.Kind != "Deployment" || desc.Group != "apps" || desc.Scope != "Namespaced" || desc.Schema == nil || !strings.Contains(d.Content, `"replicas"`) {
		t.Errorf("describe_type = %s", d.Content)
	}
	if _, e := r.call("describe_type", `{"kind":"nosuchkind"}`); e == nil || e.Reason != api.ReasonInvalidArguments {
		t.Errorf("an unknown kind: %v", e)
	}
}

func TestTools_T29_HaltedRefusesCallsAndModeStillAnswers(t *testing.T) {
	r := newToolsRig(t)
	call := func() *api.Error {
		_, e := r.call("list_api_resources", `{}`)
		return e
	}
	if e := call(); e != nil {
		t.Fatalf("Enabled: %v", e)
	}

	setMode(t, v1.ModeHalted)
	r.waitMode(t, "Halted")
	if e := call(); e == nil || e.Reason != api.ReasonHalted {
		t.Errorf("Halted call: %v, want Halted", e)
	}
	if _, err := r.client.Catalog(ctx, toolsIDs); !isReason(err, api.ReasonHalted) {
		t.Errorf("Halted catalog: %v", err)
	}
	if _, err := r.client.SessionProposals(ctx, toolsIDs); !isReason(err, api.ReasonHalted) {
		t.Errorf("Halted proposals: %v", err)
	}

	setMode(t, v1.ModeExecutionPaused)
	r.waitMode(t, "ExecutionPaused")
	if e := call(); e != nil {
		t.Errorf("ExecutionPaused call: %v", e)
	}

	setMode(t, v1.ModeEnabled)
	r.waitMode(t, "Enabled")
	if e := call(); e != nil {
		t.Errorf("Enabled again: %v", e)
	}
}

func TestTools_TT11_MissingSREConfigIsHalted(t *testing.T) {
	r := newToolsRig(t)
	deleteSREConfig(t)
	r.waitMode(t, "Halted")
	if _, e := r.call("list_api_resources", `{}`); e == nil || e.Reason != api.ReasonHalted {
		t.Errorf("call without an SREConfig: %v, want Halted", e)
	}
}

func isReason(err error, reason string) bool {
	var e *api.Error
	return errors.As(err, &e) && e.Reason == reason
}

func TestTools_TT10_OnlyTheAgentWithTheToolsAudience(t *testing.T) {
	r := newToolsRig(t)
	cs := authnClientset(t)
	getPath := func(path, token string, headers bool) (int, api.ErrorBody) {
		req, _ := http.NewRequest(http.MethodGet, r.srv.URL+path, nil)
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		if headers {
			req.Header.Set(api.HeaderSession, "s")
			req.Header.Set(api.HeaderRun, "r")
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		b, _ := io.ReadAll(resp.Body)
		var body api.ErrorBody
		_ = json.Unmarshal(b, &body)
		return resp.StatusCode, body
	}
	get := func(token string, headers bool) (int, api.ErrorBody) { return getPath(api.PathMode, token, headers) }
	for sa, want := range map[string]int{"kaddie-ui": http.StatusOK, "kaddie-agent": http.StatusUnauthorized} {
		if code, _ := getPath(api.PathUICatalog, saToken(t, cs, systemNamespace, sa, authn.ToolsAudience), true); code != want {
			t.Errorf("%s token on kaddie-ui's catalog route: %d, want %d", sa, code, want)
		}
	}
	if code, _ := get(saToken(t, cs, systemNamespace, "kaddie-agent", authn.ToolsAudience), true); code != http.StatusOK {
		t.Errorf("agent token for kaddie-tools: %d", code)
	}
	for name, tok := range map[string]string{
		"no token":                 "",
		"default audience":         saToken(t, cs, systemNamespace, "kaddie-agent"),
		"kaddie-sessions audience": saToken(t, cs, systemNamespace, "kaddie-agent", authn.Audience),
		"kaddie-ui":                saToken(t, cs, systemNamespace, "kaddie-ui", authn.ToolsAudience),
		"kaddie-tools itself":      saToken(t, cs, systemNamespace, "kaddie-tools", authn.ToolsAudience),
		"garbage":                  "not-a-jwt",
	} {
		code, body := get(tok, true)
		if code != http.StatusUnauthorized || body.Error.Reason != api.ReasonUnauthenticated {
			t.Errorf("%s: %d %+v, want 401 Unauthenticated", name, code, body.Error)
		}
	}
	if code, body := get(saToken(t, cs, systemNamespace, "kaddie-agent", authn.ToolsAudience), false); code != http.StatusBadRequest || body.Error.Reason != api.ReasonMissingIDs {
		t.Errorf("no IDs: %d %+v, want 400 MissingIds", code, body.Error)
	}
}

func TestTools_ProposalsOfASessionAreRedacted(t *testing.T) {
	r := newToolsRig(t)
	p := apiProposal(patchReq())
	p.Spec.SessionID, p.Spec.RunID = "ses-env", "run-env"
	p.Spec.Justification = "rotated the key " + plantedToken
	if err := k8s.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8s.Delete(ctx, p) })

	check := func(name string, fetch func() (api.Proposals, error), wantItems int) {
		t.Helper()
		eventually(t, name, func() error {
			out, err := fetch()
			if err != nil {
				return err
			}
			if len(out.Items) != wantItems {
				return fmt.Errorf("%d items, want %d", len(out.Items), wantItems)
			}
			raw, _ := json.Marshal(out)
			if strings.Contains(string(raw), plantedToken) {
				t.Fatalf("%s: the token is in the answer: %s", name, raw)
			}
			if wantItems > 0 && out.Items[0].Name != p.Name {
				return fmt.Errorf("item %s, want %s", out.Items[0].Name, p.Name)
			}
			return nil
		})
	}
	check("by session", func() (api.Proposals, error) { return r.client.SessionProposals(ctx, toolsIDs) }, 1)
	check("by run", func() (api.Proposals, error) { return r.client.RunProposals(ctx, toolsIDs) }, 1)
	check("another session", func() (api.Proposals, error) {
		return r.client.SessionProposals(ctx, api.IDs{Session: "someone-else", Run: "run-env"})
	}, 0)
}

func TestTools_MetricsCountTheCalls(t *testing.T) {
	r := newToolsRig(t)
	r.mustCall(t, "list_api_resources", `{}`)
	_, _ = r.call("get_resource", `{"kind":"Node","name":"x"}`)
	families, err := r.app.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	seen := map[string]bool{}
	for _, f := range families {
		seen[f.GetName()] = true
	}
	for _, want := range []string{"kaddie_tools_calls_total", "kaddie_tools_call_duration_seconds", "kaddie_control_mode"} {
		if !seen[want] {
			t.Errorf("metric %s is not exported", want)
		}
	}
}
