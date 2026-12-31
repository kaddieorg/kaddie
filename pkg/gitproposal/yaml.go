package gitproposal

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"math"
	"path"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"

	"github.com/kaddieorg/kaddie/pkg/internal/jsondoc"
)

const (
	// maxDepth is how deeply maps and lists may nest, aliases expanded.
	maxDepth = 200
	// maxExpandedBytes caps a file with its aliases expanded, counting
	// nodeBytes and the text of every node.
	maxExpandedBytes = 4 << 20
	nodeBytes        = 16
)

var (
	errSyntax = errors.New("not valid YAML or JSON")
	errLimit  = errors.New("nested too deeply, or its aliases expand too far")
)

// parse reads the documents of a YAML or JSON file as map[string]any, []any
// and scalars. It fails with errSyntax, also for a repeated key, or with
// errLimit.
func parse(content string) (docs []any, err error) {
	// Content is untrusted: a fault in the parser must not stop the process.
	defer func() {
		if recover() != nil {
			docs, err = nil, errSyntax
		}
	}()
	if json.Valid([]byte(content)) {
		doc, err := jsondoc.Decode([]byte(content))
		if err != nil {
			return nil, errSyntax
		}
		if !shallow(doc, 0) {
			return nil, errLimit
		}
		return []any{doc}, nil
	}
	docs = []any{}
	budget := maxExpandedBytes
	for dec := yaml.NewDecoder(strings.NewReader(content)); ; {
		var n yaml.Node
		err := dec.Decode(&n)
		if errors.Is(err, io.EOF) {
			return docs, nil
		}
		if err != nil {
			return nil, yamlError(err)
		}
		if !withinLimits(&n, 0, &budget) {
			return nil, errLimit
		}
		var doc any
		if err := n.Decode(&doc); err != nil {
			return nil, yamlError(err)
		}
		if doc, err = jsonValue(doc); err != nil {
			return nil, err
		}
		docs = append(docs, doc)
	}
}

// yamlError drops the parser's text, which may quote the content.
func yamlError(err error) error {
	if strings.Contains(err.Error(), "exceeded max depth") || strings.Contains(err.Error(), "excessive aliasing") {
		return errLimit
	}
	return errSyntax
}

// withinLimits walks n with its aliases expanded, and stops at a limit. An
// alias within its own anchor ends at maxDepth.
func withinLimits(n *yaml.Node, depth int, budget *int) bool {
	if n.Kind == yaml.AliasNode {
		return withinLimits(n.Alias, depth, budget)
	}
	if n.Kind == yaml.MappingNode || n.Kind == yaml.SequenceNode {
		depth++
	}
	*budget -= nodeBytes + len(n.Value)
	if depth > maxDepth || *budget < 0 {
		return false
	}
	return !slices.ContainsFunc(n.Content, func(c *yaml.Node) bool { return !withinLimits(c, depth, budget) })
}

func shallow(v any, depth int) bool {
	switch v := v.(type) {
	case map[string]any:
		for _, e := range v {
			if !shallow(e, depth+1) {
				return false
			}
		}
		return depth < maxDepth
	case []any:
		return depth < maxDepth && !slices.ContainsFunc(v, func(e any) bool { return !shallow(e, depth+1) })
	}
	return true
}

// jsonValue turns a decoded YAML value into one that JSON can hold, with
// scalar keys as strings, as Kubernetes reads YAML.
func jsonValue(v any) (any, error) {
	switch v := v.(type) {
	case map[string]any:
		for k, e := range v {
			j, err := jsonValue(e)
			if err != nil {
				return nil, err
			}
			v[k] = j
		}
		return v, nil
	case map[any]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			key := fmt.Sprint(k)
			if t, ok := k.(time.Time); ok {
				key = t.Format(time.RFC3339Nano)
			}
			if _, repeated := out[key]; repeated {
				return nil, errSyntax
			}
			j, err := jsonValue(e)
			if err != nil {
				return nil, err
			}
			out[key] = j
		}
		return out, nil
	case []any:
		for i, e := range v {
			j, err := jsonValue(e)
			if err != nil {
				return nil, err
			}
			v[i] = j
		}
		return v, nil
	case string:
		// Only !!binary gives one that isn't UTF-8.
		if !utf8.ValidString(v) {
			return strconv.Quote(v), nil
		}
	case float64:
		if math.IsNaN(v) || math.IsInf(v, 0) {
			return fmt.Sprint(v), nil
		}
	case time.Time:
		return v.Format(time.RFC3339Nano), nil
	}
	return v, nil
}

func anyString(v any, matches func(string) bool) bool {
	switch v := v.(type) {
	case string:
		return matches(v)
	case map[string]any:
		for k, e := range v {
			if matches(k) || anyString(e, matches) {
				return true
			}
		}
	case []any:
		return slices.ContainsFunc(v, func(e any) bool { return anyString(e, matches) })
	}
	return false
}

func isYAMLFile(p string) bool {
	return slices.Contains([]string{".yaml", ".yml", ".json"}, strings.ToLower(path.Ext(p)))
}

// isMarkdownFile reports whether p is a file that is prose by its name, so
// that created content need not parse.
func isMarkdownFile(p string) bool {
	return strings.EqualFold(path.Ext(p), ".md")
}
