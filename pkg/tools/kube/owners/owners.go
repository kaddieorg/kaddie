// Package owners finds the reconciler that deploys a live object from git
// (GitOps §7.4), reading as kaddie-tools does for the agent. An object or an
// owner that can't be read isn't checked, whatever the reason: it comes back
// with no owner.
package owners

import (
	"context"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/ownership"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/readable"
)

// Lookup serves one tool call. It reads each type and each object once,
// however many objects of a list share an owner, and must not outlive the
// call: what it holds goes stale.
type Lookup struct {
	dynamic dynamic.Interface
	types   readable.Types

	resolved map[schema.GroupKind]*discovery.Type
	objects  map[objectKey]*unstructured.Unstructured
}

type objectKey struct {
	resource        schema.GroupVersionResource
	namespace, name string
}

func New(d dynamic.Interface, types readable.Types) *Lookup {
	return &Lookup{dynamic: d, types: types,
		resolved: map[schema.GroupKind]*discovery.Type{}, objects: map[objectKey]*unstructured.Unstructured{}}
}

// Of returns who deploys obj, a live object of kind gvk.
func (l *Lookup) Of(ctx context.Context, obj metav1.Object, gvk schema.GroupVersionKind) (ownership.Owner, bool) {
	owner, ok, _ := ownership.Managed(ctx, obj, gvk, l.owner)
	return owner, ok
}

// OfTarget returns who deploys the live object that req patches or deletes.
// For a subresource that is the object it belongs to.
func (l *Lookup) OfTarget(ctx context.Context, req v1alpha1.RequestFields) (ownership.Owner, bool) {
	gv, err := schema.ParseGroupVersion(req.APIVersion)
	if err != nil {
		return ownership.Owner{}, false
	}
	if gv.Group == readRole.Group && req.Resource == readRole.Resource && req.Name == proposal.AgentReadRole {
		return l.OfReadRole(ctx)
	}
	t, err := l.types.ResolveReadable(ctx, req.Resource, &gv.Group)
	if err != nil {
		return ownership.Owner{}, false
	}
	obj := l.read(ctx, t, req.Namespace, req.Name)
	if obj == nil {
		return ownership.Owner{}, false
	}
	return l.Of(ctx, obj, t.GVK())
}

// readRole is not a type the agent can read, so discovery never calls it
// readable.
var readRole = discovery.Type{Group: "rbac.authorization.k8s.io", Version: "v1", Resource: "clusterroles", Kind: "ClusterRole"}

// OfReadRole returns who deploys the ClusterRole kaddie-agent-read.
func (l *Lookup) OfReadRole(ctx context.Context) (ownership.Owner, bool) {
	role, err := l.dynamic.Resource(readRole.GVR()).Get(ctx, proposal.AgentReadRole, metav1.GetOptions{})
	if err != nil {
		return ownership.Owner{}, false
	}
	return l.Of(ctx, role, readRole.GVK())
}

func (l *Lookup) owner(ctx context.Context, gvk schema.GroupVersionKind, namespace, name string) (metav1.Object, error) {
	t, seen := l.resolved[gvk.GroupKind()]
	if !seen {
		if found, err := l.types.ResolveReadable(ctx, gvk.Kind, &gvk.Group); err == nil {
			t = &found
		}
		l.resolved[gvk.GroupKind()] = t
	}
	if t == nil {
		return nil, nil
	}
	if obj := l.read(ctx, *t, namespace, name); obj != nil {
		return obj, nil
	}
	return nil, nil
}

// read returns nil for an object that can't be read.
func (l *Lookup) read(ctx context.Context, t discovery.Type, namespace, name string) *unstructured.Unstructured {
	if !t.Namespaced {
		namespace = ""
	} else if namespace == "" {
		return nil
	}
	key := objectKey{t.GVR(), namespace, name}
	obj, seen := l.objects[key]
	if !seen {
		var err error
		if obj, err = l.dynamic.Resource(t.GVR()).Namespace(namespace).Get(ctx, name, metav1.GetOptions{}); err != nil {
			obj = nil
			if apierrors.IsForbidden(err) {
				l.types.Denied(t)
			}
		}
		l.objects[key] = obj
	}
	return obj
}
