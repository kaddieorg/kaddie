package discovery_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	kd "github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
)

type fakeSchemas struct {
	summary map[string]any
	cols    []kd.Column
	err     error
}

func (f fakeSchemas) Schema(context.Context, kd.Type) (map[string]any, []kd.Column, error) {
	return f.summary, f.cols, f.err
}

type upper struct{ err error }

func (u upper) RedactText(_ context.Context, s string) (string, error) {
	return strings.ReplaceAll(s, "hunter2", "<redacted:x:00000000>"), u.err
}

func tools(t *testing.T, schemas kd.SchemaSource, text kd.TextRedactor) (map[string]catalog.Handler, []catalog.Builtin) {
	t.Helper()
	rev := &fakeReviewer{}
	rev.grant("/pods")
	s, _ := newService(t, rev, nil)
	bs := kd.Tools(kd.Deps{Service: s, Schemas: schemas, Text: text})
	out := map[string]catalog.Handler{}
	for _, b := range bs {
		out[b.Def.WireName] = b.Handle
	}
	return out, bs
}

func TestToolsAreRegisteredInCatalogOrderAndCompile(t *testing.T) {
	_, bs := tools(t, fakeSchemas{}, upper{})
	var names []string
	for _, b := range bs {
		names = append(names, b.Def.WireName)
	}
	if strings.Join(names, ",") != "list_api_resources,describe_type" {
		t.Errorf("tools = %v", names)
	}
	if _, err := catalog.New(bs, nil, nil); err != nil {
		t.Fatal(err)
	}
}

func TestListAPIResources(t *testing.T) {
	h, _ := tools(t, fakeSchemas{}, upper{})
	res, err := h["list_api_resources"](context.Background(), catalog.Call{})
	if err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal([]byte(res.Content), &got); err != nil {
		t.Fatal(err)
	}
	if len(got) != 6 || got[0]["resource"] != "nodes" || got[1]["status"] != "readable" || got[2]["status"] != "type-only" {
		t.Errorf("list = %v", got)
	}
	if res.ContentType != "application/json" || res.ClusterWide || len(res.Namespaces) != 0 || len(res.Objects) != 0 {
		t.Errorf("result = %+v: discovery reads no instance", res)
	}
}

func TestDescribeType(t *testing.T) {
	h, _ := tools(t, fakeSchemas{
		summary: map[string]any{"type": "object", "description": "password hunter2"},
		cols:    []kd.Column{{Name: "Ready", Type: "string", JSONPath: ".status.ready"}},
	}, upper{})
	res, err := h["describe_type"](context.Background(), catalog.Call{Args: json.RawMessage(`{"kind":"widgets"}`)})
	if err != nil {
		t.Fatal(err)
	}
	var d kd.Description
	if err := json.Unmarshal([]byte(res.Content), &d); err != nil {
		t.Fatal(err)
	}
	if d.Kind != "Widget" || d.Scope != "Namespaced" || d.Version != "v2" || d.Status != kd.TypeOnly || len(d.PrinterColumns) != 1 {
		t.Errorf("description = %+v", d)
	}
	if strings.Contains(res.Content, "hunter2") {
		t.Error("describe_type's result was not redacted")
	}
	if res.ClusterWide || len(res.Namespaces) != 0 {
		t.Errorf("attribution = %+v", res.Attribution)
	}
}

func TestDescribeType_SchemaFailureIsANoteNotAnError(t *testing.T) {
	h, _ := tools(t, fakeSchemas{err: errors.New("no OpenAPI")}, upper{})
	res, err := h["describe_type"](context.Background(), catalog.Call{Args: json.RawMessage(`{"kind":"Pod"}`)})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(res.Content, "schemaNote") || !strings.Contains(res.Content, "no OpenAPI") {
		t.Errorf("content = %s", res.Content)
	}
}

func TestDescribeType_UnknownAndAmbiguousKinds(t *testing.T) {
	h, _ := tools(t, fakeSchemas{}, upper{})
	for _, args := range []string{`{"kind":"gadgets"}`, `{"kind":"pods"}`} {
		_, err := h["describe_type"](context.Background(), catalog.Call{Args: json.RawMessage(args)})
		var ae *api.Error
		if !errors.As(err, &ae) || ae.Reason != api.ReasonInvalidArguments {
			t.Errorf("%s: %v", args, err)
		}
	}
}

func TestDescribeType_RedactionFailureIsReturned(t *testing.T) {
	h, _ := tools(t, fakeSchemas{}, upper{err: errors.New("boom")})
	if _, err := h["describe_type"](context.Background(), catalog.Call{Args: json.RawMessage(`{"kind":"Pod"}`)}); err == nil {
		t.Fatal("a failed redaction returned content")
	}
}
