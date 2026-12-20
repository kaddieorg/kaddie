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
		"object":                      {`{"type":"object","properties":{"q":{"type":"string"}}}`, true},
		"declares 2020-12":            {`{"$schema":"https://json-schema.org/draft/2020-12/schema","type":"object"}`, true},
		"local $ref":                  {`{"type":"object","$defs":{"s":{"type":"string"}},"properties":{"q":{"$ref":"#/$defs/s"}}}`, true},
		"open additionalProperties":   {`{"type":"object","additionalProperties":true}`, true},
		"array without maxItems":      {`{"type":"object","properties":{"a":{"type":"array","items":{"type":"string"}}}}`, true},
		"string without maxLength":    {`{"type":"object","properties":{"q":{"type":"string"}}}`, true},
		"unbounded number":            {`{"type":"object","properties":{"n":{"type":"number"}}}`, true},
		"top level not an object":     {`{"type":"string"}`, false},
		"top level an array":          {`[{"type":"object"}]`, false},
		"no type":                     {`{"properties":{}}`, false},
		"declares draft-07":           {`{"$schema":"http://json-schema.org/draft-07/schema#","type":"object"}`, false},
		"declares an unknown dialect": {`{"$schema":"https://evil.example/schema","type":"object"}`, false},
		"remote $ref":                 {`{"type":"object","properties":{"q":{"$ref":"https://evil.example/s.json"}}}`, false},
		"does not compile":            {`{"type":"object","properties":{"q":{"type":"nonsense"}}}`, false},
		"not JSON":                    {`{"type":`, false},
		"at the size cap":             {`{"type":"object","description":"` + strings.Repeat("d", schema.MaxExternalSchemaBytes-34) + `"}`, true},
		"over the size cap":           {`{"type":"object","description":"` + strings.Repeat("d", schema.MaxExternalSchemaBytes-33) + `"}`, false},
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
