// Package schema compiles and enforces a tool's input schema (kaddie-tools
// tab §9.4, design L10): JSON Schema 2020-12 through jsonschema/v6, closed at
// the top level, with local references only, a default cap on arrays, and the
// per-call rules every argument document obeys whatever its schema says.
package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/santhosh-tekuri/jsonschema/v6"
	"golang.org/x/text/language"
	"golang.org/x/text/message"
)

// Limits of §9.4.
const (
	// MaxArgumentBytes is tools.defaults.limits.maxArgumentBytes' default.
	MaxArgumentBytes = 16 << 10
	// MaxDepth is how deep an argument document may nest.
	MaxDepth = 8
	// DefaultMaxItems caps an array whose schema declares no maxItems.
	DefaultMaxItems = 100
)

const resourceURL = "urn:kaddie:tool-input.json"

type Schema struct {
	compiled *jsonschema.Schema
	// FileText names a top-level argument that quotes files, whose tool judges
	// the invisible characters in it. Its strings may hold them, and carriage
	// returns.
	FileText string
}

// Compile compiles raw, which must describe an object. It sets
// additionalProperties to false at the top level and gives every array without
// maxItems the default cap. A $ref that leaves the document is an error: a
// remote reference is never fetched.
func Compile(raw json.RawMessage) (*Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, fmt.Errorf("input schema is not JSON: %w", err)
	}
	top, ok := doc.(map[string]any)
	if !ok || top["type"] != "object" {
		return nil, errors.New("input schema must be an object schema with type object")
	}
	top["additionalProperties"] = false
	capArrays(top)

	c := jsonschema.NewCompiler()
	c.UseLoader(localOnly{})
	if err := c.AddResource(resourceURL, top); err != nil {
		return nil, fmt.Errorf("input schema: %w", err)
	}
	compiled, err := c.Compile(resourceURL)
	if err != nil {
		return nil, fmt.Errorf("input schema: %w", err)
	}
	return &Schema{compiled: compiled}, nil
}

type localOnly struct{}

func (localOnly) Load(url string) (any, error) {
	return nil, fmt.Errorf("remote reference %q is not allowed", url)
}

func capArrays(v any) {
	switch x := v.(type) {
	case map[string]any:
		if t, ok := x["type"].(string); ok && t == "array" {
			if _, has := x["maxItems"]; !has {
				x["maxItems"] = json.Number(fmt.Sprint(DefaultMaxItems))
			}
		}
		for _, child := range x {
			capArrays(child)
		}
	case []any:
		for _, child := range x {
			capArrays(child)
		}
	}
}

// Error is an argument document that breaks a rule. Violations name each
// field path and rule, in a stable order.
type Error struct{ Violations []string }

func (e *Error) Error() string { return "invalid arguments: " + strings.Join(e.Violations, "; ") }

func violation(path []string, rule string) string {
	return pointer(path) + ": " + rule
}

func pointer(path []string) string {
	if len(path) == 0 {
		return "/"
	}
	var b strings.Builder
	for _, p := range path {
		b.WriteByte('/')
		b.WriteString(strings.NewReplacer("~", "~0", "/", "~1").Replace(p))
	}
	return b.String()
}

// Validate checks args, the JSON object the agent sent, against the schema
// and the per-call rules of §9.4. Empty or null args mean {}. maxBytes of 0
// means MaxArgumentBytes. The result is nil or an *Error.
func (s *Schema) Validate(args json.RawMessage, maxBytes int) error {
	if maxBytes <= 0 {
		maxBytes = MaxArgumentBytes
	}
	if len(args) > maxBytes {
		return &Error{[]string{fmt.Sprintf("/: arguments are %d bytes, over the %d byte limit", len(args), maxBytes)}}
	}
	trimmed := bytes.TrimSpace(args)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		trimmed = []byte("{}")
	}
	v, err := jsonschema.UnmarshalJSON(bytes.NewReader(trimmed))
	if err != nil {
		return &Error{[]string{"/: arguments are not valid JSON"}}
	}
	if _, ok := v.(map[string]any); !ok {
		return &Error{[]string{"/: arguments must be a JSON object"}}
	}
	var out []string
	s.walk(v, nil, &out)
	if len(out) > 0 {
		return &Error{out}
	}
	if err := s.compiled.Validate(v); err != nil {
		var ve *jsonschema.ValidationError
		if !errors.As(err, &ve) {
			return &Error{[]string{"/: " + err.Error()}}
		}
		return &Error{leaves(ve)}
	}
	return nil
}

var printer = message.NewPrinter(language.English)

func leaves(ve *jsonschema.ValidationError) []string {
	var out []string
	var rec func(*jsonschema.ValidationError)
	rec = func(e *jsonschema.ValidationError) {
		if len(e.Causes) == 0 {
			out = append(out, violation(e.InstanceLocation, e.ErrorKind.LocalizedString(printer)))
			return
		}
		for _, c := range e.Causes {
			rec(c)
		}
	}
	rec(ve)
	sort.Strings(out)
	return slicesCompact(out)
}

func slicesCompact(s []string) []string {
	out := s[:0]
	for i, x := range s {
		if i == 0 || x != s[i-1] {
			out = append(out, x)
		}
	}
	return out
}

func (s *Schema) walk(v any, path []string, out *[]string) {
	if len(path) >= MaxDepth {
		if isContainer(v) {
			*out = append(*out, violation(path, fmt.Sprintf("nested deeper than %d levels", MaxDepth)))
		}
		return
	}
	fileText := len(path) > 0 && path[0] == s.FileText
	switch x := v.(type) {
	case string:
		if r, bad := forbiddenRune(x, fileText); bad {
			*out = append(*out, violation(path, fmt.Sprintf("contains the forbidden character U+%04X", r)))
		}
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			if r, bad := forbiddenRune(k, false); bad {
				*out = append(*out, violation(path, fmt.Sprintf("a property name contains the forbidden character U+%04X", r)))
				continue
			}
			s.walk(x[k], append(path[:len(path):len(path)], k), out)
		}
	case []any:
		for i, e := range x {
			s.walk(e, append(path[:len(path):len(path)], fmt.Sprint(i)), out)
		}
	}
}

func isContainer(v any) bool {
	switch v.(type) {
	case map[string]any, []any:
		return true
	}
	return false
}

func forbiddenRune(s string, fileText bool) (rune, bool) {
	for i := 0; i < len(s); {
		r, n := utf8.DecodeRuneInString(s[i:])
		i += n
		if r == '\t' || r == '\n' || fileText && r == '\r' {
			continue
		}
		if unicode.IsControl(r) || !fileText && (unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Co, r)) {
			return r, true
		}
	}
	return 0, false
}
