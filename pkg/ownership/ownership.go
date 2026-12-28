// Package ownership reads the marks a reconciler leaves on the objects it
// deploys from git (GitOps §7.4).
package ownership

import (
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
)

// The reconcilers whose marks are known.
const (
	ArgoCD            = "Argo CD"
	FluxKustomization = "Flux Kustomization"
	FluxHelmRelease   = "Flux HelmRelease"
)

const argoTrackingID = "argocd.argoproj.io/tracking-id"

// fluxMarks are the label prefixes of Flux's reconcilers. Each sets a name and
// a namespace label.
var fluxMarks = []struct{ reconciler, prefix string }{
	{FluxKustomization, "kustomize.toolkit.fluxcd.io/"},
	{FluxHelmRelease, "helm.toolkit.fluxcd.io/"},
}

// Owner is who deploys an object.
type Owner struct {
	// Reconciler is ArgoCD, FluxKustomization or FluxHelmRelease.
	Reconciler string
	// Application is the Argo CD application as the tracking id names it, or
	// the namespace/name of the Kustomization or HelmRelease.
	Application string
}

// Of returns the owner that the marks on obj, an object of kind gvk, name.
func Of(obj metav1.Object, gvk schema.GroupVersionKind) (Owner, bool) {
	if app, ok := argoApplication(obj, gvk); ok {
		return Owner{ArgoCD, app}, true
	}
	labels := obj.GetLabels()
	for _, m := range fluxMarks {
		name, namespace := labels[m.prefix+"name"], labels[m.prefix+"namespace"]
		if name != "" && namespace != "" {
			return Owner{m.reconciler, namespace + "/" + name}, true
		}
	}
	return Owner{}, false
}

// argoApplication reads the tracking id, <application>:<group>/<kind>:<namespace>/<name>.
// An id that names another object was copied along with the annotations and is
// no mark. Argo CD writes the application's destination namespace for a
// cluster-scoped object, so the namespace counts only when obj has one.
func argoApplication(obj metav1.Object, gvk schema.GroupVersionKind) (string, bool) {
	app, rest, _ := strings.Cut(obj.GetAnnotations()[argoTrackingID], ":")
	kind, address, _ := strings.Cut(rest, ":")
	namespace, name, _ := strings.Cut(address, "/")
	if app == "" || kind != gvk.Group+"/"+gvk.Kind || name != obj.GetName() ||
		obj.GetNamespace() != "" && namespace != obj.GetNamespace() {
		return "", false
	}
	return app, true
}
