package registry

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/pmezard/go-difflib/difflib"

	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
	"github.com/kaddieorg/kaddie/pkg/tools/result"
)

const (
	// MaxDiffBytes caps the diff a definition change logs (§15.2).
	MaxDiffBytes = 8 << 10
	// MaxDiffInput is the largest definition text definitionDiff diffs: the
	// diff takes time quadratic in its input, on the registry's one goroutine.
	MaxDiffInput = 32 << 10
)

// tooLargeToDiff is the diff a definition change logs when either side is
// over MaxDiffInput.
const tooLargeToDiff = "too large to diff"

// served is one external tool as the catalog serves it.
type served struct {
	display, wire, description string
	schema                     json.RawMessage
	hash                       string
}

// definitionHash is sha256 over the canonical JSON of the wire name,
// description and input schema (§7.2).
func definitionHash(wire, description string, schema json.RawMessage) string {
	b, err := canonicaljson.Marshal(map[string]any{"name": wire, "description": description, "inputSchema": schema})
	if err != nil {
		return ""
	}
	sum := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(sum[:])
}

// definitionText is what a definition change diffs: the description, then
// the schema indented with sorted keys.
func definitionText(s served) string {
	var b strings.Builder
	b.WriteString("description:\n")
	b.WriteString(s.description)
	b.WriteString("\ninputSchema:\n")
	if canon, err := canonicaljson.Transform(s.schema); err == nil {
		var ind bytes.Buffer
		if json.Indent(&ind, canon, "", "  ") == nil {
			b.Write(ind.Bytes())
		}
	}
	b.WriteString("\n")
	return b.String()
}

// definitionDiff is a unified diff of two definitions, cut at MaxDiffBytes,
// or tooLargeToDiff when either is over MaxDiffInput.
func definitionDiff(old, cur served) string {
	a, b := definitionText(old), definitionText(cur)
	if len(a) > MaxDiffInput || len(b) > MaxDiffInput {
		return tooLargeToDiff
	}
	diff, err := difflib.GetUnifiedDiffString(difflib.UnifiedDiff{
		A: difflib.SplitLines(a), B: difflib.SplitLines(b),
		FromFile: old.hash, ToFile: cur.hash, Context: 3,
	})
	if err != nil {
		return ""
	}
	return result.Cut(diff, MaxDiffBytes)
}

// params renders a schema's parameters for the §6.5 log line, in the
// schema's order: "logql string<=2000 (overlay), limit integer 1..500".
func params(schema json.RawMessage, overlaid []string) string {
	var top struct {
		Properties json.RawMessage `json:"properties"`
	}
	if json.Unmarshal(schema, &top) != nil || len(top.Properties) == 0 {
		return ""
	}
	dec := json.NewDecoder(bytes.NewReader(top.Properties))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return ""
	}
	var out []string
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return strings.Join(out, ", ")
		}
		name, _ := t.(string)
		var p property
		if dec.Decode(&p) != nil {
			return strings.Join(out, ", ")
		}
		s := name + " " + p.String()
		if slices.Contains(overlaid, name) {
			s += " (overlay)"
		}
		out = append(out, s)
	}
	return strings.Join(out, ", ")
}

type property struct {
	Type      any       `json:"type"`
	MaxLength *int      `json:"maxLength"`
	Minimum   *float64  `json:"minimum"`
	Maximum   *float64  `json:"maximum"`
	MaxItems  *int      `json:"maxItems"`
	Enum      []any     `json:"enum"`
	Items     *property `json:"items"`
}

func (p property) String() string {
	typ := fmt.Sprint(p.Type)
	if p.Type == nil {
		typ = "any"
	}
	if typ == "array" && p.Items != nil {
		typ = "[]" + p.Items.String()
	}
	switch {
	case len(p.Enum) > 0:
		var vals []string
		for _, v := range p.Enum {
			vals = append(vals, fmt.Sprint(v))
		}
		typ += " (" + strings.Join(vals, "|") + ")"
	case p.MaxLength != nil:
		typ += fmt.Sprintf("<=%d", *p.MaxLength)
	case p.Minimum != nil && p.Maximum != nil:
		typ += fmt.Sprintf(" %g..%g", *p.Minimum, *p.Maximum)
	case p.Minimum != nil:
		typ += fmt.Sprintf(">=%g", *p.Minimum)
	case p.Maximum != nil:
		typ += fmt.Sprintf("<=%g", *p.Maximum)
	}
	if p.MaxItems != nil {
		typ += fmt.Sprintf(" max %d", *p.MaxItems)
	}
	return typ
}
