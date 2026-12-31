package mcp_test

import (
	"bytes"
	"context"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"slices"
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
	"github.com/kaddieorg/kaddie/pkg/tools/mcp"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
	mock "github.com/kaddieorg/kaddie/test/mocks/mcp"
)

// rig is one mcp source, grafana, served by the mock MCP server over TLS,
// inside a real registry, as kaddie-tools runs it.
type rig struct {
	t    *testing.T
	mock *mock.Server
	srv  *httptest.Server
	reg  *registry.Registry
	logs *syncBuffer
	prom *prometheus.Registry
	dir  string
	mu   sync.Mutex
	// stop ends the registry and waits for it.
	stop func()
	// isDown makes the server close every connection without an answer;
	// refusedAt are the times it did.
	isDown    bool
	refusedAt []time.Time
}

type options struct {
	// source is YAML added to the source entry, indented four spaces.
	source                         string
	relist, backoffMin, backoffMax time.Duration
	listChangedGap                 time.Duration
	files                          map[string]string
	down                           bool
	// handler, when set, answers in place of the mock.
	handler http.Handler
	// oauth gives the source auth type oauth2 against the mock's token
	// endpoint.
	oauth bool
}

func newRig(t *testing.T, cfg mock.Config, edit ...func(*options)) *rig {
	t.Helper()
	o := options{relist: time.Hour, backoffMin: 20 * time.Millisecond, backoffMax: 80 * time.Millisecond}
	for _, e := range edit {
		e(&o)
	}
	r := &rig{t: t, mock: mock.New(cfg), logs: &syncBuffer{}, prom: prometheus.NewRegistry(), dir: mountRoot(t), isDown: o.down}
	handler := r.mock.Handler()
	if o.handler != nil {
		handler = o.handler
	}
	r.srv = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		r.mu.Lock()
		down := r.isDown
		if down {
			r.refusedAt = append(r.refusedAt, time.Now())
		}
		r.mu.Unlock()
		if down {
			conn, _, err := http.NewResponseController(w).Hijack()
			if err == nil {
				_ = conn.Close()
			}
			return
		}
		handler.ServeHTTP(w, req)
	}))
	r.srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	r.srv.StartTLS()
	t.Cleanup(r.srv.Close)
	r.write("grafana-ca/ca.crt", string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: r.srv.Certificate().Raw})))
	for name, content := range o.files {
		r.write(name, content)
	}
	doc := fmt.Sprintf(`
sources:
  - name: grafana
    type: mcp
    url: %s/mcp
    tls: { caConfigMap: grafana-ca }
%s`, r.srv.URL, o.source)
	if o.oauth {
		doc += fmt.Sprintf(`
    secret: grafana-creds
    auth:
      type: oauth2
      keys: { clientId: clientId, clientSecret: clientSecret }
      oauth2: { tokenUrl: "%s%s" }
`, r.srv.URL, mock.DefaultTokenPath)
	}
	cfgFile, err := config.Parse([]byte(doc))
	if err != nil {
		t.Fatalf("config: %v\n%s", err, doc)
	}
	cfgFile.Sources = slices.DeleteFunc(cfgFile.Sources, func(s config.Source) bool { return s.Type == config.TypeGit })
	m := registry.NewMetrics(prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kaddie_tools_rejected_total"}, []string{"source", "reason"}))
	if err := m.Register(r.prom); err != nil {
		t.Fatal(err)
	}
	r.reg, err = registry.New(registry.Options{
		File:      &config.File{Config: cfgFile},
		Types:     registry.Factories{config.TypeMCP: mcp.NewForTest(mcp.Timing{Relist: o.relist, BackoffMin: o.backoffMin, BackoffMax: o.backoffMax, ListChangedGap: o.listChangedGap})},
		Log:       slog.New(slog.NewJSONHandler(r.logs, nil)),
		Metrics:   m,
		NewClient: func(c egress.Config) (*egress.Client, error) { c.AllowLoopback = true; return egress.New(c) },

		CredentialInterval: 20 * time.Millisecond,
		TokenBackoffMin:    20 * time.Millisecond,
		TokenBackoffMax:    80 * time.Millisecond,
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.reg.Run(ctx) }()
	r.stop = func() { cancel(); <-done }
	t.Cleanup(r.stop)
	return r
}

func (r *rig) write(name, content string) {
	r.t.Helper()
	p := filepath.Join(r.dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		r.t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) setDown(down bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.isDown = down
}

func (r *rig) refusals() []time.Time {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]time.Time(nil), r.refusedAt...)
}

func (r *rig) catalog() api.Catalog { return r.reg.Store().Current().API() }

// await waits until the catalog satisfies cond.
func (r *rig) await(what string, cond func(api.Catalog) error) api.Catalog {
	r.t.Helper()
	var c api.Catalog
	eventually(r.t, what, func() error {
		c = r.catalog()
		return cond(c)
	})
	return c
}

// listed waits for the source's first good list.
func (r *rig) listed() api.Catalog {
	r.t.Helper()
	return r.await("the source lists", func(c api.Catalog) error {
		if len(c.Sources) == 0 {
			return fmt.Errorf("no source summary yet; unavailable %+v", c.Unavailable)
		}
		return nil
	})
}

// call runs a tool as the server does: the arguments validated against the
// catalog's schema, then the handler.
func (r *rig) call(ctx context.Context, wire, args string) (catalog.Result, error) {
	r.t.Helper()
	e, err := r.reg.Store().Resolve(wire)
	if err != nil {
		return catalog.Result{}, err
	}
	if err := e.Schema.Validate(json.RawMessage(args), 0); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, err.Error())
	}
	return e.Handle(ctx, catalog.Call{Session: "s", Run: "r", Args: json.RawMessage(args)})
}

func (r *rig) mustCall(wire, args string) catalog.Result {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	res, err := r.call(ctx, wire, args)
	if err != nil {
		r.t.Fatalf("%s(%s): %v", wire, args, err)
	}
	return res
}

// rpc are the recorded POSTs of one JSON-RPC method.
func (r *rig) rpc(method string) []mock.Request {
	var out []mock.Request
	for _, q := range r.mock.Requests() {
		if q.RPCMethod == method {
			out = append(out, q)
		}
	}
	return out
}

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

func (r *rig) metric(name string, labels ...string) float64 {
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
					return m.Gauge.GetValue()
				}
				return m.Counter.GetValue()
			}
		}
	}
	return 0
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
		time.Sleep(5 * time.Millisecond)
	}
}

func reasonOf(err error) (string, map[string]any) {
	var e *api.Error
	if !errors.As(err, &e) {
		return fmt.Sprint(err), nil
	}
	return e.Reason, e.Details
}

func wires(defs []api.ToolDef) string {
	var out []string
	for _, d := range defs {
		out = append(out, d.WireName)
	}
	return strings.Join(out, ",")
}

func def(c api.Catalog, wire string) (api.ToolDef, bool) {
	for _, d := range c.Deferred {
		if d.WireName == wire {
			return d, true
		}
	}
	return api.ToolDef{}, false
}

func unavailable(c api.Catalog) string { return fmt.Sprint(c.Unavailable) }

// tool is a mock tool with a one-string-parameter schema.
func tool(name, desc string, res mock.Result) mock.Tool {
	return mock.Tool{Name: name, Description: desc, Result: res,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string","maxLength":100}}}`)}
}

func grafana(tools ...mock.Tool) mock.Config {
	return mock.Config{
		ServerInfo:   mock.ServerInfo{Name: "mcp-grafana", Title: "Grafana", Version: "0.7.0"},
		Instructions: "Grafana dashboards, Prometheus and Loki queries.\nUse search_dashboards first.",
		Tools:        tools,
	}
}

// raw is an MCP server written out by hand, for answers the mock never
// gives: it answers initialize and accepts notifications. list answers the
// nth tools/list (from 1). stream, when set, writes the GET stream, which
// is then held open; without it GET is 405. hangReplies holds every answer
// the client sends to a server request until the client gives up.
type raw struct {
	lists       atomic.Int64
	list        func(n int64, id json.RawMessage, w http.ResponseWriter)
	stream      func(w io.Writer)
	hangReplies bool
}

func (s *raw) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	if req.Method == http.MethodGet && s.stream != nil {
		w.Header().Set("Content-Type", "text/event-stream")
		s.stream(w)
		http.NewResponseController(w).Flush()
		<-req.Context().Done()
		return
	}
	if req.Method != http.MethodPost {
		w.WriteHeader(http.StatusMethodNotAllowed)
		return
	}
	var q struct {
		ID     json.RawMessage `json:"id"`
		Method string          `json:"method"`
	}
	b, _ := io.ReadAll(req.Body)
	_ = json.Unmarshal(b, &q)
	switch q.Method {
	case "initialize":
		w.Header().Set("Content-Type", "application/json")
		w.Header().Set("Mcp-Session-Id", "s1")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":{"protocolVersion":"2025-06-18","serverInfo":{"name":"raw"},"capabilities":{}}}`, q.ID)
	case "tools/list":
		s.list(s.lists.Add(1), q.ID, w)
	case "":
		if s.hangReplies {
			<-req.Context().Done()
			return
		}
		w.WriteHeader(http.StatusAccepted)
	default:
		w.WriteHeader(http.StatusAccepted)
	}
}

// listJSON answers a tools/list with result, JSON.
func listJSON(w http.ResponseWriter, id json.RawMessage, result string) {
	w.Header().Set("Content-Type", "application/json")
	fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"result":%s}`, id, result)
}
