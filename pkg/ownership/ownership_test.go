package ownership_test

import (
	"context"
	"errors"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kaddieorg/kaddie/pkg/ownership"
)

func TestOf(t *testing.T) {
	deployment := schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Deployment"}
	service := schema.GroupVersionKind{Version: "v1", Kind: "Service"}
	clusterRole := schema.GroupVersionKind{Group: "rbac.authorization.k8s.io", Version: "v1", Kind: "ClusterRole"}
	type marks = map[string]string
	argo := func(id string) marks { return marks{"argocd.argoproj.io/tracking-id": id} }
	tests := []struct {
		name            string
		gvk             schema.GroupVersionKind
		namespace, obj  string
		annotations     marks
		labels          marks
		reconciler, app string // empty for no owner
	}{
		{name: "Argo CD", gvk: deployment, namespace: "shop", obj: "api", annotations: argo("shop-prod:apps/Deployment:shop/api"), reconciler: "Argo CD", app: "shop-prod"},
		{name: "Argo CD, core group", gvk: service, namespace: "shop", obj: "api", annotations: argo("shop-prod:/Service:shop/api"), reconciler: "Argo CD", app: "shop-prod"},
		{name: "Argo CD, cluster-scoped", gvk: clusterRole, obj: "shop:reader", annotations: argo("shop-prod:rbac.authorization.k8s.io/ClusterRole:argocd/shop:reader"), reconciler: "Argo CD", app: "shop-prod"},
		{name: "Argo CD id of another name", gvk: deployment, namespace: "shop", obj: "api-copy", annotations: argo("shop-prod:apps/Deployment:shop/api")},
		{name: "Argo CD id of another namespace", gvk: deployment, namespace: "test", obj: "api", annotations: argo("shop-prod:apps/Deployment:shop/api")},
		{name: "Argo CD id of another kind", gvk: service, namespace: "shop", obj: "api", annotations: argo("shop-prod:apps/Deployment:shop/api")},
		{name: "Argo CD id with no application", gvk: deployment, namespace: "shop", obj: "api", annotations: argo(":apps/Deployment:shop/api")},
		{name: "Argo CD id cut short", gvk: deployment, namespace: "shop", obj: "api", annotations: argo("shop-prod")},
		{name: "Flux Kustomization", gvk: deployment, namespace: "shop", obj: "api",
			labels:     marks{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"},
			reconciler: "Flux Kustomization", app: "flux-system/apps"},
		{name: "Flux HelmRelease", gvk: deployment, namespace: "shop", obj: "api",
			labels:     marks{"helm.toolkit.fluxcd.io/name": "shop", "helm.toolkit.fluxcd.io/namespace": "shop"},
			reconciler: "Flux HelmRelease", app: "shop/shop"},
		{name: "half a Flux pair", gvk: deployment, namespace: "shop", obj: "api", labels: marks{"kustomize.toolkit.fluxcd.io/name": "apps"}},
		{name: "half of each Flux pair", gvk: deployment, namespace: "shop", obj: "api",
			labels: marks{"kustomize.toolkit.fluxcd.io/name": "apps", "helm.toolkit.fluxcd.io/namespace": "shop"}},
		{name: "what Helm itself sets", gvk: deployment, namespace: "shop", obj: "api",
			labels: marks{"app.kubernetes.io/instance": "shop"}, annotations: marks{"meta.helm.sh/release-name": "shop", "meta.helm.sh/release-namespace": "shop"}},
		{name: "no marks", gvk: deployment, namespace: "shop", obj: "api"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			obj := &metav1.ObjectMeta{Namespace: tt.namespace, Name: tt.obj, Annotations: tt.annotations, Labels: tt.labels}
			got, ok := ownership.Of(obj, tt.gvk)
			if want := (ownership.Owner{Reconciler: tt.reconciler, Application: tt.app}); got != want || ok != (tt.reconciler != "") {
				t.Errorf("Of = %+v, %v, want %+v", got, ok, want)
			}
		})
	}
}

const trackingID = "argocd.argoproj.io/tracking-id"

// cluster holds the objects an owner walk can read, by kind, namespace and name.
type cluster struct {
	objects map[string]*metav1.ObjectMeta
	reads   int
}

func (c *cluster) get(_ context.Context, gvk schema.GroupVersionKind, namespace, name string) (metav1.Object, error) {
	c.reads++
	for _, key := range []string{gvk.Kind + " " + namespace + "/" + name, gvk.Kind + " /" + name} {
		if obj, ok := c.objects[key]; ok {
			return obj, nil
		}
	}
	return nil, nil
}

func ownedBy(kind, name string, controller bool) []metav1.OwnerReference {
	return []metav1.OwnerReference{{APIVersion: "apps/v1", Kind: kind, Name: name, UID: types.UID("uid-" + name), Controller: &controller}}
}

func TestManaged(t *testing.T) {
	pod := func(owners []metav1.OwnerReference) *metav1.ObjectMeta {
		return &metav1.ObjectMeta{Namespace: "shop", Name: "api-1-x", OwnerReferences: owners}
	}
	markedDeployment := &metav1.ObjectMeta{Namespace: "shop", Name: "api", UID: "uid-api", Annotations: map[string]string{trackingID: "shop-prod:apps/Deployment:shop/api"}}
	replicaSet := func(owners []metav1.OwnerReference) *metav1.ObjectMeta {
		return &metav1.ObjectMeta{Namespace: "shop", Name: "api-1", UID: "uid-api-1", OwnerReferences: owners}
	}
	fluxLabels := map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"}
	argo := ownership.Owner{Reconciler: "Argo CD", Application: "shop-prod"}
	flux := ownership.Owner{Reconciler: "Flux Kustomization", Application: "flux-system/apps"}
	tests := []struct {
		name    string
		pod     *metav1.ObjectMeta
		objects map[string]*metav1.ObjectMeta
		want    ownership.Owner
	}{
		{"a Pod of a marked Deployment", pod(ownedBy("ReplicaSet", "api-1", true)), map[string]*metav1.ObjectMeta{
			"ReplicaSet shop/api-1": replicaSet(ownedBy("Deployment", "api", true)), "Deployment shop/api": markedDeployment}, argo},
		{"the object's own mark wins", &metav1.ObjectMeta{Namespace: "shop", Name: "api-1-x", Labels: fluxLabels, OwnerReferences: ownedBy("Deployment", "api", true)},
			map[string]*metav1.ObjectMeta{"Deployment shop/api": markedDeployment}, flux},
		{"an owner that isn't the controller", pod(ownedBy("Deployment", "api", false)), map[string]*metav1.ObjectMeta{"Deployment shop/api": markedDeployment}, ownership.Owner{}},
		{"a cluster-scoped owner", pod(ownedBy("Tenant", "shop", true)), map[string]*metav1.ObjectMeta{
			"Tenant /shop": {Name: "shop", UID: "uid-shop", Labels: fluxLabels}}, flux},
		{"an owner that doesn't exist in the object's namespace", pod(ownedBy("Deployment", "api", true)), map[string]*metav1.ObjectMeta{
			"Deployment other/api": markedDeployment}, ownership.Owner{}},
		{"an owner replaced by another of its name", pod(ownedBy("Deployment", "api", true)), map[string]*metav1.ObjectMeta{
			"Deployment shop/api": {Namespace: "shop", Name: "api", UID: "uid-new", Annotations: markedDeployment.Annotations}}, ownership.Owner{}},
		{"unmarked all the way up", pod(ownedBy("ReplicaSet", "api-1", true)), map[string]*metav1.ObjectMeta{
			"ReplicaSet shop/api-1": replicaSet(nil)}, ownership.Owner{}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c := &cluster{objects: tt.objects}
			got, ok, err := ownership.Managed(t.Context(), tt.pod, schema.GroupVersionKind{Version: "v1", Kind: "Pod"}, c.get)
			if err != nil || got != tt.want || ok != (tt.want != ownership.Owner{}) {
				t.Errorf("Managed = %+v, %v, %v, want %+v", got, ok, err, tt.want)
			}
		})
	}
}

func TestManagedEndsOnALoopOfOwners(t *testing.T) {
	a := &metav1.ObjectMeta{Namespace: "shop", Name: "a", UID: "uid-a", OwnerReferences: ownedBy("Thing", "b", true)}
	b := &metav1.ObjectMeta{Namespace: "shop", Name: "b", UID: "uid-b", OwnerReferences: ownedBy("Thing", "a", true)}
	c := &cluster{objects: map[string]*metav1.ObjectMeta{"Thing shop/a": a, "Thing shop/b": b}}
	_, ok, err := ownership.Managed(t.Context(), a, schema.GroupVersionKind{Group: "apps", Version: "v1", Kind: "Thing"}, c.get)
	if ok || err != nil || c.reads != 10 {
		t.Errorf("Managed = %v, %v after %d reads, want unmanaged after 10", ok, err, c.reads)
	}
}

func TestManagedReturnsAReadError(t *testing.T) {
	down := errors.New("no answer")
	pod := &metav1.ObjectMeta{Namespace: "shop", Name: "x", OwnerReferences: ownedBy("Deployment", "api", true)}
	_, ok, err := ownership.Managed(t.Context(), pod, schema.GroupVersionKind{Version: "v1", Kind: "Pod"},
		func(context.Context, schema.GroupVersionKind, string, string) (metav1.Object, error) {
			return nil, down
		})
	if ok || !errors.Is(err, down) {
		t.Errorf("Managed = %v, %v, want the read's error", ok, err)
	}
}

func TestOwnerString(t *testing.T) {
	for owner, want := range map[ownership.Owner]string{
		{Reconciler: ownership.ArgoCD, Application: "shop"}:                   "Argo CD application `shop`",
		{Reconciler: ownership.FluxKustomization, Application: "flux/apps"}:   "Flux Kustomization `flux/apps`",
		{Reconciler: ownership.FluxHelmRelease, Application: "shop/frontend"}: "Flux HelmRelease `shop/frontend`",
	} {
		if got := owner.String(); got != want {
			t.Errorf("String = %q, want %q", got, want)
		}
	}
}
