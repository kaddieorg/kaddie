package schema_test

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/tools/schema"
)

// §9.4's catalog rows for an external tool's effective schema. A failure
// makes the tool SchemaInvalid in the registry.
func TestCompileExternal_CatalogRules(t *testing.T) {
	for name, tc := range map[string]struct {
		raw string
		ok  bool
	}{
		"object":                         {`{"type":"object","properties":{"q":{"type":"string"}}}`, true},
		"declares 2020-12":               {`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}`, true},
		"local $ref":                     {`{"type":"object","$defs":{"s":{"type":"string"}},"properties":{"q":{"$ref":"#/$defs/s"}}}`, true},
		"open additionalProperties":      {`{"type":"object","additionalProperties":true}`, true},
		"array without maxItems":         {`{"type":"object","properties":{"a":{"type":"array","items":{"type":"string"}}}}`, true},
		"string without maxLength":       {`{"type":"object","properties":{"q":{"type":"string"}}}`, true},
		"unbounded number":               {`{"type":"object","properties":{"n":{"type":"number"}}}`, true},
		"top level not an object":        {`{"type":"string"}`, false},
		"top level an array":             {`[{"type":"object"}]`, false},
		"no type":                        {`{"properties":{}}`, false},
		"declares draft-07":              {`{"$schema":"http://json-schema.org/draft-07/schema#","type":"object"}`, true},
		"declares 2019-09":               {`{"$schema":"https://json-schema.org/draft/2019-09/schema","type":"object"}`, true},
		"declares draft-04":              {`{"$schema":"http://json-schema.org/draft-04/schema#","type":"object"}`, false},
		"declares draft-07, remote $ref": {`{"$schema":"http://json-schema.org/draft-07/schema#","type":"object","properties":{"q":{"$ref":"https://evil.example/s.json"}}}`, false},
		"declares an unknown dialect":    {`{"$schema":"https://evil.example/schema","type":"object"}`, false},
		"remote $ref":                    {`{"type":"object","properties":{"q":{"$ref":"https://evil.example/s.json"}}}`, false},
		"does not compile":               {`{"type":"object","properties":{"q":{"type":"nonsense"}}}`, false},
		"not JSON":                       {`{"type":`, false},
		"at the size cap":                {`{"type":"object","description":"` + strings.Repeat("d", schema.MaxExternalSchemaBytes-34) + `"}`, true},
		"over the size cap":              {`{"type":"object","description":"` + strings.Repeat("d", schema.MaxExternalSchemaBytes-33) + `"}`, false},
	} {
		_, err := schema.CompileExternal(json.RawMessage(tc.raw))
		if (err == nil) != tc.ok {
			t.Errorf("%s: err = %v, want accepted %v", name, err, tc.ok)
		}
	}
}

func TestCompileExternal_ClosesAndCapsLikeCompile(t *testing.T) {
	s, err := schema.CompileExternal(json.RawMessage(`{"type":"object","additionalProperties":true,"properties":{"a":{"type":"array","items":{"type":"string"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if s.Validate(json.RawMessage(`{"b":1}`), 0) == nil {
		t.Error("an undeclared argument is accepted, whatever the schema says")
	}
	big := `{"a":[` + `"x"` + strings.Repeat(`,"x"`, schema.DefaultMaxItems) + `]}`
	if s.Validate(json.RawMessage(big), 0) == nil {
		t.Error("an array over the default cap is accepted")
	}
}

// A schema that declares draft-07 or 2019-09 is read under that draft, as
// the MCP TypeScript SDK's zod-to-json-schema output means it.
func TestCompileExternal_ReadsTheDeclaredDraft(t *testing.T) {
	s, err := schema.CompileExternal(json.RawMessage(`{"$schema":"http://json-schema.org/draft-07/schema#","type":"object",
		"definitions":{"name":{"type":"string","maxLength":3}},
		"properties":{"pair":{"type":"array","items":[{"$ref":"#/definitions/name"},{"type":"integer"}]}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if err := s.Validate(json.RawMessage(`{"pair":["abc",1]}`), 0); err != nil {
		t.Errorf("a valid draft-07 tuple is refused: %v", err)
	}
	if s.Validate(json.RawMessage(`{"pair":["abcd",1]}`), 0) == nil || s.Validate(json.RawMessage(`{"pair":["abc","x"]}`), 0) == nil {
		t.Error("draft-07 tuple items are not checked")
	}
	if s.Validate(json.RawMessage(`{"other":1}`), 0) == nil {
		t.Error("an undeclared argument is accepted under draft-07")
	}
}
