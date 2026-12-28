//go:build envtest

package envtest

import (
	"encoding/json"
	"slices"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	k8sschema "k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

const deploymentJSON = `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"payments"},
"spec":{"replicas":2,"selector":{"matchLabels":{"app":"api"}},"template":{"metadata":{"labels":{"app":"api"}},
"spec":{"containers":[{"name":"api","image":"example.com/api:1"},{"name":"sidecar","image":"example.com/sidecar:1"}]}}}}`

// TestProposal_ExactOnRealDryRuns feeds EvaluateExact what a real 1.28 API
// server returns from server-side dry runs, which the conformance vectors
// only imitate: managedFields, resourceVersion, generation and defaulted
// fields must not raise findings, and a real protected change must.
func TestProposal_ExactOnRealDryRuns(t *testing.T) {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: "payments"}}
	if err := k8s.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	deployments := dyn.Resource(k8sschema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}).Namespace("payments")
	pods := dyn.Resource(k8sschema.GroupVersionResource{Version: "v1", Resource: "pods"}).Namespace("payments")
	var obj unstructured.Unstructured
	if err := json.Unmarshal([]byte(deploymentJSON), &obj.Object); err != nil {
		t.Fatal(err)
	}
	if _, err := deployments.Create(ctx, &obj, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	live, err := deployments.Get(ctx, "api", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	liveJSON, err := live.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	template, err := json.Marshal(live.Object["spec"].(map[string]any)["template"])
	if err != nil {
		t.Fatal(err)
	}
	relabelled := `[{"op":"replace","path":"/spec/template","value":` + string(template) + `},` +
		`{"op":"add","path":"/spec/template/metadata/labels/tier","value":"web"}]`

	dryRun := []string{metav1.DryRunAll}
	tests := []struct {
		name      string
		req       v1alpha1.RequestFields
		wantExact []string
	}{
		{
			name: "a replicas change by strategic merge patch",
			req:  patch(types.StrategicMergePatchType, `{"spec":{"replicas":5}}`),
		},
		{
			name:      "an image change by strategic merge patch",
			req:       patch(types.StrategicMergePatchType, `{"spec":{"template":{"spec":{"containers":[{"name":"api","image":"example.com/api:2"}]}}}}`),
			wantExact: []string{"WorkloadField **.containers[*].image Request"},
		},
		{
			name:      "an exec liveness probe added by strategic merge patch",
			req:       patch(types.StrategicMergePatchType, `{"spec":{"template":{"spec":{"containers":[{"name":"api","livenessProbe":{"exec":{"command":["sh","-c","true"]}}}]}}}}`),
			wantExact: []string{"WorkloadField **.livenessProbe.exec Request"},
		},
		{
			name:      "a postStart hook added by strategic merge patch",
			req:       patch(types.StrategicMergePatchType, `{"spec":{"template":{"spec":{"containers":[{"name":"api","lifecycle":{"postStart":{"exec":{"command":["sh","-c","true"]}}}}]}}}}`),
			wantExact: []string{"WorkloadField **.lifecycle Request"},
		},
		{
			name: "the template replaced with itself plus a label, by JSON Patch",
			req:  patch(types.JSONPatchType, relabelled),
		},
		{
			name: "a pod create, whose dry run adds defaults the body doesn't set",
			req: v1alpha1.RequestFields{
				Verb: "create", APIVersion: "v1", Resource: "pods", Namespace: "payments",
				Body: `{"apiVersion":"v1","kind":"Pod","metadata":{"name":"debug"},"spec":{"containers":[{"name":"c","image":"example.com/debug:1"}]}}`,
			},
			wantExact: []string{"WorkloadField **.containers[*].image Request"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obs := proposal.Observed{Request: 0}
			if tt.req.Verb == "create" {
				var body unstructured.Unstructured
				if err := json.Unmarshal([]byte(tt.req.Body), &body.Object); err != nil {
					t.Fatal(err)
				}
				out, err := pods.Create(ctx, &body, metav1.CreateOptions{DryRun: dryRun})
				if err != nil {
					t.Fatal(err)
				}
				obs.DryRun = mustJSON(t, out)
			} else {
				out, err := deployments.Patch(ctx, "api", types.PatchType(tt.req.PatchType), []byte(tt.req.Body), metav1.PatchOptions{DryRun: dryRun})
				if err != nil {
					t.Fatal(err)
				}
				obs.Live, obs.DryRun = liveJSON, mustJSON(t, out)
			}
			p := &v1alpha1.SREProposal{
				ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: systemNamespace},
				Spec: v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeAPI, Justification: "test",
					API: &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{{RequestFields: tt.req}}}},
			}
			var got []string
			for _, f := range proposal.EvaluateExact(p, []proposal.Observed{obs}, schema.Vendored()) {
				got = append(got, string(f.Reason)+" "+f.Field+" "+string(f.Source))
			}
			slices.Sort(got)
			if !slices.Equal(got, tt.wantExact) {
				t.Fatalf("exact findings = %q, want %q", got, tt.wantExact)
			}
		})
	}
}

func patch(pt types.PatchType, body string) v1alpha1.RequestFields {
	return v1alpha1.RequestFields{Verb: "patch", APIVersion: "apps/v1", Resource: "deployments",
		Namespace: "payments", Name: "api", PatchType: v1alpha1.PatchType(pt), Body: body}
}

func mustJSON(t *testing.T, u *unstructured.Unstructured) []byte {
	t.Helper()
	b, err := u.MarshalJSON()
	if err != nil {
		t.Fatal(err)
	}
	return b
}

// TestProposal_ExactReadRoleOnRealDryRuns checks the kaddie-agent-read
// exception against what a real server returns for a ClusterRole dry run,
// which carries apiVersion and kind, so the exact check that requires them
// doesn't reject every real role.
func TestProposal_ExactReadRoleOnRealDryRuns(t *testing.T) {
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	roles := dyn.Resource(k8sschema.GroupVersionResource{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles"})
	seed := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "rbac.authorization.k8s.io/v1", "kind": "ClusterRole",
		"metadata": map[string]any{"name": "kaddie-agent-read"},
		"rules":    []any{map[string]any{"apiGroups": []any{""}, "resources": []any{"pods"}, "verbs": []any{"get", "list", "watch"}}},
	}}
	if _, err := roles.Create(ctx, seed, metav1.CreateOptions{}); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	live, err := roles.Get(ctx, "kaddie-agent-read", metav1.GetOptions{})
	if err != nil {
		t.Fatal(err)
	}
	tests := []struct {
		name string
		rule string
		want []string
	}{
		{"a read-only rule", `{"apiGroups":["cert-manager.io"],"resources":["certificates"],"verbs":["get","list","watch"]}`, nil},
		{"a rule on secrets", `{"apiGroups":[""],"resources":["secrets"],"verbs":["get"]}`, []string{"ReadRoleRule"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			body := `[{"op":"add","path":"/rules/-","value":` + tt.rule + `}]`
			out, err := roles.Patch(ctx, "kaddie-agent-read", types.JSONPatchType, []byte(body), metav1.PatchOptions{DryRun: []string{metav1.DryRunAll}})
			if err != nil {
				t.Fatal(err)
			}
			p := &v1alpha1.SREProposal{
				ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: systemNamespace},
				Spec: v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeAPI, Justification: "test",
					API: &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{{RequestFields: v1alpha1.RequestFields{
						Verb: "patch", APIVersion: "rbac.authorization.k8s.io/v1", Resource: "clusterroles",
						Name: "kaddie-agent-read", PatchType: v1alpha1.PatchTypeJSONPatch, Body: body}}}}},
			}
			obs := proposal.Observed{Request: 0, Live: mustJSON(t, live), DryRun: mustJSON(t, out)}
			var got []string
			for _, f := range proposal.EvaluateExact(p, []proposal.Observed{obs}, schema.Vendored()) {
				got = append(got, string(f.Reason))
			}
			if !slices.Equal(got, tt.want) {
				t.Fatalf("exact findings = %q, want %q", got, tt.want)
			}
		})
	}
}

// TestProposal_RepositoryProposalOnARealServer runs built repository proposals
// against a real SREConfig, whose list is empty at first and whose defaults
// the server fills in: the dry run raises no finding, and the patch registers
// the repository, then replaces its deploy paths.
func TestProposal_RepositoryProposalOnARealServer(t *testing.T) {
	setMode(t, v1alpha1.ModeEnabled)
	dyn, err := dynamic.NewForConfig(cfg)
	if err != nil {
		t.Fatal(err)
	}
	configs := dyn.Resource(v1alpha1.GroupVersion.WithResource("sreconfigs"))
	want := v1alpha1.Repository{Name: "shop", URL: "https://git.example.com/org/shop.git", TargetBranch: "main",
		DeployPaths: []v1alpha1.DeployPath{{Name: "shop", Path: "deploy", Tool: "Plain"}}}
	for _, path := range []string{"deploy", "charts/shop"} {
		want.DeployPaths[0].Path = path
		var live v1alpha1.SREConfig
		if err := k8s.Get(ctx, client.ObjectKey{Name: v1alpha1.SREConfigName}, &live); err != nil {
			t.Fatal(err)
		}
		spec, err := proposal.BuildRepositoryProposal(&live, want, "test")
		if err != nil {
			t.Fatal(err)
		}
		before, err := configs.Get(ctx, v1alpha1.SREConfigName, metav1.GetOptions{})
		if err != nil {
			t.Fatal(err)
		}
		body := []byte(spec.API.Requests[0].Body)
		out, err := configs.Patch(ctx, v1alpha1.SREConfigName, types.JSONPatchType, body, metav1.PatchOptions{DryRun: []string{metav1.DryRunAll}})
		if err != nil {
			t.Fatal(err)
		}
		p := &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: "p", Namespace: systemNamespace}, Spec: spec}
		obs := proposal.Observed{Live: mustJSON(t, before), DryRun: mustJSON(t, out)}
		if got := proposal.EvaluateExact(p, []proposal.Observed{obs}, schema.Vendored()); len(got) != 0 {
			t.Errorf("exact findings = %+v, want none", got)
		}
		if _, err := configs.Patch(ctx, v1alpha1.SREConfigName, types.JSONPatchType, body, metav1.PatchOptions{}); err != nil {
			t.Fatal(err)
		}
		if err := k8s.Get(ctx, client.ObjectKey{Name: v1alpha1.SREConfigName}, &live); err != nil {
			t.Fatal(err)
		}
		if r := live.Spec.Repositories; len(r) != 1 || r[0].Name != "shop" || len(r[0].DeployPaths) != 1 || r[0].DeployPaths[0].Path != path {
			t.Errorf("repositories = %+v, want shop with the deploy path %s", r, path)
		}
	}
}
