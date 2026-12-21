package schema_test

import (
	"encoding/json"
	"errors"
	"reflect"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/tools/schema"
)

const grafanaQuery = `{"type":"object","properties":{` +
	`"logql":{"type":"string"},` +
	`"namespace":{"type":"string","maxLength":63,"pattern":"^[a-z0-9-]+$"},` +
	`"limit":{"type":"integer","minimum":1,"maximum":1000},` +
	`"labels":{"type":"array","items":{"type":"string"}},` +
	`"direction":{"type":"string","enum":["forward","backward"]},` +
	`"datasourceUid":{"type":"string"}},` +
	`"required":["logql","datasourceUid"]}`

func inputs(t *testing.T, doc string) map[string]json.RawMessage {
	t.Helper()
	var m map[string]json.RawMessage
	if err := json.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func effective(t *testing.T, doc string) schema.Overlaid {
	t.Helper()
	out, err := schema.ApplyOverlay(json.RawMessage(grafanaQuery), inputs(t, doc))
	if err != nil {
		t.Fatalf("overlay %s: %v", doc, err)
	}
	return out
}

func validates(t *testing.T, s json.RawMessage, args string) bool {
	t.Helper()
	c, err := schema.CompileExternal(s)
	if err != nil {
		t.Fatalf("effective schema does not compile: %v\n%s", err, s)
	}
	return c.Validate(json.RawMessage(args), 0) == nil
}

// TT16 (schema side): each overlay row of §7.2 that tightens takes effect
// in the schema calls are validated against.
func TestTT16_AnOverlayThatTightensTakesEffect(t *testing.T) {
	for name, tc := range map[string]struct {
		overlay        string
		accept, refuse string
	}{
		"maxLength where the server has none": {`{"logql":{"maxLength":5}}`, `{"logql":"abcde","datasourceUid":"u"}`, `{"logql":"abcdef","datasourceUid":"u"}`},
		"maxLength inside the server's":       {`{"namespace":{"maxLength":3}}`, `{"logql":"q","namespace":"abc","datasourceUid":"u"}`, `{"logql":"q","namespace":"abcd","datasourceUid":"u"}`},
		"maximum":                             {`{"limit":{"maximum":500}}`, `{"logql":"q","limit":500,"datasourceUid":"u"}`, `{"logql":"q","limit":501,"datasourceUid":"u"}`},
		"minimum":                             {`{"limit":{"minimum":10}}`, `{"logql":"q","limit":10,"datasourceUid":"u"}`, `{"logql":"q","limit":9,"datasourceUid":"u"}`},
		"maxItems":                            {`{"labels":{"maxItems":2}}`, `{"logql":"q","labels":["a","b"],"datasourceUid":"u"}`, `{"logql":"q","labels":["a","b","c"],"datasourceUid":"u"}`},
		"enum subset":                         {`{"direction":{"enum":["backward"]}}`, `{"logql":"q","direction":"backward","datasourceUid":"u"}`, `{"logql":"q","direction":"forward","datasourceUid":"u"}`},
		"enum where the server has none":      {`{"logql":{"enum":["up"]}}`, `{"logql":"up","datasourceUid":"u"}`, `{"logql":"down","datasourceUid":"u"}`},
		"pattern where the server has none":   {`{"logql":{"pattern":"^\\{"}}`, `{"logql":"{a}","datasourceUid":"u"}`, `{"logql":"a","datasourceUid":"u"}`},
	} {
		t.Run(name, func(t *testing.T) {
			out := effective(t, tc.overlay)
			if !validates(t, out.Schema, tc.accept) {
				t.Errorf("refused %s\n%s", tc.accept, out.Schema)
			}
			if validates(t, out.Schema, tc.refuse) {
				t.Errorf("accepted %s\n%s", tc.refuse, out.Schema)
			}
		})
	}
}

// A pattern is checked as well as the server's own.
func TestTT16_AnOverlayPatternAddsToTheServers(t *testing.T) {
	out := effective(t, `{"namespace":{"pattern":"^team-"}}`)
	for args, ok := range map[string]bool{
		`{"logql":"q","namespace":"team-a","datasourceUid":"u"}`: true,
		`{"logql":"q","namespace":"other","datasourceUid":"u"}`:  false,
		`{"logql":"q","namespace":"team-A","datasourceUid":"u"}`: false,
	} {
		if got := validates(t, out.Schema, args); got != ok {
			t.Errorf("%s: valid %v, want %v\n%s", args, got, ok, out.Schema)
		}
	}
}

func TestTT16_AnOverlayThatLoosensIsRefused(t *testing.T) {
	for name, overlay := range map[string]string{
		"maxLength above the server's":  `{"namespace":{"maxLength":64}}`,
		"maximum above the server's":    `{"limit":{"maximum":1001}}`,
		"minimum below the server's":    `{"limit":{"minimum":0}}`,
		"maxItems above the default":    `{"labels":{"maxItems":101}}`,
		"enum value the server lacks":   `{"direction":{"enum":["forward","sideways"]}}`,
		"a parameter the server lacks":  `{"extra":{"maxLength":5}}`,
		"a key outside the table":       `{"logql":{"type":"integer"}}`,
		"a description":                 `{"logql":{"description":"anything"}}`,
		"a value the server refuses":    `{"direction":{"value":"sideways"}}`,
		"a value the overlay refuses":   `{"limit":{"maximum":10,"value":20}}`,
		"a value with the wrong type":   `{"datasourceUid":{"value":7}}`,
		"maxLength with a fixed value":  `{"logql":{"maxLength":2,"value":"long"}}`,
		"additionalProperties smuggled": `{"logql":{"additionalProperties":true}}`,
	} {
		t.Run(name, func(t *testing.T) {
			_, err := schema.ApplyOverlay(json.RawMessage(grafanaQuery), inputs(t, overlay))
			var le *schema.LoosensError
			if !errors.As(err, &le) {
				t.Fatalf("got %v, want a LoosensError", err)
			}
		})
	}
}

// A malformed overlay or server schema is not a loosening: the registry
// makes the tool SchemaInvalid.
func TestApplyOverlay_MalformedIsNotALoosening(t *testing.T) {
	for name, tc := range map[string]struct{ server, overlay string }{
		"maxLength not a count":  {grafanaQuery, `{"logql":{"maxLength":"long"}}`},
		"negative maxItems":      {grafanaQuery, `{"labels":{"maxItems":-1}}`},
		"empty enum":             {grafanaQuery, `{"direction":{"enum":[]}}`},
		"pattern not a string":   {grafanaQuery, `{"logql":{"pattern":5}}`},
		"server schema an array": {`[]`, `{"q":{"maxLength":1}}`},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := schema.ApplyOverlay(json.RawMessage(tc.server), inputs(t, tc.overlay))
			var le *schema.LoosensError
			if err == nil || errors.As(err, &le) {
				t.Fatalf("got %v, want a non-loosening error", err)
			}
		})
	}
}

// A fixed value leaves the LLM's schema (properties and required) and is
// returned for the call; the other parameters keep the server's order.
func TestTT16_AFixedValueLeavesTheSchema(t *testing.T) {
	out := effective(t, `{"datasourceUid":{"value":"P8E80F9AEF21F6940"},"limit":{"maximum":500}}`)
	if got := string(out.Fixed["datasourceUid"]); got != `"P8E80F9AEF21F6940"` || len(out.Fixed) != 1 {
		t.Errorf("fixed %v", out.Fixed)
	}
	if !reflect.DeepEqual(out.Changed, []string{"datasourceUid", "limit"}) {
		t.Errorf("changed %v", out.Changed)
	}
	var s struct {
		Properties json.RawMessage `json:"properties"`
		Required   []string        `json:"required"`
	}
	if err := json.Unmarshal(out.Schema, &s); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(out.Schema), "datasourceUid") {
		t.Errorf("schema still names the fixed parameter: %s", out.Schema)
	}
	if !reflect.DeepEqual(s.Required, []string{"logql"}) {
		t.Errorf("required %v", s.Required)
	}
	order := []string{"logql", "namespace", "limit", "labels", "direction"}
	last := -1
	for _, p := range order {
		i := strings.Index(string(s.Properties), `"`+p+`"`)
		if i < last {
			t.Errorf("properties out of the server's order: %s", s.Properties)
		}
		last = i
	}
	if validates(t, out.Schema, `{"logql":"q","datasourceUid":"other"}`) {
		t.Error("the LLM can still send the fixed parameter")
	}
	if !validates(t, out.Schema, `{"logql":"q"}`) {
		t.Error("a call without the fixed parameter is refused")
	}
}

func TestApplyOverlay_NoInputsKeepsTheServersSchema(t *testing.T) {
	out, err := schema.ApplyOverlay(json.RawMessage(grafanaQuery), nil)
	if err != nil || string(out.Schema) != grafanaQuery || len(out.Fixed) != 0 || len(out.Changed) != 0 {
		t.Errorf("got %+v, %v", out, err)
	}
}
