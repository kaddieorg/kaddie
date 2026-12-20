package agent

import (
	"bytes"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/santhosh-tekuri/jsonschema/v6"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

type toolEntry struct {
	def       llm.ToolDef
	display   string
	source    string
	memory    *MemoryTool
	schema    *jsonschema.Schema
	schemaErr error
}

// toolIndex is what a run may call. defs and byName are the tools offered
// from the first call: the catalog's tools, the session-memory tools, then
// search_tools when the catalog has deferred tools and sources. deferred are
// the catalog's deferred tools, callable once search_tools has loaded them.
type toolIndex struct {
	defs     []llm.ToolDef
	byName   map[string]*toolEntry
	deferred map[string]*toolEntry
}

func newToolIndex(cat api.Catalog, memory []MemoryTool) (toolIndex, []string) {
	idx := toolIndex{byName: map[string]*toolEntry{}, deferred: map[string]*toolEntry{}}
	var warnings []string
	compile := func(e *toolEntry) {
		e.schema, e.schemaErr = compileSchema(e.def.InputSchema)
		if e.schemaErr != nil {
			warnings = append(warnings, fmt.Sprintf("tool %q has a schema that does not compile: %v", e.def.Name, e.schemaErr))
		}
	}
	add := func(e *toolEntry) {
		if _, dup := idx.byName[e.def.Name]; dup {
			warnings = append(warnings, fmt.Sprintf("tool %q is offered twice; the first stands", e.def.Name))
			return
		}
		compile(e)
		idx.byName[e.def.Name] = e
		idx.defs = append(idx.defs, e.def)
	}
	reserved := map[string]bool{ToolSearchTools: true}
	for _, m := range memory {
		reserved[m.Def.Name] = true
	}
	external := func(t api.ToolDef) *toolEntry {
		return &toolEntry{
			def:     llm.ToolDef{Name: t.WireName, Description: t.Description, InputSchema: t.InputSchema},
			display: t.DisplayName, source: t.Source,
		}
	}
	for _, t := range cat.Tools {
		if reserved[t.WireName] {
			warnings = append(warnings, fmt.Sprintf("kaddie-tools offers %q, which the agent serves itself; the catalog's is ignored", t.WireName))
			continue
		}
		add(external(t))
	}
	for i := range memory {
		m := &memory[i]
		add(&toolEntry{def: m.Def, display: m.Def.Name, memory: m})
	}
	var deferred []api.ToolDef
	for _, t := range cat.Deferred {
		_, dup := idx.deferred[t.WireName]
		if reserved[t.WireName] || dup || idx.byName[t.WireName] != nil {
			warnings = append(warnings, fmt.Sprintf("deferred tool %q has the name of another tool; it is ignored", t.WireName))
			continue
		}
		e := external(t)
		compile(e)
		idx.deferred[t.WireName] = e
		deferred = append(deferred, t)
	}
	if len(deferred) > 0 && len(cat.Sources) > 0 {
		search := searchTool(deferred, cat.Sources)
		add(&toolEntry{def: search.Def, display: search.Def.Name, memory: &search})
	}
	return idx, warnings
}

// lookup is the tool a call names: one offered from the first call, or a
// deferred tool the run has loaded. unloaded reports a deferred tool the run
// hasn't loaded.
func (idx toolIndex) lookup(name string, loaded []string) (e *toolEntry, unloaded bool) {
	if e := idx.byName[name]; e != nil {
		return e, false
	}
	if e := idx.deferred[name]; e != nil {
		if slices.Contains(loaded, name) {
			return e, false
		}
		return nil, true
	}
	return nil, false
}

// active splits a run's loaded tools into those this catalog still has and
// those it dropped.
func (idx toolIndex) active(loaded []string) (kept, dropped []string) {
	kept = []string{}
	for _, name := range loaded {
		if idx.deferred[name] != nil {
			kept = append(kept, name)
		} else {
			dropped = append(dropped, name)
		}
	}
	return kept, dropped
}

func (idx toolIndex) deferredTools() map[string]llm.ToolDef {
	out := make(map[string]llm.ToolDef, len(idx.deferred))
	for name, e := range idx.deferred {
		out[name] = e.def
	}
	return out
}

func compileSchema(raw json.RawMessage) (*jsonschema.Schema, error) {
	doc, err := jsonschema.UnmarshalJSON(bytes.NewReader(raw))
	if err != nil {
		return nil, err
	}
	c := jsonschema.NewCompiler()
	c.DefaultDraft(jsonschema.Draft2020)
	c.UseLoader(jsonschema.SchemeURLLoader{})
	const url = "kaddie-tool-schema.json"
	if err := c.AddResource(url, doc); err != nil {
		return nil, err
	}
	return c.Compile(url)
}

const maxParseMessage = 1 << 10

func (e *toolEntry) parse(args json.RawMessage) error {
	if e.schemaErr != nil {
		return fmt.Errorf("the schema of tool %s is unusable, so it cannot be called", e.def.Name)
	}
	if len(bytes.TrimSpace(args)) == 0 {
		args = json.RawMessage(`{}`)
	}
	inst, err := jsonschema.UnmarshalJSON(bytes.NewReader(args))
	if err != nil {
		return fmt.Errorf("the arguments are not valid JSON: %w", err)
	}
	if _, ok := inst.(map[string]any); !ok {
		return fmt.Errorf("the arguments must be a JSON object")
	}
	if err := e.schema.Validate(inst); err != nil {
		return fmt.Errorf("the arguments do not match the schema of %s: %s", e.def.Name, cutUTF8(oneLine(err.Error()), maxParseMessage))
	}
	return nil
}

func oneLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}
