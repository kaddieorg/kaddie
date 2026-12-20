package schema

import (
	"encoding/json"
	"errors"
	"fmt"

	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
)

// Draft2020 is the one JSON Schema dialect an external tool's schema may
// declare.
const Draft2020 = "https://json-schema.org/draft/2020-12/schema"

// MaxExternalSchemaBytes caps an external tool's effective input schema, as
// canonical JSON, so that one source can't grow the catalog past what the
// agent reads.
const MaxExternalSchemaBytes = 16 << 10

// CompileExternal is the catalog check of §9.4 for an external tool's
// effective input schema: Compile's rules (an object at the top level, closed
// by kaddie-tools, local $ref only, arrays capped), compiled as JSON Schema
// 2020-12, at most MaxExternalSchemaBytes. A schema that declares another dialect fails rather than being
// read under rules the server didn't mean. A failing tool is unavailable with
// SchemaInvalid; the error says why.
func CompileExternal(raw json.RawMessage) (*Schema, error) {
	var top struct {
		Schema *string `json:"$schema"`
	}
	if err := json.Unmarshal(raw, &top); err != nil {
		return nil, errors.New("input schema must be a JSON object")
	}
	if top.Schema != nil && *top.Schema != Draft2020 && *top.Schema != Draft2020+"#" {
		return nil, fmt.Errorf("input schema declares %q: only JSON Schema 2020-12 is accepted", *top.Schema)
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
