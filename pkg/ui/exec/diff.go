package exec

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strconv"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal/changes"
	"github.com/kaddieorg/kaddie/pkg/proposal/fieldpath"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

// serverManaged are the metadata fields the server sets on every write.
// They never show in a diff, so the preview hash stays stable between
// preview and execute (design "Choices made").
var serverManaged = []string{"managedFields", "resourceVersion", "uid", "generation", "creationTimestamp", "selfLink"}

func hiddenFromDiff(path []fieldpath.Segment, subresource string) bool {
	if len(path) == 0 {
		return false
	}
	if path[0].Key == "status" && subresource != "status" {
		return true
	}
	return len(path) >= 2 && path[0].Key == "metadata" && slices.Contains(serverManaged, path[1].Key)
}

func requestDiff(req v1alpha1.RequestFields, root schema.Node, live, dryRun []byte) ([]FieldChange, error) {
	switch req.Verb {
	case v1alpha1.RequestVerbCreate:
		return createDiff(req, root, dryRun)
	case v1alpha1.RequestVerbPatch:
		return patchDiff(req, root, live, dryRun)
	case v1alpha1.RequestVerbDelete:
		if len(live) == 0 {
			return nil, nil
		}
		return diffBetween(live, []byte("{}"), nil, req.Subresource)
	}
	return nil, fmt.Errorf("verb %q has no diff", req.Verb)
}

func createDiff(req v1alpha1.RequestFields, root schema.Node, dryRun []byte) ([]FieldChange, error) {
	body := []byte(req.Body)
	own := changes.Static(req.Verb, req.PatchType, body, root)
	if hasSubtree(own) {
		return diffBetween([]byte("{}"), dryRun, nil, req.Subresource)
	}
	admission, err := admissionPaths(body, dryRun)
	if err != nil {
		return nil, err
	}
	bodyDoc, dryDoc, err := decodePair(body, dryRun)
	if err != nil {
		return nil, err
	}
	var out []FieldChange
	for _, c := range own {
		if hiddenFromDiff(c.Path, req.Subresource) {
			continue
		}
		out = append(out, createChange(c.Path, admission[pathKey(c.Path)], bodyDoc, dryDoc))
	}
	return out, nil
}

// staticDiff is the fields the request itself sets, from its body alone,
// with no values.
func staticDiff(req v1alpha1.RequestFields, root schema.Node) []FieldChange {
	var out []FieldChange
	for _, c := range changes.Static(req.Verb, req.PatchType, []byte(req.Body), root) {
		if !hiddenFromDiff(c.Path, req.Subresource) {
			out = append(out, FieldChange{Path: fieldpath.Format(c.Path)})
		}
	}
	return out
}

func hasSubtree(own []fieldpath.Change) bool {
	return slices.ContainsFunc(own, func(c fieldpath.Change) bool { return c.Subtree })
}

func admissionPaths(body, dryRun []byte) (map[string]bool, error) {
	diff, err := changes.Diff(body, dryRun)
	if err != nil {
		return nil, err
	}
	return pathSet(diff), nil
}

func createChange(path []fieldpath.Segment, admitted bool, bodyDoc, dryDoc any) FieldChange {
	fc := FieldChange{Path: fieldpath.Format(path), Admission: admitted, place: placeOf(path, dryDoc, bodyDoc)}
	if after, ok := valueAt(dryDoc, path); ok {
		fc.After = encodeValue(after)
	}
	if admitted {
		if before, ok := valueAt(bodyDoc, path); ok {
			fc.Before = encodeValue(before)
		}
	}
	return fc
}

func patchDiff(req v1alpha1.RequestFields, root schema.Node, live, dryRun []byte) ([]FieldChange, error) {
	var admission map[string]bool
	if applied, err := changes.Apply(req.PatchType, live, []byte(req.Body), root); err == nil {
		if adm, err := changes.Diff(applied, dryRun); err == nil {
			admission = pathSet(adm)
		}
	}
	return diffBetween(live, dryRun, admission, req.Subresource)
}

func diffBetween(before, after []byte, admission map[string]bool, subresource string) ([]FieldChange, error) {
	diff, err := changes.Diff(before, after)
	if err != nil {
		return nil, err
	}
	beforeDoc, afterDoc, err := decodePair(before, after)
	if err != nil {
		return nil, err
	}
	var out []FieldChange
	for _, c := range diff {
		if hiddenFromDiff(c.Path, subresource) {
			continue
		}
		fc := FieldChange{Path: fieldpath.Format(c.Path), Admission: admission[pathKey(c.Path)], place: placeOf(c.Path, afterDoc, beforeDoc)}
		if v, ok := valueAt(beforeDoc, c.Path); ok {
			fc.Before = encodeValue(v)
		}
		if v, ok := valueAt(afterDoc, c.Path); ok {
			fc.After = encodeValue(v)
		}
		out = append(out, fc)
	}
	return out, nil
}

// placeOf formats path with the name of each list element, read from the
// first of docs that holds it, in place of its position. An element without
// a name is [*].
func placeOf(path []fieldpath.Segment, docs ...any) string {
	named := slices.Clone(path)
	for i, seg := range path {
		if !seg.Elem {
			continue
		}
		named[i].Key = ""
		for _, doc := range docs {
			elem, ok := valueAt(doc, path[:i+1])
			if !ok {
				continue
			}
			if obj, ok := elem.(map[string]any); ok {
				if name, ok := obj["name"].(string); ok {
					named[i].Key = strconv.Quote(name)
				}
			}
			break
		}
	}
	return fieldpath.Format(named)
}

func pathSet(chs []fieldpath.Change) map[string]bool {
	out := make(map[string]bool, len(chs))
	for _, c := range chs {
		out[pathKey(c.Path)] = true
	}
	return out
}

func pathKey(path []fieldpath.Segment) string {
	var b bytes.Buffer
	for _, seg := range path {
		b.WriteString(strconv.Quote(seg.Key))
		if seg.Elem {
			b.WriteByte('#')
		}
		b.WriteByte('/')
	}
	return b.String()
}

func decodePair(a, b []byte) (any, any, error) {
	da, err := decodeDoc(a)
	if err != nil {
		return nil, nil, err
	}
	db, err := decodeDoc(b)
	if err != nil {
		return nil, nil, err
	}
	return da, db, nil
}

func decodeDoc(b []byte) (any, error) {
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var v any
	if err := dec.Decode(&v); err != nil {
		return nil, err
	}
	return v, nil
}

func valueAt(doc any, path []fieldpath.Segment) (any, bool) {
	cur := doc
	for _, seg := range path {
		switch v := cur.(type) {
		case map[string]any:
			next, ok := v[seg.Key]
			if !ok {
				return nil, false
			}
			cur = next
		case []any:
			i, err := strconv.Atoi(seg.Key)
			if err != nil || i < 0 || i >= len(v) {
				return nil, false
			}
			cur = v[i]
		default:
			return nil, false
		}
	}
	return cur, true
}

// encodeValue is the deterministic JSON of a decoded value: map keys sorted
// by encoding/json, numbers as they were written.
func encodeValue(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		return nil
	}
	return b
}
