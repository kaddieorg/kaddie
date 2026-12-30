package objects_test

import (
	"context"
	"encoding/json"
	"errors"
	"maps"
	"strings"
	"testing"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	clienttesting "k8s.io/client-go/testing"

	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/objects"
)

var (
	podType  = discovery.Type{Version: "v1", Resource: "pods", Kind: "Pod", Namespaced: true, Status: discovery.Readable}
	nodeType = discovery.Type{Version: "v1", Resource: "nodes", Kind: "Node", Status: discovery.Readable}

	sreConfigType = discovery.Type{Group: "kaddie.org", Version: "v1alpha1", Resource: "sreconfigs", Kind: "SREConfig", Status: discovery.Readable}
)

type fakeTypes struct {
	denied []discovery.Type
}

func (f *fakeTypes) ResolveReadable(_ context.Context, kind string, _ *string) (discovery.Type, error) {
	switch strings.ToLower(kind) {
	case "pod", "pods":
		return podType, nil
	case "node", "nodes":
		return nodeType, nil
	case "sreconfig":
		return sreConfigType, nil
	case "replicaset":
		return replicaSetType, nil
	case "secrets":
		return discovery.Type{}, api.NewError(api.ReasonForbidden, "secrets is type-only")
	}
	return discovery.Type{}, api.NewError(api.ReasonInvalidArguments, "no such kind")
}

func (f *fakeTypes) Denied(t discovery.Type) { f.denied = append(f.denied, t) }

// tagger replaces every string leaf containing "hunter2" and records calls.
type tagger struct {
	err   error
	gvks  []schema.GroupVersionKind
	calls int
}

func (r *tagger) RedactObject(_ context.Context, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error) {
	r.calls++
	r.gvks = append(r.gvks, gvk)
	if r.err != nil {
		return nil, r.err
	}
	b, _ := json.Marshal(obj)
	var out map[string]any
	_ = json.Unmarshal([]byte(strings.ReplaceAll(string(b), "hunter2", "<redacted:x:00000000>")), &out)
	return out, nil
}

func pod(ns, name string, extra map[string]any) *unstructured.Unstructured {
	o := map[string]any{
		"apiVersion": "v1", "kind": "Pod",
		"metadata": map[string]any{
			"name": name, "namespace": ns, "uid": "u-" + name, "labels": map[string]any{"app": name},
			"managedFields":   []any{map[string]any{"manager": "kubectl"}},
			"annotations":     map[string]any{"note": "hunter2"},
			"ownerReferences": []any{map[string]any{"kind": "ReplicaSet", "name": "rs"}},
		},
		"spec":   map[string]any{"containers": []any{map[string]any{"name": "c", "env": []any{map[string]any{"name": "X", "value": "hunter2"}}}}},
		"status": map[string]any{"phase": "Running"},
	}
	for k, v := range extra {
		o[k] = v
	}
	return &unstructured.Unstructured{Object: o}
}

type rig struct {
	h     map[string]catalog.Handler
	types *fakeTypes
	red   *tagger
	dyn   *dynamicfake.FakeDynamicClient
}

func newRig(t *testing.T, objs ...runtime.Object) *rig {
	t.Helper()
	scheme := runtime.NewScheme()
	dyn := dynamicfake.NewSimpleDynamicClientWithCustomListKinds(scheme, map[schema.GroupVersionResource]string{
		podType.GVR(): "PodList", nodeType.GVR(): "NodeList",
	}, objs...)
	r := &rig{types: &fakeTypes{}, red: &tagger{}, dyn: dyn, h: map[string]catalog.Handler{}}
	bs := objects.Tools(objects.Deps{Dynamic: dyn, Types: r.types, Redactor: r.red})
	if _, err := catalog.New(bs, nil, nil); err != nil {
		t.Fatal(err)
	}
	for _, b := range bs {
		r.h[b.Def.WireName] = b.Handle
	}
	return r
}

func (r *rig) call(tool, args string) (catalog.Result, error) {
	return r.h[tool](context.Background(), catalog.Call{Args: json.RawMessage(args)})
}

func reason(t *testing.T, err error) string {
	t.Helper()
	var ae *api.Error
	if !errors.As(err, &ae) {
		t.Fatalf("err = %v, want *api.Error", err)
	}
	return ae.Reason
}

func TestToolsOrder(t *testing.T) {
	bs := objects.Tools(objects.Deps{})
	if bs[0].Def.WireName != "list_resources" || bs[1].Def.WireName != "get_resource" {
		t.Errorf("order = %s, %s", bs[0].Def.WireName, bs[1].Def.WireName)
	}
}

func TestList_SummariesAreRedactedAndNamespaceIsAttributed(t *testing.T) {
	r := newRig(t, pod("payments", "a", nil), pod("payments", "b", nil), pod("other", "c", nil))
	res, err := r.call("list_resources", `{"kind":"Pods","namespace":"payments"}`)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Kind  string           `json:"kind"`
		Items []map[string]any `json:"items"`
	}
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatal(err)
	}
	if out.Kind != "Pod" || len(out.Items) != 2 {
		t.Fatalf("out = %s", res.Content)
	}
	md := out.Items[0]["metadata"].(map[string]any)
	for _, dropped := range []string{"uid", "managedFields", "annotations"} {
		if _, has := md[dropped]; has {
			t.Errorf("summary metadata has %s", dropped)
		}
	}
	for _, kept := range []string{"name", "namespace", "labels", "ownerReferences"} {
		if _, has := md[kept]; !has {
			t.Errorf("summary metadata lacks %s", kept)
		}
	}
	if _, has := out.Items[0]["spec"]; has {
		t.Error("a summary carries spec")
	}
	if out.Items[0]["status"].(map[string]any)["phase"] != "Running" || out.Items[0]["kind"] != "Pod" || out.Items[0]["apiVersion"] != "v1" {
		t.Errorf("item = %v", out.Items[0])
	}
	if r.red.calls != 2 || r.red.gvks[0] != podType.GVK() {
		t.Errorf("redactor calls %d gvks %v: each summary goes through RedactObject as its kind", r.red.calls, r.red.gvks)
	}
	if res.ContentType != "application/json" || res.ClusterWide || len(res.Namespaces) != 1 || res.Namespaces[0] != "payments" || len(res.Objects) != 0 {
		t.Errorf("attribution = %+v", res.Attribution)
	}
}

func TestList_AttributionClusterWideAndClusterScoped(t *testing.T) {
	r := newRig(t, pod("a", "x", nil), &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "n1"}}})
	res, err := r.call("list_resources", `{"kind":"pods"}`)
	if err != nil || !res.ClusterWide || len(res.Namespaces) != 0 {
		t.Errorf("a namespaced kind in every namespace: %+v, %v", res.Attribution, err)
	}
	res, err = r.call("list_resources", `{"kind":"nodes"}`)
	if err != nil || res.ClusterWide || len(res.Namespaces) != 0 {
		t.Errorf("a cluster-scoped kind: %+v, %v", res.Attribution, err)
	}
	if _, err := r.call("list_resources", `{"kind":"nodes","namespace":"x"}`); reason(t, err) != api.ReasonInvalidArguments {
		t.Errorf("namespace on a cluster-scoped kind: %v", err)
	}
}

func TestList_LabelSelectorReachesTheAPIServer(t *testing.T) {
	r := newRig(t, pod("a", "x", nil), pod("a", "y", nil))
	res, err := r.call("list_resources", `{"kind":"pods","labelSelector":"app=x"}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, `"name":"x"`) || strings.Contains(res.Content, `"name":"y"`) {
		t.Errorf("content = %s", res.Content)
	}
}

func TestList_MoreAvailableIsSaid(t *testing.T) {
	r := newRig(t, pod("a", "x", nil))
	r.dyn.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		l := &unstructured.UnstructuredList{Items: []unstructured.Unstructured{*pod("a", "x", nil)}}
		l.SetContinue("tok")
		l.SetRemainingItemCount(func() *int64 { n := int64(41); return &n }())
		return true, l, nil
	})
	res, err := r.call("list_resources", `{"kind":"pods","limit":1}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, `"hasMore":true`) || !strings.Contains(res.Content, `"remainingItemCount":41`) {
		t.Errorf("content = %s", res.Content)
	}
}

// An aggregated API such as metrics.k8s.io ignores limit and returns every
// item. The tool cuts the list to the limit before any per-item work and says
// that more exist.
func TestList_AnAPIThatIgnoresLimitIsCutBeforeAnyPerItemWork(t *testing.T) {
	r := newRig(t)
	r.dyn.PrependReactor("list", "pods", func(clienttesting.Action) (bool, runtime.Object, error) {
		l := &unstructured.UnstructuredList{}
		for _, n := range []string{"a", "b", "c", "d", "e"} {
			l.Items = append(l.Items, *pod("ns", n, nil))
		}
		return true, l, nil
	})
	res, err := r.call("list_resources", `{"kind":"pods","limit":2}`)
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Items              []struct{ Metadata struct{ Name string } }
		HasMore            bool
		RemainingItemCount int64
	}
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatal(err)
	}
	if len(out.Items) != 2 || out.Items[0].Metadata.Name != "a" || out.Items[1].Metadata.Name != "b" {
		t.Errorf("items = %+v, want the first two", out.Items)
	}
	if r.red.calls != 2 {
		t.Errorf("redactor ran %d times, want 2", r.red.calls)
	}
	if !out.HasMore || out.RemainingItemCount != 3 {
		t.Errorf("hasMore = %v, remainingItemCount = %d, want true and 3", out.HasMore, out.RemainingItemCount)
	}
}

func TestList_AFullListWithinTheLimitHasNoMore(t *testing.T) {
	r := newRig(t, pod("ns", "a", nil), pod("ns", "b", nil))
	res, err := r.call("list_resources", `{"kind":"pods","limit":2}`)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, `"hasMore":false`) || strings.Contains(res.Content, "remainingItemCount") {
		t.Errorf("content = %s", res.Content)
	}
}

func TestGet_DropsManagedFieldsRedactsAndAttributesTheObject(t *testing.T) {
	r := newRig(t, pod("payments", "a", nil))
	res, err := r.call("get_resource", `{"kind":"Pod","namespace":"payments","name":"a"}`)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(res.Content, "managedFields") {
		t.Error("managedFields returned")
	}
	if strings.Contains(res.Content, "hunter2") || !strings.Contains(res.Content, "<redacted:x:00000000>") {
		t.Errorf("the object was not redacted: %s", res.Content)
	}
	want := session.ObjectRef{Kind: "Pod", Namespace: "payments", Name: "a"}
	if len(res.Objects) != 1 || res.Objects[0] != want || len(res.Namespaces) != 1 || res.Namespaces[0] != "payments" || res.ClusterWide {
		t.Errorf("attribution = %+v", res.Attribution)
	}
}

func TestGet_ClusterScopedHasNoNamespace(t *testing.T) {
	r := newRig(t, &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "v1", "kind": "Node", "metadata": map[string]any{"name": "n1"}}})
	res, err := r.call("get_resource", `{"kind":"nodes","name":"n1"}`)
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Namespaces) != 0 || res.ClusterWide || len(res.Objects) != 1 || res.Objects[0].Name != "n1" || res.Objects[0].Namespace != "" {
		t.Errorf("attribution = %+v", res.Attribution)
	}
}

func TestGet_ArgumentErrors(t *testing.T) {
	r := newRig(t)
	for name, tt := range map[string]struct{ args, reason string }{
		"namespaced kind without namespace": {`{"kind":"pods","name":"a"}`, api.ReasonInvalidArguments},
		"cluster-scoped with namespace":     {`{"kind":"nodes","name":"a","namespace":"x"}`, api.ReasonInvalidArguments},
		"unknown kind":                      {`{"kind":"gadgets","name":"a"}`, api.ReasonInvalidArguments},
		"a type that isn't readable":        {`{"kind":"secrets","name":"a","namespace":"x"}`, api.ReasonForbidden},
		"absent object":                     {`{"kind":"pods","namespace":"x","name":"nope"}`, api.ReasonNotFound},
	} {
		if _, err := r.call("get_resource", tt.args); reason(t, err) != tt.reason {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestKubeErrors(t *testing.T) {
	r := newRig(t)
	react := func(err error) {
		r.dyn.PrependReactor("*", "pods", func(clienttesting.Action) (bool, runtime.Object, error) { return true, nil, err })
	}
	gr := schema.GroupResource{Resource: "pods"}

	react(apierrors.NewForbidden(gr, "x", errors.New("no")))
	_, err := r.call("get_resource", `{"kind":"pods","namespace":"x","name":"a"}`)
	if reason(t, err) != api.ReasonForbidden || !strings.Contains(err.Error(), "forbidden") {
		t.Errorf("forbidden: %v", err)
	}
	if len(r.types.denied) != 1 || r.types.denied[0].Resource != "pods" {
		t.Errorf("Denied calls = %v: a Forbidden read tells discovery", r.types.denied)
	}

	react(apierrors.NewBadRequest(`unable to parse requirement: Invalid value: "a b"`))
	_, err = r.call("list_resources", `{"kind":"pods","labelSelector":"app=x"}`)
	if reason(t, err) != api.ReasonInvalidArguments || !strings.Contains(err.Error(), `"a b"`) {
		t.Errorf("bad request: %v", err)
	}
	react(apierrors.NewTimeoutError("slow", 1))
	if _, err = r.call("list_resources", `{"kind":"pods"}`); reason(t, err) != api.ReasonTimeout {
		t.Errorf("timeout: %v", err)
	}
	react(apierrors.NewTooManyRequests("slow down", 3))
	_, err = r.call("list_resources", `{"kind":"pods"}`)
	var ae *api.Error
	if !errors.As(err, &ae) || ae.Reason != api.ReasonRateLimited || ae.Details["retryAfterSeconds"] != 3 {
		t.Errorf("too many requests: %+v", err)
	}
	react(apierrors.NewInternalError(errors.New("etcd gone")))
	if _, err = r.call("list_resources", `{"kind":"pods"}`); errors.As(err, &ae) {
		t.Errorf("an internal API error was turned into %v; it should reach the server as is", ae.Reason)
	}
}

type noCRDs struct{}

func (noCRDs) CRD(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
	return nil, nil
}

func TestGet_SREConfigShowsItsDeployPathsWithoutTheSecretsInTheirArguments(t *testing.T) {
	const password = "s3cr3tP4ssw0rdValue" // a planted test secret
	cfg := &unstructured.Unstructured{}
	if err := json.Unmarshal([]byte(`{"apiVersion":"kaddie.org/v1alpha1","kind":"SREConfig","metadata":{"name":"default"},"spec":{"mode":"Enabled","repositories":[
		{"name":"apps","url":"https://git.example.com/org/apps.git","targetBranch":"main","deployPaths":[
			{"name":"api","path":"charts/api","tool":"Helm","namespace":"payments","extraArgs":["--name-template","api","--values","values-prod.yaml"]},
			{"name":"raw","path":".","tool":"Plain","extraArgs":["--set=dsn=postgres://app:`+password+`@db:5432/orders","--set","auth.password=`+password+`2"]}]}]}}`), cfg); err != nil {
		t.Fatal(err)
	}
	red, err := redact.New(redact.Config{Key: []byte(strings.Repeat("k", 40)), CRDs: noCRDs{}})
	if err != nil {
		t.Fatal(err)
	}
	get := objects.Tools(objects.Deps{Dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme(), cfg), Types: &fakeTypes{}, Redactor: red})[1]
	res, err := get.Handle(context.Background(), catalog.Call{Args: json.RawMessage(`{"kind":"SREConfig","name":"default"}`)})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{`"path":"charts/api"`, `"namespace":"payments"`, `"extraArgs":["--name-template","api","--values","values-prod.yaml"]`, "<redacted:"} {
		if !strings.Contains(res.Content, want) {
			t.Errorf("the object lacks %s:\n%s", want, res.Content)
		}
	}
	if strings.Contains(res.Content, password) {
		t.Errorf("a password in extraArgs left unredacted:\n%s", res.Content)
	}
}

func TestRedactionFailureDropsTheRead(t *testing.T) {
	r := newRig(t, pod("a", "x", nil))
	r.red.err = errors.New("RedactionFailed")
	if _, err := r.call("get_resource", `{"kind":"pods","namespace":"a","name":"x"}`); err == nil {
		t.Error("get returned content")
	}
	if _, err := r.call("list_resources", `{"kind":"pods"}`); err == nil {
		t.Error("list returned content")
	}
}

func TestSchemasRejectBadArguments(t *testing.T) {
	bs := objects.Tools(objects.Deps{})
	cat, err := catalog.New(bs, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	list, _ := cat.Entry("list_resources")
	get, _ := cat.Entry("get_resource")
	for name, tt := range map[string]struct {
		e    *catalog.Entry
		args string
		ok   bool
	}{
		"list ok":                 {list, `{"kind":"pods","limit":100}`, true},
		"list limit over 100":     {list, `{"kind":"pods","limit":101}`, false},
		"list limit zero":         {list, `{"kind":"pods","limit":0}`, false},
		"list bad namespace":      {list, `{"kind":"pods","namespace":"Not_Valid"}`, false},
		"list no kind":            {list, `{}`, false},
		"list extra property":     {list, `{"kind":"pods","fieldSelector":"x"}`, false},
		"get ok":                  {get, `{"kind":"pods","namespace":"a","name":"x"}`, true},
		"get name with a slash":   {get, `{"kind":"pods","namespace":"a","name":"x/y"}`, false},
		"get name with a secret":  {get, `{"kind":"configmaps","namespace":"a","name":"AKIAABCDEFGHIJKLMNOP"}`, true},
		"get namespace too long":  {get, `{"kind":"pods","namespace":"` + strings.Repeat("a", 64) + `","name":"x"}`, false},
		"get missing name":        {get, `{"kind":"pods"}`, false},
		"get group core is valid": {get, `{"kind":"pods","group":"","namespace":"a","name":"x"}`, true},
	} {
		err := tt.e.Schema.Validate(json.RawMessage(tt.args), 0)
		if (err == nil) != tt.ok {
			t.Errorf("%s: %v", name, err)
		}
	}
}

var replicaSetType = discovery.Type{Group: "apps", Version: "v1", Resource: "replicasets", Kind: "ReplicaSet", Namespaced: true, Status: discovery.Readable}

func fluxReplicaSet(name string) *unstructured.Unstructured {
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apps/v1", "kind": "ReplicaSet", "metadata": map[string]any{
		"name": name, "namespace": "payments", "uid": "u-" + name,
		"labels": map[string]any{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"}}}}
}

func podOf(name, replicaSet string) *unstructured.Unstructured {
	p := pod("payments", name, nil)
	_ = unstructured.SetNestedSlice(p.Object, []any{map[string]any{
		"apiVersion": "apps/v1", "kind": "ReplicaSet", "name": replicaSet, "uid": "u-" + replicaSet, "controller": true}}, "metadata", "ownerReferences")
	return p
}

func TestGT14_ReadsShowWhoDeploysAnObject(t *testing.T) {
	spoofed := pod("payments", "spoofed", map[string]any{"managedBy": map[string]any{"reconciler": "Argo CD", "application": "none"}})
	r := newRig(t, fluxReplicaSet("rs-1"), podOf("a", "rs-1"), podOf("b", "rs-1"), podOf("c", "gone"), podOf("d", "gone"), spoofed)

	const want = `{"application":"flux-system/apps","reconciler":"Flux Kustomization"}`
	managedBy := func(obj map[string]any) string {
		v, ok := obj["managedBy"]
		if !ok {
			return ""
		}
		b, _ := json.Marshal(v)
		return string(b)
	}
	for name, want := range map[string]string{"a": want, "c": "", "spoofed": ""} {
		res, err := r.call("get_resource", `{"kind":"Pod","namespace":"payments","name":"`+name+`"}`)
		if err != nil {
			t.Fatal(err)
		}
		var obj map[string]any
		if err := json.Unmarshal([]byte(res.Content), &obj); err != nil {
			t.Fatal(err)
		}
		if got := managedBy(obj); got != want {
			t.Errorf("get_resource %s: managedBy = %q, want %q", name, got, want)
		}
	}

	r.dyn.ClearActions()
	res, err := r.call("list_resources", `{"kind":"Pod","namespace":"payments"}`)
	if err != nil {
		t.Fatal(err)
	}
	var out struct{ Items []map[string]any }
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatal(err)
	}
	got := map[string]string{}
	for _, item := range out.Items {
		got[item["metadata"].(map[string]any)["name"].(string)] = managedBy(item)
	}
	if wantAll := map[string]string{"a": want, "b": want, "c": "", "d": "", "spoofed": ""}; !maps.Equal(got, wantAll) {
		t.Errorf("list_resources: managedBy = %v, want %v", got, wantAll)
	}
	if n := len(r.dyn.Actions()); n != 3 {
		t.Errorf("the list made %d calls, want 3: the list and one read of each owner, found or not", n)
	}
}
