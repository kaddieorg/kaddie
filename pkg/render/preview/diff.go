package preview

import (
	"bytes"
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/render"
)

// Limits are what status.render may hold (GitOps §5.1).
type Limits struct {
	Requests int
	// Bytes is for the whole block.
	Bytes int
}

// Limits of the CRD, beyond which the API server refuses the status.
const (
	maxBodyBytes       = 65536
	maxAPIVersionChars = 253
	maxNameChars       = 253
	maxNamespaceChars  = 63
	// MaxDeployPaths is how many deploy paths status.render lists.
	MaxDeployPaths = 50
)

// ErrTooLarge: the requests don't fit in status.render.
var ErrTooLarge = errors.New("the rendered requests are too large to record")

// identity is what makes two rendered objects the same one.
type identity struct {
	group, kind, namespace, name string
}

func (id identity) String() string {
	name := id.name
	if id.namespace != "" {
		name = id.namespace + "/" + name
	}
	return id.kind + " " + name
}

type object struct {
	rendered unstructured.Unstructured
	// placed is rendered with the namespace it goes to. json is its encoding.
	placed map[string]any
	json   string
}

// objects are the objects of one render, in its order.
type objects struct {
	order []identity
	// copies holds each different object that one identity has.
	copies map[identity][]object
}

// Diff returns the requests that lead from the objects before the edits to
// those after them: creates and patches in the order of after, then deletes in
// the order of before.
//
// The error is an *render.UnrenderableError when a change can't be shown as a
// request, or ErrTooLarge.
func Diff(d v1alpha1.DeployPath, before, after []unstructured.Unstructured, cluster Cluster, limits Limits) ([]v1alpha1.RenderedRequest, error) {
	was, err := cluster.index(before, d.Namespace)
	if err != nil {
		return nil, err
	}
	is, err := cluster.index(after, d.Namespace)
	if err != nil {
		return nil, err
	}
	b := builder{cluster: cluster, limits: limits}
	for _, id := range is.order {
		if err := b.change(id, was.copies[id], is.copies[id]); err != nil {
			return nil, err
		}
	}
	for _, id := range was.order {
		if len(is.copies[id]) == 0 {
			if err := b.change(id, was.copies[id], nil); err != nil {
				return nil, err
			}
		}
	}
	return b.requests, nil
}

func (c Cluster) index(rendered []unstructured.Unstructured, namespace string) (objects, error) {
	out := objects{copies: map[identity][]object{}}
	for _, o := range rendered {
		gvk := o.GroupVersionKind()
		id := identity{group: gvk.Group, kind: gvk.Kind, name: o.GetName()}
		// A kind the cluster doesn't serve most often is namespaced.
		if r, known := c.resources[gvk]; !known || r.Namespaced {
			id.namespace = cmp.Or(o.GetNamespace(), namespace, "default")
		}
		placed := place(o.Object, id.namespace)
		encoded, err := encode(placed)
		if err != nil {
			return objects{}, err
		}
		copies, seen := out.copies[id]
		if !seen {
			out.order = append(out.order, id)
		}
		if !slices.ContainsFunc(copies, func(c object) bool { return c.json == encoded }) {
			out.copies[id] = append(copies, object{o, placed, encoded})
		}
	}
	return out, nil
}

// place returns the object with metadata.namespace set, or without it when
// namespace is "".
func place(content map[string]any, namespace string) map[string]any {
	metadata, ok := content["metadata"].(map[string]any)
	if !ok {
		return content
	}
	metadata = maps.Clone(metadata)
	delete(metadata, "namespace")
	if namespace != "" {
		metadata["namespace"] = namespace
	}
	content = maps.Clone(content)
	content["metadata"] = metadata
	return content
}

type builder struct {
	cluster  Cluster
	limits   Limits
	requests []v1alpha1.RenderedRequest
	bytes    int
}

// change adds the requests for one identity.
func (b *builder) change(id identity, before, after []object) error {
	if slices.EqualFunc(before, after, func(x, y object) bool { return x.json == y.json }) {
		return nil
	}
	if id.name == "" {
		return b.unnamed(id, before, after)
	}
	if len(before) > 1 || len(after) > 1 {
		return unrenderable("%s is declared more than once, and not the same each time, so what is deployed can't be told", id)
	}
	switch {
	case len(before) == 0:
		body, err := encode(after[0].rendered.Object)
		if err != nil {
			return err
		}
		return b.add(id, after[0], v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbCreate, Body: body})
	case len(after) == 0:
		return b.add(id, before[0], v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbDelete})
	}
	body, err := encode(mergePatch(before[0].placed, after[0].placed))
	if err != nil {
		return err
	}
	return b.add(id, after[0], v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbPatch, PatchType: v1alpha1.PatchTypeMergePatch, Body: body})
}

// unnamed adds a create for each new object that the API server will name.
// There is no name to patch or delete an old one by.
func (b *builder) unnamed(id identity, before, after []object) error {
	for _, o := range after {
		if slices.ContainsFunc(before, func(old object) bool { return old.json == o.json }) {
			continue
		}
		if o.rendered.GetGenerateName() == "" {
			return unrenderable("a %s has no name", id.kind)
		}
		body, err := encode(o.rendered.Object)
		if err != nil {
			return err
		}
		if err := b.add(id, o, v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbCreate, Body: body}); err != nil {
			return err
		}
	}
	return nil
}

func (b *builder) add(id identity, o object, req v1alpha1.RequestFields) error {
	req.APIVersion, req.Namespace, req.Name = o.rendered.GetAPIVersion(), id.namespace, id.name
	resource, known := b.cluster.resources[o.rendered.GroupVersionKind()]
	if !known {
		return unrenderable("the cluster doesn't serve the kind of %s in %s", id, req.APIVersion)
	}
	req.Resource = resource.Name
	if utf8.RuneCountInString(req.APIVersion) > maxAPIVersionChars || utf8.RuneCountInString(req.Name) > maxNameChars ||
		utf8.RuneCountInString(req.Namespace) > maxNamespaceChars {
		return unrenderable("the name, namespace or apiVersion of %s is too long", id)
	}
	b.requests = append(b.requests, v1alpha1.RenderedRequest{RequestFields: req})
	b.bytes += len(req.Body)
	if len(req.Body) > maxBodyBytes || len(b.requests) > b.limits.Requests || b.bytes > b.limits.Bytes {
		return ErrTooLarge
	}
	return nil
}

func unrenderable(format string, args ...any) error {
	return render.Unrenderable(fmt.Errorf(format, args...))
}

// mergePatch returns the JSON merge patch from before to after, which replaces
// lists whole. The one in json-patch reads numbers as float64, and so misses a
// change of a large integer.
func mergePatch(before, after map[string]any) map[string]any {
	patch := map[string]any{}
	for key := range before {
		if _, kept := after[key]; !kept {
			patch[key] = nil
		}
	}
	for key, value := range after {
		old, existed := before[key]
		if existed && reflect.DeepEqual(old, value) {
			continue
		}
		oldMap, wasMap := old.(map[string]any)
		newMap, isMap := value.(map[string]any)
		if wasMap && isMap {
			patch[key] = mergePatch(oldMap, newMap)
		} else {
			patch[key] = value
		}
	}
	return patch
}

func encode(v any) (string, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return string(bytes.TrimSuffix(out.Bytes(), []byte("\n"))), nil
}
