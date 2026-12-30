package registry_test

import (
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
)

const reloadDoc = `
sources:
  - name: cat
    type: http
    url: https://cat.example
    tools:%s
  - name: graf
    type: mcp
    url: https://graf.example/mcp
`

func reloadRig(t *testing.T) *rig {
	t.Helper()
	f := &fake{}
	r := newRig(t, fmt.Sprintf(reloadDoc, httpTools("t1")), func(r *rig) {
		r.listings["graf"] = registry.Listing{Summary: "g", Tools: []registry.Tool{tool(f, "q", "query", objSchema)}}
	})
	r.run()
	return r
}

func (r *rig) waitFor(what string, cond func() bool) {
	r.t.Helper()
	eventually(r.t, what, func() error {
		if !cond() {
			return errors.New("not yet")
		}
		return nil
	})
}

func TestTT24_AValidReloadAppliesAndKeepsUnchangedSources(t *testing.T) {
	r := reloadRig(t)
	graf := r.fake("graf")
	before := r.catalog()

	r.write(fmt.Sprintf(reloadDoc, httpTools("t1", "t2")))
	r.waitFor("the new tool is served", func() bool { return strings.Contains(wires(r.catalog().Tools), "cat__t2") })
	r.waitFor("the reload finishes", func() bool { return len(r.lines("config reloaded")) == 1 })
	if got := wires(r.catalog().Tools); got != "list_resources,get_resource,cat__t1,cat__t2" {
		t.Errorf("tools = %s", got)
	}
	if wires(before.Tools) != "list_resources,get_resource,cat__t1" {
		t.Errorf("a catalog fetched before the reload changed: %s", wires(before.Tools))
	}
	if r.fake("graf") != graf || r.built("graf") != 1 || graf.stopped.Load() {
		t.Error("an unchanged source lost its runtime")
	}
	if r.built("cat") != 2 {
		t.Errorf("cat was built %d times, want once more for its change", r.built("cat"))
	}
	if v, _ := r.metric("kaddie_tools_config_reloads_total", "outcome", registry.ReloadApplied); v != 1 {
		t.Errorf("reloads_total{applied} = %v", v)
	}
	if v, _ := r.metric("kaddie_tools_config_reload_failed"); v != 0 {
		t.Errorf("reload_failed = %v", v)
	}
	if len(r.lines("config reloaded")) != 1 {
		t.Errorf("config reloaded lines = %v", r.lines("config reloaded"))
	}
	// §6.5 lines again for every source.
	n := 0
	for _, l := range r.lines("source ready") {
		if l["source"] == "graf" {
			n++
		}
	}
	if n != 2 {
		t.Errorf("graf's source line was logged %d times, want at startup and at the reload", n)
	}
}

func TestTT24_AnInvalidReloadKeepsThePreviousConfig(t *testing.T) {
	r := reloadRig(t)
	r.write(fmt.Sprintf(reloadDoc, httpTools("t1", "t2")) + "proposals: { expirySeconds: -1 }\n")
	r.waitFor("the reload is rejected", func() bool { return len(r.lines("config reload rejected: the previous config stays in force")) == 1 })
	l := r.lines("config reload rejected: the previous config stays in force")[0]
	if !strings.Contains(l["error"].(string), "proposals.expirySeconds") {
		t.Errorf("line = %v", l)
	}
	if v, _ := r.metric("kaddie_tools_config_reload_failed"); v != 1 {
		t.Errorf("reload_failed = %v", v)
	}
	if v, _ := r.metric("kaddie_tools_config_reloads_total", "outcome", registry.ReloadRejected); v != 1 {
		t.Errorf("reloads_total{rejected} = %v", v)
	}
	if got := wires(r.catalog().Tools); got != "list_resources,get_resource,cat__t1" {
		t.Errorf("tools = %s, want the previous config's", got)
	}
	if r.built("cat") != 1 || r.built("graf") != 1 {
		t.Error("a rejected reload rebuilt a source")
	}

	r.write("sources: { cat: { type: http } }\n")
	r.waitFor("a second rejection", func() bool {
		v, _ := r.metric("kaddie_tools_config_reloads_total", "outcome", registry.ReloadRejected)
		return v == 2
	})

	r.write(fmt.Sprintf(reloadDoc, httpTools("t1", "t3")))
	r.waitFor("a valid config loads", func() bool { return strings.Contains(wires(r.catalog().Tools), "cat__t3") })
	r.waitFor("reload_failed clears", func() bool { v, _ := r.metric("kaddie_tools_config_reload_failed"); return v == 0 })
}

func TestReload_ASourceThatBreaksStopsServingAndTheOthersStay(t *testing.T) {
	r := reloadRig(t)
	cat, graf := r.fake("cat"), r.fake("graf")
	r.write(fmt.Sprintf(reloadDoc, "\n      - { name: t1, description: short, request: { path: /t1 } }"))
	r.waitFor("cat goes offline", func() bool { return !strings.Contains(wires(r.catalog().Tools), "cat__t1") })
	if got := fmt.Sprint(r.catalog().Unavailable); got != "[{cat  ConfigInvalid http}]" {
		t.Errorf("unavailable = %s", got)
	}
	if got := wires(r.catalog().Deferred); got != "graf__q" {
		t.Errorf("deferred = %s, want graf's tool still served", got)
	}
	r.waitFor("cat's runtime stops", cat.stopped.Load)
	if r.fake("graf") != graf || r.built("graf") != 1 || graf.stopped.Load() {
		t.Error("graf lost its runtime")
	}
	if l := r.sourceLine("cat"); l == nil || l["reason"] != api.AvailConfigInvalid || !strings.Contains(fmt.Sprint(l["error"]), "sources[0].tools[0].description") {
		t.Errorf("cat's line = %v", l)
	}
	if v, _ := r.metric("kaddie_tools_source_up", "source", "cat"); v != 0 {
		t.Errorf("source_up{cat} = %v", v)
	}
	if v, _ := r.metric("kaddie_tools_tool_available", "source", "cat", "tool", "cat.t1"); v != 0 {
		t.Errorf("tool_available{cat.t1} = %v", v)
	}
	if v, _ := r.metric("kaddie_tools_config_reload_failed"); v != 0 {
		t.Errorf("reload_failed = %v: a source error is not a rejected reload", v)
	}
	if v, _ := r.metric("kaddie_tools_config_reloads_total", "outcome", registry.ReloadApplied); v != 1 {
		t.Errorf("reloads_total{applied} = %v", v)
	}

	r.write(fmt.Sprintf(reloadDoc, httpTools("t1")))
	r.waitFor("cat is back", func() bool { return strings.Contains(wires(r.catalog().Tools), "cat__t1") })
	if len(r.catalog().Unavailable) != 0 {
		t.Errorf("unavailable = %v", r.catalog().Unavailable)
	}
}

func TestReload_RemovedSourcesStopAndLeaveNoSeries(t *testing.T) {
	r := reloadRig(t)
	graf := r.fake("graf")
	if _, ok := r.metric("kaddie_tools_source_up", "source", "graf"); !ok {
		t.Fatal("no source_up{graf}")
	}
	r.write("sources:\n  - { name: cat, type: http, url: \"https://cat.example\", tools: [] }\n")
	r.waitFor("graf is gone", func() bool { return len(r.catalog().Deferred) == 0 })
	r.waitFor("graf's runtime stops", graf.stopped.Load)
	if _, ok := r.metric("kaddie_tools_source_up", "source", "graf"); ok {
		t.Error("source_up{graf} outlives the source")
	}
	if _, ok := r.metric("kaddie_tools_tool_available", "source", "graf", "tool", "graf.q"); ok {
		t.Error("tool_available{graf.q} outlives the source")
	}
	if _, ok := r.metric("kaddie_tools_tool_available", "source", "cat", "tool", "cat.t1"); ok {
		t.Error("tool_available{cat.t1} outlives the tool")
	}
}

// A config file that can't be read is rejected once per distinct error,
// not on every poll.
func TestReload_AnUnreadableFileIsRejectedOnce(t *testing.T) {
	r := reloadRig(t)
	rejected := func() float64 {
		v, _ := r.metric("kaddie_tools_config_reloads_total", "outcome", registry.ReloadRejected)
		return v
	}
	if err := os.Remove(r.path); err != nil {
		t.Fatal(err)
	}
	r.waitFor("the missing file is rejected", func() bool { return rejected() == 1 })
	time.Sleep(10 * pollInterval)
	if v := rejected(); v != 1 {
		t.Errorf("reloads_total{rejected} = %v after ten polls of the same missing file, want 1", v)
	}
	if n := len(r.lines("config reload rejected: the previous config stays in force")); n != 1 {
		t.Errorf("%d rejection lines, want 1", n)
	}
	r.write(fmt.Sprintf(reloadDoc, httpTools("t1", "t3")))
	r.waitFor("the file loads again", func() bool { return strings.Contains(wires(r.catalog().Tools), "cat__t3") })
	if err := os.Remove(r.path); err != nil {
		t.Fatal(err)
	}
	r.waitFor("a second loss is rejected again", func() bool { return rejected() == 2 })
}
