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
	"k8s.io/apimachinery/pkg/runtime"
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
	StateNoAccess State = "no-access"
	StateNotFound State = "not-found"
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
	rsKind  = kindInfo{"apps", "v1", "replicasets", "ReplicaSet"}
	podKind = kindInfo{"", "v1", "pods", "Pod"}
	jobKind = kindInfo{"batch", "v1", "jobs", "Job"}
	svcKind = kindInfo{"", "v1", "services", "Service"}
	pdbKind = kindInfo{"policy", "v1", "poddisruptionbudgets", "PodDisruptionBudget"}
	hpaKind = kindInfo{"autoscaling", "v2", "horizontalpodautoscalers", "HorizontalPodAutoscaler"}
)

func (k kindInfo) node(namespace, name string) Node {
	return Node{Ref: Ref{Group: k.group, Version: k.version, Resource: k.resource, Kind: k.kind, Namespace: namespace, Name: name}, State: StateOK}
}

// shape says what a root kind owns: the kind of its children, listed beneath
// it, and where the labels of its pods are.
type shape struct {
	group string
	// child is the kind listed beneath it; nil for a kind with no children.
	child *kindInfo
	// podLabels is the path of the labels its pods carry.
	podLabels []string
}

var (
	templateLabels = []string{"spec", "template", "metadata", "labels"}
	shapes         = map[string]shape{
		"Deployment":  {"apps", &rsKind, templateLabels},
		"ReplicaSet":  {"apps", &podKind, templateLabels},
		"StatefulSet": {"apps", &podKind, templateLabels},
		"DaemonSet":   {"apps", &podKind, templateLabels},
		"Job":         {"batch", &podKind, templateLabels},
		"CronJob":     {"batch", &jobKind, []string{"spec", "jobTemplate", "spec", "template", "metadata", "labels"}},
		"Pod":         {"", nil, []string{"metadata", "labels"}},
	}
)

// stateOf maps a read error to a node state. ok is false for any other
// error, which fails the build.
func stateOf(err error) (state State, ok bool) {
	switch {
	case err == nil:
		return StateOK, true
	case errors.Is(err, ErrForbidden):
		return StateNoAccess, true
	case errors.Is(err, ErrNotFound):
		return StateNotFound, true
	}
	return "", false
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
	state, ok := stateOf(err)
	if !ok {
		return g, err
	}
	g.Root = Node{Ref: root, State: state}
	if state != StateOK {
		return g, nil
	}

	if err := g.owners(ctx, r, obj); err != nil {
		return g, err
	}
	sh, known := shapes[root.Kind]
	known = known && sh.group == root.Group
	if known && root.Namespace != "" {
		if err := g.controlled(ctx, r, root, sh, obj); err != nil {
			return g, err
		}
	}
	if root.Namespace == "" {
		return g, nil
	}
	var podLabels map[string]string
	if known {
		podLabels, _, _ = unstructured.NestedStringMap(obj.Object, sh.podLabels...)
	}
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
		if errors.Is(err, ErrNotFound) {
			g.Gaps = append(g.Gaps, Gap{What: o.Kind + " " + o.Name, Reason: "the cluster does not serve this kind"})
			return nil
		}
		ref := Ref{Group: gv.Group, Version: gv.Version, Resource: resource, Kind: o.Kind, Name: o.Name}
		if namespaced {
			ref.Namespace = cur.GetNamespace()
		}
		state, ok := stateOf(err)
		var next *unstructured.Unstructured
		if ok && state == StateOK {
			next, err = r.Get(ctx, ref)
			state, ok = stateOf(err)
		}
		if !ok {
			return err
		}
		g.Owners = append(g.Owners, Node{Ref: ref, State: state})
		if state != StateOK {
			return nil
		}
		cur = next
	}
	return nil
}

// list reads one kind in one namespace. ok is false when the viewer could not
// read it, which is recorded as a gap; a partial read is a gap too.
func (g *Graph) list(ctx context.Context, r Reader, k kindInfo, namespace, selector string) (items []unstructured.Unstructured, ok bool, err error) {
	items, more, err := r.List(ctx, ListRequest{Group: k.group, Version: k.version, Resource: k.resource, Namespace: namespace, Selector: selector})
	switch {
	case errors.Is(err, ErrForbidden):
		g.Gaps = append(g.Gaps, Gap{What: k.resource, Reason: "no access"})
		return nil, false, nil
	case errors.Is(err, ErrNotFound):
		g.Gaps = append(g.Gaps, Gap{What: k.resource, Reason: "the cluster does not serve this kind"})
		return nil, false, nil
	case err != nil:
		return nil, false, err
	}
	if more {
		g.Gaps = append(g.Gaps, Gap{What: k.resource, Reason: "more objects than were read; the list is partial"})
	}
	return items, true, nil
}

func (g *Graph) controlled(ctx context.Context, r Reader, root Ref, sh shape, obj *unstructured.Unstructured) error {
	if sh.child == nil {
		return nil
	}
	selector := ""
	if sel, found, _ := unstructured.NestedMap(obj.Object, "spec", "selector"); found {
		if s, err := selectorOf(sel); err == nil && !s.Empty() {
			selector = s.String()
		}
	}
	items, ok, err := g.list(ctx, r, *sh.child, root.Namespace, selector)
	if !ok {
		return err
	}
	for i := range items {
		if c := controllerRef(&items[i]); c != nil && c.UID == obj.GetUID() {
			g.Controlled = append(g.Controlled, sh.child.node(root.Namespace, items[i].GetName()))
		}
	}
	return nil
}

func selectorOf(m map[string]any) (labels.Selector, error) {
	var ls metav1.LabelSelector
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(m, &ls); err != nil {
		return nil, err
	}
	return metav1.LabelSelectorAsSelector(&ls)
}

func (g *Graph) matching(ctx context.Context, r Reader, ns string, podLabels map[string]string) error {
	if len(podLabels) == 0 {
		return nil
	}
	set := labels.Set(podLabels)
	items, ok, err := g.list(ctx, r, svcKind, ns, "")
	if err != nil {
		return err
	}
	if ok {
		for i := range items {
			sel, _, _ := unstructured.NestedStringMap(items[i].Object, "spec", "selector")
			if len(sel) > 0 && labels.SelectorFromSet(sel).Matches(set) {
				g.Services = append(g.Services, svcKind.node(ns, items[i].GetName()))
			}
		}
	}

	items, ok, err = g.list(ctx, r, pdbKind, ns, "")
	if err != nil {
		return err
	}
	if ok {
		for i := range items {
			m, found, _ := unstructured.NestedMap(items[i].Object, "spec", "selector")
			if !found {
				continue
			}
			if sel, err := selectorOf(m); err == nil && sel.Matches(set) {
				g.PodDisruptionBudgets = append(g.PodDisruptionBudgets, pdbKind.node(ns, items[i].GetName()))
			}
		}
	}
	return nil
}

func (g *Graph) autoscalers(ctx context.Context, r Reader, root Ref) error {
	items, ok, err := g.list(ctx, r, hpaKind, root.Namespace, "")
	if !ok {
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
				g.HorizontalPodAutoscalers = append(g.HorizontalPodAutoscalers, hpaKind.node(root.Namespace, items[i].GetName()))
				break
			}
		}
	}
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
