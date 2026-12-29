package gitproposal

import (
	"bytes"
	"encoding/json"
	"maps"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// ManifestChange is a Kubernetes object that a file declares and that an edit
// creates or changes (item 8).
type ManifestChange struct {
	// Edit is the index in spec.git.edits.
	Edit int
	// Document is the position of the object's document in the file after the
	// edit.
	Document int
	// Namespaces are where the object may land when it declares no namespace.
	Namespaces []string
	// Before is nil for an object the file didn't declare at the base.
	Before, After json.RawMessage
}

// Manifests returns the objects that c creates or changes. An object is a
// document, or an item of a list, with an apiVersion, a kind and a name.
// namespaces are those of the deploy paths that consume the file.
//
// kaddie-ui, which has no base commit, passes a Change with the content of a
// Create. A file that doesn't parse declares nothing here: Evaluate and
// EvaluateChanges report the ones that should, and rendered requests cover the
// templates.
func Manifests(c Change, namespaces []string) []ManifestChange {
	if c.Operation == v1alpha1.EditOperationDelete {
		return nil
	}
	before := map[identity][]json.RawMessage{}
	if c.Operation == v1alpha1.EditOperationEdit {
		for _, o := range declared(c.Before) {
			before[o.identity] = append(before[o.identity], o.json)
		}
	}
	var out []ManifestChange
	for _, o := range declared(c.After) {
		m := ManifestChange{Edit: c.Edit, Document: o.document, Namespaces: namespaces, After: o.json}
		// An object declared several times is matched in order.
		if same := before[o.identity]; len(same) > 0 {
			m.Before, before[o.identity] = same[0], same[1:]
			if bytes.Equal(m.Before, m.After) {
				continue
			}
		}
		out = append(out, m)
	}
	return out
}

// identity is what makes two manifests the same object (GitOps §8.2).
type identity struct{ group, kind, namespace, name, generateName string }

type object struct {
	identity
	document int
	json     json.RawMessage
}

func declared(content string) []object {
	docs, err := parse(content)
	if err != nil {
		return nil
	}
	var out []object
	for i, doc := range docs {
		out = appendObjects(out, i, doc)
	}
	return out
}

func appendObjects(out []object, document int, doc any) []object {
	m, _ := doc.(map[string]any)
	apiVersion, _ := m["apiVersion"].(string)
	kind, _ := m["kind"].(string)
	itemKind, isList := strings.CutSuffix(kind, "List")
	items, _ := m["items"].([]any)
	for _, item := range items {
		// The items of a typed list, such as a SecretList, may leave out what
		// the list says.
		if obj, ok := item.(map[string]any); ok && obj["kind"] == nil && isList && itemKind != "" {
			typed := maps.Clone(obj)
			typed["kind"], typed["apiVersion"] = itemKind, apiVersion
			item = typed
		}
		out = appendObjects(out, document, item)
	}
	metadata, _ := m["metadata"].(map[string]any)
	name, _ := metadata["name"].(string)
	generateName, _ := metadata["generateName"].(string)
	if apiVersion == "" || kind == "" || name == "" && generateName == "" || isList && items != nil {
		return out
	}
	group, _, ok := strings.Cut(apiVersion, "/")
	if !ok {
		group = ""
	}
	namespace, _ := metadata["namespace"].(string)
	b, err := json.Marshal(m)
	if err != nil {
		return out
	}
	return append(out, object{identity{group, kind, namespace, name, generateName}, document, b})
}
