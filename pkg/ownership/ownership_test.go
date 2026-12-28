package ownership_test

import (
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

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
