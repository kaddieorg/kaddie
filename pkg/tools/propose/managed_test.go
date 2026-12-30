package propose_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	clienttesting "k8s.io/client-go/testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
)

func (f fakeTypes) ResolveReadable(_ context.Context, kind string, group *string) (discovery.Type, error) {
	for _, t := range f {
		if t.Status == discovery.Readable && t.Group == *group && (t.Kind == kind || t.Resource == kind) {
			return t, nil
		}
	}
	return discovery.Type{}, errors.New("not readable")
}

func (fakeTypes) Denied(discovery.Type) {}

type marks struct{ annotations, labels map[string]any }

var (
	unmarked  = marks{}
	argoCD    = marks{annotations: map[string]any{"argocd.argoproj.io/tracking-id": "shop-prod:apps/Deployment:payments/api"}}
	fluxKust  = marks{labels: map[string]any{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"}}
	fluxHelm  = marks{labels: map[string]any{"helm.toolkit.fluxcd.io/name": "shop", "helm.toolkit.fluxcd.io/namespace": "payments"}}
	plainHelm = marks{labels: map[string]any{"app.kubernetes.io/instance": "shop"}, annotations: map[string]any{"meta.helm.sh/release-name": "shop"}}
)

// live is an object in the namespace payments, owned by the controller given
// as "Kind/name", if any.
func live(apiVersion, kind, name string, m marks, controller string) *unstructured.Unstructured {
	meta := map[string]any{"namespace": "payments", "name": name, "uid": kind + "/" + name}
	if m.annotations != nil {
		meta["annotations"] = m.annotations
	}
	if m.labels != nil {
		meta["labels"] = m.labels
	}
	if ownerKind, ownerName, ok := strings.Cut(controller, "/"); ok {
		meta["ownerReferences"] = []any{map[string]any{"apiVersion": "apps/v1", "kind": ownerKind, "name": ownerName, "uid": controller, "controller": true}}
	}
	return &unstructured.Unstructured{Object: map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta}}
}

func deployment(m marks) *unstructured.Unstructured {
	return live("apps/v1", "Deployment", "api", m, "")
}

func readRole(m marks) *unstructured.Unstructured {
	role := live("rbac.authorization.k8s.io/v1", "ClusterRole", proposal.AgentReadRole, m, "")
	unstructured.RemoveNestedField(role.Object, "metadata", "namespace")
	return role
}

func proposeArgs(explanation string, reqs ...v1alpha1.RequestFields) string {
	args := map[string]any{"requests": reqs, "justification": "the api is out of capacity"}
	if explanation != "" {
		args["riskExplanation"] = explanation
	}
	b, _ := json.Marshal(args)
	return string(b)
}

func patchOf(apiVersion, resource, name string) v1alpha1.RequestFields {
	return v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbPatch, APIVersion: apiVersion, Resource: resource, Namespace: "payments", Name: name,
		PatchType: v1alpha1.PatchTypeMergePatch, Body: `{"metadata":{"labels":{"team":"a"}}}`}
}

func deleteOf(apiVersion, resource, name string) v1alpha1.RequestFields {
	return v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbDelete, APIVersion: apiVersion, Resource: resource, Namespace: "payments", Name: name}
}

func wantManaged(t *testing.T, e *api.Error, requests []int, naming ...string) {
	t.Helper()
	if e == nil || e.Reason != api.ReasonReconcilerManaged {
		t.Fatalf("err = %v, want ReconcilerManaged", e)
	}
	if got, _ := e.Details["requests"].([]int); !slices.Equal(got, requests) {
		t.Errorf("details = %v, want requests %v", e.Details, requests)
	}
	for _, s := range append(naming, "propose_git") {
		if !strings.Contains(e.Message, s) {
			t.Errorf("the message doesn't name %q:\n%s", s, e.Message)
		}
	}
}

func TestGT14_ProposeRefusesAChangeOfAnObjectAReconcilerDeploys(t *testing.T) {
	scale := patchOf("apps/v1", "deployments", "api")
	scale.Subresource, scale.Body = "scale", `{"spec":{"replicas":3}}`
	pod := live("v1", "Pod", "api-1-x", unmarked, "ReplicaSet/api-1")
	replicaSet := live("apps/v1", "ReplicaSet", "api-1", unmarked, "Deployment/api")
	for _, tt := range []struct {
		name  string
		live  []runtime.Object
		req   v1alpha1.RequestFields
		owner string
	}{
		{"Argo CD", []runtime.Object{deployment(argoCD)}, patchOf("apps/v1", "deployments", "api"), "Argo CD application `shop-prod`"},
		{"Flux Kustomization", []runtime.Object{deployment(fluxKust)}, patchOf("apps/v1", "deployments", "api"), "Flux Kustomization `flux-system/apps`"},
		{"Flux HelmRelease", []runtime.Object{deployment(fluxHelm)}, patchOf("apps/v1", "deployments", "api"), "Flux HelmRelease `payments/shop`"},
		{"a delete", []runtime.Object{deployment(argoCD)}, deleteOf("apps/v1", "deployments", "api"), "Argo CD application `shop-prod`"},
		{"a subresource", []runtime.Object{deployment(argoCD)}, scale, "Argo CD application `shop-prod`"},
		{"the top-level owner", []runtime.Object{pod, replicaSet, deployment(argoCD)}, deleteOf("v1", "pods", "api-1-x"), "Argo CD application `shop-prod`"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, withLive(tt.live...))
			_, e := r.propose(proposeArgs("", tt.req))
			wantManaged(t, e, []int{0}, tt.owner)
			r.wantNothingCreated()
		})
	}
}

func TestGT14_ProposeAcceptsWhatNoReconcilerWouldUndo(t *testing.T) {
	create := v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbCreate, APIVersion: "v1", Resource: "configmaps", Namespace: "payments",
		Body: `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"api","namespace":"payments"}}`}
	markedConfigMap := live("v1", "ConfigMap", "api", fluxKust, "")
	for _, tt := range []struct {
		name string
		live []runtime.Object
		req  v1alpha1.RequestFields
	}{
		{"unmarked", []runtime.Object{deployment(unmarked)}, patchOf("apps/v1", "deployments", "api")},
		{"only what Helm sets", []runtime.Object{deployment(plainHelm)}, patchOf("apps/v1", "deployments", "api")},
		{"a create", []runtime.Object{markedConfigMap}, create},
		{"a missing target", nil, patchOf("apps/v1", "deployments", "api")},
		{"a kind the agent can't read", []runtime.Object{live("example.com/v1", "Gadget", "api", fluxKust, "")}, patchOf("example.com/v1", "gadgets", "api")},
		{"an owner the agent can't read", []runtime.Object{live("v1", "Pod", "x", unmarked, "StatefulSet/api"), live("apps/v1", "StatefulSet", "api", fluxKust, "")}, patchOf("v1", "pods", "x")},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, withLive(tt.live...))
			r.mustPropose(proposeArgs("", tt.req))
		})
	}
}

func TestGT14_ProposeNamesEveryManagedRequestBeforeItAsksForARiskExplanation(t *testing.T) {
	r := newRig(t, withLive(deployment(argoCD), live("v1", "ConfigMap", "own", unmarked, ""), live("v1", "ConfigMap", "deployed", fluxKust, "")))
	image := patchOf("apps/v1", "deployments", "api")
	image.Body = `{"spec":{"template":{"spec":{"hostNetwork":true}}}}`
	reqs := []v1alpha1.RequestFields{image, patchOf("v1", "configmaps", "own"), deleteOf("v1", "configmaps", "deployed")}
	for _, explanation := range []string{"", "ReconcilerManaged, WorkloadField: needed now"} {
		_, e := r.propose(proposeArgs(explanation, reqs...))
		wantManaged(t, e, []int{0, 2}, "payments/api", "payments/deployed", "Argo CD application `shop-prod`", "Flux Kustomization `flux-system/apps`")
	}
	r.wantNothingCreated()
}

func TestProposeReadsNoSecretForItsMarks(t *testing.T) {
	r := newRig(t, withLive(live("v1", "Secret", "db", fluxKust, "")))
	r.mustPropose(proposeArgs("Secret: rotate it", deleteOf("v1", "secrets", "db")))
	if calls := r.dyn.Actions(); len(calls) != 0 {
		t.Errorf("propose made the calls %v, want none", calls)
	}
}

func TestGT14_AMarkedSREConfigTakesOnlyARepositoryProposal(t *testing.T) {
	config := func(body string) v1alpha1.RequestFields {
		return v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbPatch, APIVersion: "kaddie.org/v1alpha1", Resource: "sreconfigs", Name: "default",
			PatchType: v1alpha1.PatchTypeMergePatch, Body: body}
	}
	r := newRig(t, withConfigMark("platform:kaddie.org/SREConfig:argocd/default"))
	_, e := r.propose(proposeArgs("KaddieObject: pause it", config(`{"spec":{"mode":"ExecutionPaused"}}`)))
	wantManaged(t, e, []int{0}, "Argo CD application `platform`")
	r.wantNothingCreated()

	pc := r.mustPropose(proposeArgs("", addRepository("shop", "https://git.example.com/shop.git", "main", "")))
	if want := "Argo CD application `platform` deploys SREConfig/default from git, so a sync may remove this entry."; !strings.HasSuffix(pc.Message, want) {
		t.Errorf("message = %q, want it to end with %q", pc.Message, want)
	}
}

func TestT48_GT33_AReadRequestIsRefusedWhileAReconcilerDeploysTheReadRole(t *testing.T) {
	r := newRig(t, withLive(readRole(fluxHelm)))
	_, e := r.proposeRead("cert-manager.io", "certificates")
	wantManaged(t, e, nil, "Flux HelmRelease `payments/shop`", "agentRead.extraResources", `group: "cert-manager.io", resource: "certificates"`)
	if _, e := r.proposeRead("", "pods"); e == nil || e.Reason != api.ReasonReadAlreadyGranted {
		t.Errorf("a readable type: %v, want ReadAlreadyGranted", e)
	}

	narrower := readRequest("cert-manager.io", "certificates")
	narrower.Body = strings.Replace(narrower.Body, `"get","list","watch"`, `"get"`, 1)
	_, e = r.propose(proposeArgs("", narrower))
	wantManaged(t, e, []int{0}, "Flux HelmRelease `payments/shop`")
	r.wantNothingCreated()
}

func TestAReadRequestIsAcceptedOnAReadRoleItCannotCheck(t *testing.T) {
	r := newRig(t, withLive(readRole(fluxHelm)))
	r.dyn.PrependReactor("get", "clusterroles", func(clienttesting.Action) (bool, runtime.Object, error) {
		return true, nil, apierrors.NewForbidden(schema.GroupResource{Resource: "clusterroles"}, proposal.AgentReadRole, fmt.Errorf("no"))
	})
	if _, e := r.proposeRead("cert-manager.io", "certificates"); e != nil {
		t.Errorf("propose: %v", e)
	}
}
