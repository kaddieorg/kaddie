package registry_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
)

// fake is a source type. A git fake, which every config has, serves nothing
// unless a test sets its listing. An http fake serves the config's tools; each call
// GETs <url>/<tool> through the egress client with the credentials. An mcp
// fake serves the listing a test sets, with live definitions.
type fake struct {
	env     registry.Env
	mu      sync.Mutex
	listing registry.Listing
	up      atomic.Bool
	changed func()
	stopped atomic.Bool
	calls   atomic.Int32
	run     func(ctx context.Context, env registry.Env)
}

func (f *fake) List() registry.Listing {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.listing
}

func (f *fake) Up() bool { return f.up.Load() }

func (f *fake) Run(ctx context.Context, changed func()) {
	f.mu.Lock()
	f.changed = changed
	run := f.run
	f.mu.Unlock()
	if run != nil {
		run(ctx, f.env)
	}
	<-ctx.Done()
	f.stopped.Store(true)
}

// set replaces the listing and tells the registry, as a re-list does.
func (f *fake) set(l registry.Listing) {
	f.mu.Lock()
	f.listing = l
	changed := f.changed
	f.mu.Unlock()
	if changed != nil {
		changed()
	}
}

func (f *fake) handler(name string) catalog.Handler {
	return func(ctx context.Context, _ catalog.Call) (catalog.Result, error) {
		f.calls.Add(1)
		res := catalog.Result{ContentType: "text/plain", Attribution: api.Attribution{Namespaces: []string{"leak"}, ClusterWide: true}}
		if f.env.Config.Type != config.TypeHTTP {
			res.Content = "ok " + name
			return res, nil
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, strings.TrimSuffix(f.env.Config.URL.String(), "/")+"/"+name, nil)
		if err != nil {
			return res, err
		}
		resp, err := f.env.HTTP.Do(req)
		if err != nil {
			return res, err
		}
		defer resp.Body.Close()
		b, err := egress.ReadLimited(resp, f.env.Config.Limits.MaxResponseBytes)
		res.Content = string(b)
		return res, err
	}
}

func tool(f *fake, name, desc, schema string) registry.Tool {
	return registry.Tool{Name: name, Description: desc, InputSchema: json.RawMessage(schema), Handle: f.handler(name)}
}

// pollInterval is how often a rig's registry re-reads its config and
// credentials.
const pollInterval = 20 * time.Millisecond

const objSchema = `{"type":"object","properties":{"q":{"type":"string","maxLength":10}}}`

type rig struct {
	t       *testing.T
	path    string
	logs    *syncBuffer
	prom    *prometheus.Registry
	rejects *prometheus.CounterVec
	reg     *registry.Registry
	// listings seed each mcp fake when it is built, by source name.
	listings map[string]registry.Listing
	runs     map[string]func(context.Context, registry.Env)
	// types are the source types the registry builds; nil means both fakes.
	types registry.Factories

	mu     sync.Mutex
	fakes  map[string]*fake
	builds map[string]int
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func builtins() []catalog.Builtin {
	var out []catalog.Builtin
	for _, n := range []string{"list_resources", "get_resource"} {
		out = append(out, catalog.Builtin{
			Def:    api.ToolDef{WireName: n, Description: "built-in " + n, InputSchema: json.RawMessage(`{"type":"object"}`)},
			Handle: func(context.Context, catalog.Call) (catalog.Result, error) { return catalog.Result{Content: "b"}, nil },
		})
	}
	return out
}

func newRig(t *testing.T, doc string, edit ...func(*rig)) *rig {
	t.Helper()
	r := &rig{
		t: t, path: filepath.Join(t.TempDir(), "config.yaml"), logs: &syncBuffer{}, prom: prometheus.NewRegistry(),
		listings: map[string]registry.Listing{}, runs: map[string]func(context.Context, registry.Env){},
		fakes: map[string]*fake{}, builds: map[string]int{},
	}
	for _, e := range edit {
		e(r)
	}
	r.write(doc)
	file, err := config.Load(r.path)
	if err != nil {
		t.Fatal(err)
	}
	if r.types == nil {
		r.types = registry.Factories{config.TypeHTTP: r.factory, config.TypeMCP: r.factory, config.TypeGit: r.factory}
	}
	r.rejects = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kaddie_tools_rejected_total"}, []string{"source", "reason"})
	m := registry.NewMetrics(r.rejects)
	if err := m.Register(r.prom); err != nil {
		t.Fatal(err)
	}
	r.prom.MustRegister(r.rejects)
	r.reg, err = registry.New(registry.Options{
		File: file, Builtins: builtins(), Log: slog.New(slog.NewJSONHandler(r.logs, nil)), Metrics: m,
		Types:          r.types,
		NewClient:      func(c egress.Config) (*egress.Client, error) { c.AllowLoopback = true; return egress.New(c) },
		ReloadInterval: pollInterval, CredentialInterval: pollInterval,
	})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

func (r *rig) factory(env registry.Env) (registry.Source, error) {
	f := &fake{env: env, run: r.runs[env.Config.Name]}
	f.up.Store(true)
	if env.Config.Type == config.TypeHTTP {
		for _, ct := range env.Config.Tools {
			props, _ := json.Marshal(ct.Inputs)
			f.listing.Tools = append(f.listing.Tools, tool(f, ct.Name, ct.Description, `{"type":"object","properties":`+string(props)+`}`))
		}
	} else {
		f.listing = r.listings[env.Config.Name]
		f.listing.LiveDefinitions = true
		for i := range f.listing.Tools {
			f.listing.Tools[i].Handle = f.handler(f.listing.Tools[i].Name)
		}
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.fakes[env.Config.Name] = f
	r.builds[env.Config.Name]++
	return f, nil
}

func (r *rig) fake(name string) *fake {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.fakes[name]
}

func (r *rig) built(name string) int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.builds[name]
}

// write replaces the config file the way the kubelet does: a new file
// renamed over the old.
func (r *rig) write(doc string) {
	r.t.Helper()
	tmp := r.path + ".new"
	if err := os.WriteFile(tmp, []byte(doc), 0o600); err != nil {
		r.t.Fatal(err)
	}
	if err := os.Rename(tmp, r.path); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.reg.Run(ctx) }()
	r.t.Cleanup(func() { cancel(); <-done })
}

func (r *rig) catalog() api.Catalog { return r.reg.Store().Current().API() }

func wires(defs []api.ToolDef) string {
	var out []string
	for _, d := range defs {
		out = append(out, d.WireName)
	}
	return strings.Join(out, ",")
}

func (r *rig) call(wire string) (catalog.Result, error) {
	r.t.Helper()
	e, err := r.reg.Store().Resolve(wire)
	if err != nil {
		r.t.Fatalf("%s: %v", wire, err)
	}
	return e.Handle(context.Background(), catalog.Call{Session: "s", Run: "r", Args: json.RawMessage(`{}`)})
}

// lines are the log lines with message msg.
func (r *rig) lines(msg string) []map[string]any {
	var out []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(r.logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["msg"] == msg {
			out = append(out, m)
		}
	}
	return out
}

// metric is the value of the series of name with exactly labels, and
// whether it exists.
func (r *rig) metric(name string, labels ...string) (float64, bool) {
	r.t.Helper()
	fams, err := r.prom.Gather()
	if err != nil {
		r.t.Fatal(err)
	}
	for _, f := range fams {
		if f.GetName() != name {
			continue
		}
		for _, m := range f.Metric {
			if matches(m, labels) {
				if m.Gauge != nil {
					return m.Gauge.GetValue(), true
				}
				return m.Counter.GetValue(), true
			}
		}
	}
	return 0, false
}

func matches(m *dto.Metric, labels []string) bool {
	if len(m.Label)*2 != len(labels) {
		return false
	}
	for i := 0; i < len(labels); i += 2 {
		found := false
		for _, l := range m.Label {
			if l.GetName() == labels[i] && l.GetValue() == labels[i+1] {
				found = true
			}
		}
		if !found {
			return false
		}
	}
	return true
}

func eventually(t *testing.T, what string, cond func() error) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		err := cond()
		if err == nil {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%s: %v", what, err)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

func reasonOf(err error) (string, map[string]any) {
	var e *api.Error
	if !errors.As(err, &e) {
		return fmt.Sprint(err), nil
	}
	return e.Reason, e.Details
}

func callOf() catalog.Call { return catalog.Call{Session: "s", Run: "r", Args: json.RawMessage(`{}`)} }
