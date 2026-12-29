// Package ownership reads the marks a reconciler leaves on the objects it
// deploys from git, on the object itself or on the objects that own it
// (GitOps §7.4).
package ownership

import (
	"context"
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
	Reconciler string `json:"reconciler"`
	// Application is the Argo CD application as the tracking id names it, or
	// the namespace/name of the Kustomization or HelmRelease.
	Application string `json:"application"`
}

// String names the owner in a sentence: "Argo CD application `shop`".
func (o Owner) String() string {
	who := o.Reconciler
	if who == ArgoCD {
		who += " application"
	}
	return who + " `" + o.Application + "`"
}

// maxOwners bounds the walk, and so ends one along owner references that form
// a loop.
const maxOwners = 10

// Get reads the object that a controller owner reference names. namespace is
// that of the object holding the reference, which a cluster-scoped owner
// doesn't have. Get returns nil for an object that is missing or that the
// caller can't read; an error ends the walk and is returned.
type Get func(ctx context.Context, gvk schema.GroupVersionKind, namespace, name string) (metav1.Object, error)

// Managed returns the owner that the marks on obj name or, when it has none,
// those on the nearest marked object up its controller owner references: a Pod
// is judged by its Deployment. An owner that Get returns nil for, or that was
// replaced by another object of the same name, ends the walk: nothing above it
// is known, so obj counts as unmanaged.
func Managed(ctx context.Context, obj metav1.Object, gvk schema.GroupVersionKind, get Get) (Owner, bool, error) {
	for owners := 0; ; owners++ {
		if owner, ok := Of(obj, gvk); ok {
			return owner, true, nil
		}
		ref := metav1.GetControllerOfNoCopy(obj)
		if ref == nil || owners == maxOwners {
			return Owner{}, false, nil
		}
		gvk = schema.FromAPIVersionAndKind(ref.APIVersion, ref.Kind)
		next, err := get(ctx, gvk, obj.GetNamespace(), ref.Name)
		if err != nil || next == nil || next.GetUID() != ref.UID {
			return Owner{}, false, err
		}
		obj = next
	}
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
