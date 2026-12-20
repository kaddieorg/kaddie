package schema

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
)

// MaxExternalSchemaBytes caps an external tool's effective input schema, as
// canonical JSON, so that one source can't grow the catalog past what the
// agent reads.
const MaxExternalSchemaBytes = 16 << 10

// externalDrafts are the JSON Schema dialects an external tool's schema may
// declare, by their $schema URL without scheme or empty fragment. 2020-12 is
// what a schema that declares none is read as; MCP servers built on the
// TypeScript SDK declare draft-07.
var externalDrafts = []string{
	"json-schema.org/draft/2020-12/schema",
	"json-schema.org/draft/2019-09/schema",
	"json-schema.org/draft-07/schema",
}

// CompileExternal is the catalog check of §9.4 for an external tool's
// effective input schema: Compile's rules (an object at the top level, closed
// by kaddie-tools, local $ref only, arrays capped), compiled as JSON Schema
// 2020-12, or as the 2019-09 or draft-07 it declares, at most
// MaxExternalSchemaBytes. A schema that declares any other dialect fails
// rather than being read under rules the server didn't mean. A failing tool
// is unavailable with SchemaInvalid; the error says why.
func CompileExternal(raw json.RawMessage) (*Schema, error) {
	var top struct {
		Schema *string `json:"$schema"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, errors.New("input schema must be a JSON object")
	}
	if top.Schema != nil && !knownDraft(*top.Schema) {
		return nil, fmt.Errorf("input schema declares %q: only JSON Schema 2020-12, 2019-09 and draft-07 are accepted", *top.Schema)
	}
	canon, err := canonicaljson.Transform(raw)
	if err != nil {
		return nil, fmt.Errorf("input schema is not canonical JSON: %w", err)
	}
	if len(canon) > MaxExternalSchemaBytes {
		return nil, fmt.Errorf("input schema is too large: %d bytes of canonical JSON, over %d", len(canon), MaxExternalSchemaBytes)
	}
	return Compile(raw)
}

func knownDraft(url string) bool {
	u := strings.TrimSuffix(url, "#")
	if rest, ok := strings.CutPrefix(u, "https://"); ok {
		u = rest
	} else if rest, ok := strings.CutPrefix(u, "http://"); ok {
		u = rest
	} else {
		return false
	}
	return slices.Contains(externalDrafts, u)
}
