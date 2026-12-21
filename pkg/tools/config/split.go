package config

import (
	"errors"

	yaml3 "go.yaml.in/yaml/v3"
)

// splitSources takes the entries of a top-level sources list out of the
// document at the YAML level, so that each converts to JSON on its own: a
// conversion error in one entry (an infinite number, a key that isn't a
// scalar, a merge key whose value isn't a mapping) then fails only that
// entry. rest is the document with sources: [] and its aliases replaced by
// what they name. ok is false, and rest is data, when there is no single
// top-level sources list to take out.
func splitSources(data []byte) (rest []byte, entries []*yaml3.Node, ok bool) {
	var doc yaml3.Node
	if yaml3.Unmarshal(data, &doc) != nil || doc.Kind != yaml3.DocumentNode || len(doc.Content) != 1 {
		return data, nil, false
	}
	top := doc.Content[0]
	if top.Kind != yaml3.MappingNode {
		return data, nil, false
	}
	var list *yaml3.Node
	for i := 0; i+1 < len(top.Content); i += 2 {
		k := top.Content[i]
		if k.Kind != yaml3.ScalarNode || k.Tag != "!!str" || k.Value != "sources" {
			continue
		}
		if list != nil {
			return data, nil, false
		}
		list = top.Content[i+1]
		if list.Kind != yaml3.SequenceNode {
			return data, nil, false
		}
		top.Content[i+1] = &yaml3.Node{Kind: yaml3.SequenceNode, Tag: "!!seq", Style: yaml3.FlowStyle}
	}
	if list == nil {
		return data, nil, false
	}
	budget := maxEntryNodes
	resolved, err := resolveAliases(&doc, &budget)
	if err != nil {
		return data, nil, false
	}
	out, err := yaml3.Marshal(resolved)
	if err != nil {
		return data, nil, false
	}
	return out, list.Content, true
}

// entryYAML is one entry of sources as a document of its own. An alias in it
// is replaced by what it names, since the anchor may sit outside the entry.
func entryYAML(n *yaml3.Node) ([]byte, error) {
	budget := maxEntryNodes
	c, err := resolveAliases(n, &budget)
	if err != nil {
		return nil, err
	}
	return yaml3.Marshal(c)
}

// maxEntryNodes bounds an entry with its aliases expanded, so an alias that
// names a node it sits in, or aliases of aliases, can't grow without end.
const maxEntryNodes = 1 << 16

func resolveAliases(n *yaml3.Node, budget *int) (*yaml3.Node, error) {
	if *budget--; *budget < 0 {
		return nil, errors.New("its aliases expand past 65536 nodes")
	}
	if n.Kind == yaml3.AliasNode && n.Alias != nil {
		return resolveAliases(n.Alias, budget)
	}
	c := *n
	c.Anchor = ""
	c.Content = make([]*yaml3.Node, len(n.Content))
	for i, child := range n.Content {
		var err error
		if c.Content[i], err = resolveAliases(child, budget); err != nil {
			return nil, err
		}
	}
	return &c, nil
}

// nodeName is an entry's name as the YAML says it, for an entry that doesn't
// convert: its name scalar, or "" when it has none.
func nodeName(n *yaml3.Node) string {
	if n.Kind != yaml3.MappingNode {
		return ""
	}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k, v := n.Content[i], n.Content[i+1]
		if k.Kind == yaml3.ScalarNode && k.Value == "name" && v.Kind == yaml3.ScalarNode && v.Tag == "!!str" {
			return v.Value
		}
	}
	return ""
}
