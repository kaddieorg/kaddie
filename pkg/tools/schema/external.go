package schema

import (
	"encoding/json"
	"errors"
	"fmt"
)

// Draft2020 is the one JSON Schema dialect an external tool's schema may
// declare.
const Draft2020 = "https://json-schema.org/draft/2020-12/schema"

// CompileExternal is the catalog check of §9.4 for an external tool's
// effective input schema: Compile's rules (an object at the top level, closed
// by kaddie-tools, local $ref only, arrays capped), compiled as JSON Schema
// 2020-12. A schema that declares another dialect fails rather than being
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
	return Compile(raw)
}
