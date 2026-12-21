// Package graph derives the dependents graph of one object (ui §6.3, §6.5):
// its owner chain upward, the objects it controls downward, and the Services,
// PodDisruptionBudgets and HorizontalPodAutoscalers that point at it. It is
// pure: every read goes through a Reader the caller builds from the viewer's
// own token, so the graph shows only what the viewer may read.
package graph

import (
	"context"
	"errors"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
)

// Ref names one object. Resource is the plural the URL uses; Kind is the
// kind. Namespace is empty for a cluster-scoped object.
type Ref struct {
	Group     string `json:"group"`
	Version   string `json:"version"`
	Resource  string `json:"resource"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

// State says whether the viewer could read a node.
type State string

const (
	StateOK       State = "ok"
	StateNoAccess State = "noAccess"
	StateNotFound State = "notFound"
)

type Node struct {
	Ref
	State State `json:"state"`
}

// Gap is a part of the graph the viewer could not read.
type Gap struct {
	What   string `json:"what"`
	Reason string `json:"reason"`
}

type Graph struct {
	Root Node `json:"root"`
	// Owners is the controller chain upward, nearest first.
	Owners                   []Node `json:"owners"`
	Controlled               []Node `json:"controlled"`
	Services                 []Node `json:"services"`
	PodDisruptionBudgets     []Node `json:"podDisruptionBudgets"`
	HorizontalPodAutoscalers []Node `json:"horizontalPodAutoscalers"`
	Gaps                     []Gap  `json:"gaps"`
}

var (
	// ErrForbidden and ErrNotFound are what a Reader returns for a 403 and a
	// 404. Any other error fails the whole build.
	ErrForbidden = errors.New("forbidden")
	ErrNotFound  = errors.New("not found")
)

// ListRequest lists one kind in one namespace.
type ListRequest struct {
	Group, Version, Resource string
	Namespace                string
	// Selector is a label selector string; empty lists everything.
	Selector string
}

// Reader reads as the viewer. List pages internally and reports whether it
// stopped before the end. It never lists a namespaced kind across namespaces.
type Reader interface {
	Get(ctx context.Context, ref Ref) (*unstructured.Unstructured, error)
	List(ctx context.Context, req ListRequest) (items []unstructured.Unstructured, more bool, err error)
	// Resolve finds the plural resource and scope of a kind named by an
	// owner or scale target reference.
	Resolve(ctx context.Context, apiVersion, kind string) (resource string, namespaced bool, err error)
}

const maxOwners = 8

type kindInfo struct {
	group, version, resource, kind string
}

var (
	rsKind   = kindInfo{"apps", "v1", "replicasets", "ReplicaSet"}
	podKind  = kindInfo{"", "v1", "pods", "Pod"}
	jobKind  = kindInfo{"batch", "v1", "jobs", "Job"}
	svcKind  = kindInfo{"", "v1", "services", "Service"}
	pdbKind  = kindInfo{"policy", "v1", "poddisruptionbudgets", "PodDisruptionBudget"}
	hpaKind  = kindInfo{"autoscaling", "v2", "horizontalpodautoscalers", "HorizontalPodAutoscaler"}
	rootKind = map[string]kindInfo{ // kinds whose children are listed
		"Deployment":  rsKind,
		"ReplicaSet":  podKind,
		"StatefulSet": podKind,
		"DaemonSet":   podKind,
		"Job":         podKind,
		"CronJob":     jobKind,
	}
)

func (k kindInfo) node(namespace, name string, s State) Node {
	return Node{Ref: Ref{Group: k.group, Version: k.version, Resource: k.resource, Kind: k.kind, Namespace: namespace, Name: name}, State: s}
}

// Build derives the graph of root. root needs Group, Version, Resource, Kind
// and Name; Namespace is empty for a cluster-scoped object. A 403 or 404 on
// any part becomes a node state or a gap.
func Build(ctx context.Context, r Reader, root Ref) (Graph, error) {
	g := Graph{
		Owners: []Node{}, Controlled: []Node{}, Services: []Node{},
		PodDisruptionBudgets: []Node{}, HorizontalPodAutoscalers: []Node{}, Gaps: []Gap{},
	}
	obj, err := r.Get(ctx, root)
	switch {
	case errors.Is(err, ErrForbidden):
		g.Root = Node{Ref: root, State: StateNoAccess}
		return g, nil
	case errors.Is(err, ErrNotFound):
		g.Root = Node{Ref: root, State: StateNotFound}
		return g, nil
	case err != nil:
		return g, err
	}
	g.Root = Node{Ref: root, State: StateOK}

	if err := g.owners(ctx, r, obj); err != nil {
		return g, err
	}
	if err := g.controlled(ctx, r, root, obj); err != nil {
		return g, err
	}
	if root.Namespace == "" {
		return g, nil
	}
	podLabels := podLabelsOf(root.Kind, obj)
	if err := g.matching(ctx, r, root.Namespace, podLabels); err != nil {
		return g, err
	}
	return g, g.autoscalers(ctx, r, root)
}

func controllerRef(obj *unstructured.Unstructured) *metav1.OwnerReference {
	refs := obj.GetOwnerReferences()
	for i := range refs {
		if refs[i].Controller != nil && *refs[i].Controller {
			return &refs[i]
		}
	}
	return nil
}

func (g *Graph) owners(ctx context.Context, r Reader, obj *unstructured.Unstructured) error {
	seen := map[types.UID]bool{obj.GetUID(): true}
	cur := obj
	for len(g.Owners) < maxOwners {
		o := controllerRef(cur)
		if o == nil || seen[o.UID] {
			return nil
		}
		seen[o.UID] = true
		gv, err := schema.ParseGroupVersion(o.APIVersion)
		if err != nil {
			return nil
		}
		resource, namespaced, err := r.Resolve(ctx, o.APIVersion, o.Kind)
		ref := Ref{Group: gv.Group, Version: gv.Version, Resource: resource, Kind: o.Kind, Name: o.Name}
		if namespaced {
			ref.Namespace = cur.GetNamespace()
		}
		switch {
		case errors.Is(err, ErrForbidden):
			g.Owners = append(g.Owners, Node{Ref: ref, State: StateNoAccess})
			return nil
		case errors.Is(err, ErrNotFound):
			g.Gaps = append(g.Gaps, Gap{What: o.Kind + " " + o.Name, Reason: "the cluster does not serve this kind"})
			return nil
		case err != nil:
			return err
		}
		next, err := r.Get(ctx, ref)
		switch {
		case errors.Is(err, ErrForbidden):
			g.Owners = append(g.Owners, Node{Ref: ref, State: StateNoAccess})
			return nil
		case errors.Is(err, ErrNotFound):
			g.Owners = append(g.Owners, Node{Ref: ref, State: StateNotFound})
			return nil
		case err != nil:
			return err
		}
		g.Owners = append(g.Owners, Node{Ref: ref, State: StateOK})
		cur = next
	}
	return nil
}

func (g *Graph) controlled(ctx context.Context, r Reader, root Ref, obj *unstructured.Unstructured) error {
	k, ok := rootKind[root.Kind]
	if !ok || root.Group != groupOfRoot(root.Kind) || root.Namespace == "" {
		return nil
	}
	req := ListRequest{Group: k.group, Version: k.version, Resource: k.resource, Namespace: root.Namespace}
	if sel, found, _ := unstructured.NestedMap(obj.Object, "spec", "selector"); found {
		if s, err := selectorOf(sel); err == nil && !s.Empty() {
			req.Selector = s.String()
		}
	}
	items, more, err := r.List(ctx, req)
	if gap, handled := listGap(k.resource, err); handled {
		if gap != nil {
			g.Gaps = append(g.Gaps, *gap)
		}
		return nil
	} else if err != nil {
		return err
	}
	for i := range items {
		if c := controllerRef(&items[i]); c != nil && c.UID == obj.GetUID() {
			g.Controlled = append(g.Controlled, k.node(root.Namespace, items[i].GetName(), StateOK))
		}
	}
	if more {
		g.Gaps = append(g.Gaps, Gap{What: k.resource, Reason: "more objects than were read; the list is partial"})
	}
	return nil
}

func groupOfRoot(kind string) string {
	switch kind {
	case "Job", "CronJob":
		return "batch"
	}
	return "apps"
}

// listGap turns a 403 or 404 on a list into a gap. handled is false for any
// other outcome, including success.
func listGap(what string, err error) (gap *Gap, handled bool) {
	switch {
	case errors.Is(err, ErrForbidden):
		return &Gap{What: what, Reason: "no access"}, true
	case errors.Is(err, ErrNotFound):
		return &Gap{What: what, Reason: "the cluster does not serve this kind"}, true
	}
	return nil, false
}

func selectorOf(m map[string]any) (labels.Selector, error) {
	var ls metav1.LabelSelector
	if err := runtimeFromMap(m, &ls); err != nil {
		return nil, err
	}
	return metav1.LabelSelectorAsSelector(&ls)
}

func podLabelsOf(kind string, obj *unstructured.Unstructured) map[string]string {
	switch kind {
	case "Pod":
		return obj.GetLabels()
	case "Deployment", "ReplicaSet", "StatefulSet", "DaemonSet", "Job":
		l, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "template", "metadata", "labels")
		return l
	case "CronJob":
		l, _, _ := unstructured.NestedStringMap(obj.Object, "spec", "jobTemplate", "spec", "template", "metadata", "labels")
		return l
	}
	return nil
}

func (g *Graph) matching(ctx context.Context, r Reader, ns string, podLabels map[string]string) error {
	if len(podLabels) == 0 {
		return nil
	}
	set := labels.Set(podLabels)
	items, more, err := r.List(ctx, ListRequest{Group: svcKind.group, Version: svcKind.version, Resource: svcKind.resource, Namespace: ns})
	if gap, handled := listGap(svcKind.resource, err); handled {
		g.addGap(gap)
	} else if err != nil {
		return err
	} else {
		for i := range items {
			sel, _, _ := unstructured.NestedStringMap(items[i].Object, "spec", "selector")
			if len(sel) > 0 && labels.SelectorFromSet(sel).Matches(set) {
				g.Services = append(g.Services, svcKind.node(ns, items[i].GetName(), StateOK))
			}
		}
		g.partial(svcKind.resource, more)
	}

	items, more, err = r.List(ctx, ListRequest{Group: pdbKind.group, Version: pdbKind.version, Resource: pdbKind.resource, Namespace: ns})
	if gap, handled := listGap(pdbKind.resource, err); handled {
		g.addGap(gap)
	} else if err != nil {
		return err
	} else {
		for i := range items {
			m, found, _ := unstructured.NestedMap(items[i].Object, "spec", "selector")
			if !found {
				continue
			}
			if sel, err := selectorOf(m); err == nil && sel.Matches(set) {
				g.PodDisruptionBudgets = append(g.PodDisruptionBudgets, pdbKind.node(ns, items[i].GetName(), StateOK))
			}
		}
		g.partial(pdbKind.resource, more)
	}
	return nil
}

func (g *Graph) addGap(gap *Gap) {
	if gap != nil {
		g.Gaps = append(g.Gaps, *gap)
	}
}

func (g *Graph) partial(what string, more bool) {
	if more {
		g.Gaps = append(g.Gaps, Gap{What: what, Reason: "more objects than were read; the list is partial"})
	}
}

func (g *Graph) autoscalers(ctx context.Context, r Reader, root Ref) error {
	items, more, err := r.List(ctx, ListRequest{Group: hpaKind.group, Version: hpaKind.version, Resource: hpaKind.resource, Namespace: root.Namespace})
	if gap, handled := listGap(hpaKind.resource, err); handled {
		g.addGap(gap)
		return nil
	} else if err != nil {
		return err
	}
	targets := append([]Ref{root}, nodeRefs(g.Owners)...)
	for i := range items {
		apiVersion, _, _ := unstructured.NestedString(items[i].Object, "spec", "scaleTargetRef", "apiVersion")
		kind, _, _ := unstructured.NestedString(items[i].Object, "spec", "scaleTargetRef", "kind")
		name, _, _ := unstructured.NestedString(items[i].Object, "spec", "scaleTargetRef", "name")
		gv, err := schema.ParseGroupVersion(apiVersion)
		if err != nil {
			continue
		}
		for _, t := range targets {
			if t.Kind == kind && t.Name == name && t.Group == gv.Group {
				g.HorizontalPodAutoscalers = append(g.HorizontalPodAutoscalers, hpaKind.node(root.Namespace, items[i].GetName(), StateOK))
				break
			}
		}
	}
	g.partial(hpaKind.resource, more)
	return nil
}

func nodeRefs(ns []Node) []Ref {
	out := make([]Ref, 0, len(ns))
	for _, n := range ns {
		if n.State == StateOK {
			out = append(out, n.Ref)
		}
	}
	return out
}
