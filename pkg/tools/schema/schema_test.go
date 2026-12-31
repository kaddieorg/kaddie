package schema_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/tools/schema"
)

const listSchema = `{
  "type": "object",
  "properties": {
    "kind": {"type": "string", "maxLength": 20},
    "namespace": {"type": "string"},
    "limit": {"type": "integer", "minimum": 1, "maximum": 100},
    "names": {"type": "array", "items": {"type": "string"}},
    "few": {"type": "array", "items": {"type": "string"}, "maxItems": 2}
  },
  "required": ["kind"]
}`

// rn is a rune as a string, so the source holds no invisible characters.
func rn(r rune) string { return string(r) }

func compile(t *testing.T, raw string) *schema.Schema {
	t.Helper()
	s, err := schema.Compile(json.RawMessage(raw))
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func violations(t *testing.T, err error) []string {
	t.Helper()
	var e *schema.Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v, want *schema.Error", err)
	}
	return e.Violations
}

func TestValidate_AcceptsAndRejectsPerSchema(t *testing.T) {
	s := compile(t, listSchema)
	deep := func(n int) string {
		return strings.Repeat(`{"a":`, n) + `1` + strings.Repeat(`}`, n)
	}
	tests := []struct {
		name string
		args string
		want string // "" accepted, else a substring of the violations
	}{
		{"valid", `{"kind":"pods","limit":5}`, ""},
		{"empty means no arguments", ``, "kind"},
		{"null means no arguments", `null`, "kind"},
		{"missing required", `{}`, "kind"},
		{"unknown property", `{"kind":"pods","x":1}`, "x"},
		{"over maxLength", `{"kind":"` + strings.Repeat("a", 21) + `"}`, "/kind"},
		{"below minimum", `{"kind":"pods","limit":0}`, "/limit"},
		{"above maximum", `{"kind":"pods","limit":101}`, "/limit"},
		{"wrong type", `{"kind":5}`, "/kind"},
		{"array over declared cap", `{"kind":"pods","few":["a","b","c"]}`, "/few"},
		{"array default cap", `{"kind":"pods","names":[` + strings.TrimSuffix(strings.Repeat(`"a",`, 101), ",") + `]}`, "/names"},
		{"array at default cap", `{"kind":"pods","names":[` + strings.TrimSuffix(strings.Repeat(`"a",`, 100), ",") + `]}`, ""},
		{"not an object", `[1]`, "object"},
		{"not JSON", `{`, "valid JSON"},
		{"string without maxLength is bounded only by the whole document", `{"kind":"pods","namespace":"` + strings.Repeat("n", 8000) + `"}`, ""},
		{"nested at the limit", `{"kind":"pods","x":` + deep(5) + `}`, "x"},
		{"tab and newline allowed", `{"kind":"a\tb\nc"}`, ""},
		{"control character", `{"kind":"a\u0007b"}`, "U+0007"},
		{"zero width space (Cf)", `{"kind":"a` + rn(0x200b) + `b"}`, "U+200B"},
		{"private use (Co)", `{"kind":"a` + rn(0xe000) + `b"}`, "U+E000"},
		{"bidi override in a key (Cf)", `{"kind":"a","` + rn(0x202e) + `":1}`, "property name"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := s.Validate(json.RawMessage(tt.args), 0)
			if tt.want == "" {
				if err != nil {
					t.Fatalf("rejected: %v", err)
				}
				return
			}
			if err == nil {
				t.Fatal("accepted")
			}
			if !strings.Contains(strings.Join(violations(t, err), "|"), tt.want) {
				t.Errorf("violations %q lack %q", violations(t, err), tt.want)
			}
		})
	}
}

func TestValidate_FileTextMayHoldInvisibleCharactersAndCarriageReturns(t *testing.T) {
	s := compile(t, `{"type":"object","properties":{"why":{"type":"string"},"edits":{"type":"array","items":{"type":"object"}}}}`)
	s.FileText = "edits"
	for args, want := range map[string]string{
		`{"edits":[{"text":"a\r\n\u200b\u202e\ue000"}]}`: "",
		`{"edits":[{"text":"a\u001b"}]}`:                 "/edits/0/text",
		`{"edits":[{"a\u200b":"x"}]}`:                    "/edits/0",
		`{"why":"a\u200b"}`:                              "/why",
		`{"why":"a\r"}`:                                  "/why",
	} {
		err := s.Validate(json.RawMessage(args), 0)
		if want == "" && err != nil || want != "" && (err == nil || !strings.Contains(err.Error(), want+":")) {
			t.Errorf("%s: %v, want a violation at %q", args, err, want)
		}
	}
}

func TestValidate_ArgumentByteLimit(t *testing.T) {
	s := compile(t, `{"type":"object","properties":{"q":{"type":"string"}}}`)
	big := fmt.Sprintf(`{"q":%q}`, strings.Repeat("a", schema.MaxArgumentBytes))
	err := s.Validate(json.RawMessage(big), 0)
	if err == nil || !strings.Contains(strings.Join(violations(t, err), "|"), "byte limit") {
		t.Fatalf("a document over 16 KiB: %v", err)
	}
	if err := s.Validate(json.RawMessage(`{"q":"`+strings.Repeat("a", schema.MaxArgumentBytes-10)+`"}`), 0); err != nil {
		t.Errorf("a document under 16 KiB: %v", err)
	}
	if err := s.Validate(json.RawMessage(big), 1<<20); err != nil {
		t.Errorf("a raised limit: %v", err)
	}
}

func TestValidate_DepthOfNine(t *testing.T) {
	s := compile(t, `{"type":"object","properties":{"a":{}}}`)
	nest := func(n int) string { return strings.Repeat(`{"a":`, n) + `1` + strings.Repeat(`}`, n) }
	if err := s.Validate(json.RawMessage(nest(8)), 0); err != nil {
		t.Errorf("8 levels: %v", err)
	}
	err := s.Validate(json.RawMessage(nest(9)), 0)
	if err == nil || !strings.Contains(strings.Join(violations(t, err), "|"), "deeper than 8") {
		t.Errorf("9 levels: %v", err)
	}
}

func TestCompile_Refusals(t *testing.T) {
	for name, raw := range map[string]string{
		"not JSON":       `{`,
		"not an object":  `{"type":"string"}`,
		"no type":        `{"properties":{}}`,
		"bad keyword":    `{"type":"object","properties":{"a":{"type":"nonsense"}}}`,
		"remote ref":     `{"type":"object","properties":{"a":{"$ref":"https://example.com/s.json"}}}`,
		"remote ref $id": `{"type":"object","properties":{"a":{"$ref":"file:///etc/passwd"}}}`,
	} {
		if _, err := schema.Compile(json.RawMessage(raw)); err == nil {
			t.Errorf("%s: compiled", name)
		}
	}
}

func TestCompile_LocalRefsResolve(t *testing.T) {
	s := compile(t, `{"type":"object","$defs":{"ns":{"type":"string","maxLength":3}},"properties":{"a":{"$ref":"#/$defs/ns"}}}`)
	if err := s.Validate(json.RawMessage(`{"a":"abc"}`), 0); err != nil {
		t.Error(err)
	}
	if err := s.Validate(json.RawMessage(`{"a":"abcd"}`), 0); err == nil {
		t.Error("a local $ref's maxLength is not enforced")
	}
}

func TestCompile_ClosesTheTopLevelWhateverTheSchemaSays(t *testing.T) {
	s := compile(t, `{"type":"object","additionalProperties":true,"properties":{"a":{"type":"string"}}}`)
	if err := s.Validate(json.RawMessage(`{"a":"x","b":1}`), 0); err == nil {
		t.Error("an undeclared property is accepted")
	}
}
