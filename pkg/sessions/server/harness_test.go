package server_test

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	authzv1 "k8s.io/api/authorization/v1"
	"k8s.io/client-go/kubernetes/fake"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal/journaltest"
	"github.com/kaddieorg/kaddie/pkg/sessions/server"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
	"github.com/kaddieorg/kaddie/pkg/sessionstore/drivers/fs"
	"github.com/kaddieorg/kaddie/pkg/sessionstore/grpcstore"
)

const (
	agentToken = "agent-token"
	uiToken    = "ui-token"
)

type env struct {
	t      testing.TB
	clock  *journaltest.Clock
	dir    string
	socket string
	review *authn.FakeTokenReviewer
	access *authn.FakeAccessReviewer

	leaseFail atomic.Bool
	kubeOnce  sync.Once
	control   client.WithWatch
	kube      *fake.Clientset
	cert      tls.Certificate
	pool      *x509.CertPool
}

func newEnv(t testing.TB) *env {
	t.Helper()
	dir, err := os.MkdirTemp("", "ks")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { os.RemoveAll(dir) })
	e := &env{
		t: t, clock: journaltest.NewClock(), dir: dir, socket: filepath.Join(dir, "s.sock"),
		review: &authn.FakeTokenReviewer{Tokens: map[string]authn.TokenStatus{
			agentToken: {Authenticated: true, Username: authn.AgentUsername, Audiences: []string{authn.Audience}},
			uiToken:    {Authenticated: true, Username: authn.UIUsername, Audiences: []string{authn.Audience}},
		}},
		access: &authn.FakeAccessReviewer{Decide: func(authzv1.SubjectAccessReviewSpec) (bool, error) { return true, nil }},
	}
	e.startStore()
	return e
}

func (e *env) startStore() {
	store, err := fs.Open(filepath.Join(e.dir, "data"), fs.Options{})
	if err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	stopped := make(chan error, 1)
	go func() { stopped <- grpcstore.Serve(ctx, e.socket, store, grpcstore.Drain{}) }()
	e.t.Cleanup(func() {
		cancel()
		select {
		case err := <-stopped:
			if err != nil {
				e.t.Errorf("store sidecar: %v", err)
			}
		case <-time.After(10 * time.Second):
			e.t.Error("store sidecar did not stop")
		}
	})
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

func (s *syncBuffer) events() []map[string]any {
	var out []map[string]any
	for _, line := range strings.Split(s.String(), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["audit"] == true {
			out = append(out, m)
		}
	}
	return out
}

type mode struct{ halted atomic.Bool }

func (m *mode) Halted(context.Context) (bool, error) { return m.halted.Load(), nil }

type ids struct{ n atomic.Int64 }

func (g *ids) next(prefix string) string {
	return prefix + "_" + time.Now().Format("150405") + "_" + itoa(g.n.Add(1))
}

func itoa(n int64) string { return strconv.FormatInt(n, 10) }

type instance struct {
	t        testing.TB
	env      *env
	Store    *journaltest.Store
	J        *journal.Journal
	S        *queue.Scheduler
	Srv      *server.Server
	Life     *server.Lifecycle
	Mode     *mode
	HTTP     *httptest.Server
	Logs     *syncBuffer
	Reg      *prometheus.Registry
	Authn    *authn.Metrics
	conflict chan error
	client   *grpcstore.Client

	base string
	http *http.Client
}

type instanceOpts struct {
	appendTimeout time.Duration
	phase         server.Phase
	queue         func(*queue.Config)
}

func (e *env) newInstance(opts ...func(*instanceOpts)) *instance {
	e.t.Helper()
	o := instanceOpts{appendTimeout: 10 * time.Second, phase: server.PhaseServing}
	for _, f := range opts {
		f(&o)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	client, err := grpcstore.Dial(ctx, e.socket)
	if err != nil {
		e.t.Fatalf("dial store: %v", err)
	}
	in := &instance{
		t: e.t, env: e, client: client, Store: journaltest.Wrap(client), Mode: &mode{}, Logs: &syncBuffer{},
		Reg: prometheus.NewRegistry(), Authn: authn.NewMetrics(), conflict: make(chan error, 4),
	}
	in.Life = server.NewLifecycle(o.phase)
	log := slog.New(slog.NewJSONHandler(in.Logs, &slog.HandlerOptions{Level: slog.LevelDebug}))
	in.J = journal.New(journal.Config{
		Store: in.Store, Now: e.clock.Now, AppendTimeout: o.appendTimeout, SummaryInterval: 20 * time.Millisecond,
		Logger: log, Metrics: journal.NewMetrics(),
		OnConflict: func(err error) {
			in.Life.Set(server.PhaseStopped)
			in.conflict <- err
		},
	})
	qcfg := queue.Config{
		MaxAttempts: 3, LeaseSeconds: 60, MaxConcurrentRuns: 8, ClaimMaxWait: 30 * time.Second,
		Now: e.clock.Now, NewID: (&ids{}).next, Mode: in.Mode, Logger: log,
	}
	if o.queue != nil {
		o.queue(&qcfg)
	}
	in.S = queue.New(qcfg, in.J)
	am := server.NewMetrics()
	for _, r := range []interface {
		Register(prometheus.Registerer) error
	}{am, in.Authn} {
		if err := r.Register(in.Reg); err != nil {
			e.t.Fatal(err)
		}
	}
	in.Srv = server.New(server.Config{
		Journal: in.J, Sched: in.S, Mode: in.Mode, Life: in.Life, Metrics: am, Log: log, AuthnMetrics: in.Authn,
		Authn: authn.NewAuthenticator(authn.AuthenticatorConfig{Reviewer: e.review, TTL: time.Minute, Metrics: in.Authn, Log: log, Now: time.Now}),
		Authz: authn.NewAuthorizer(authn.AuthorizerConfig{Reviewer: e.access, TTL: time.Second, Metrics: in.Authn, Log: log}),
	})
	in.HTTP = httptest.NewTLSServer(in.Srv.Handler())
	in.base, in.http = in.HTTP.URL, in.HTTP.Client()
	e.t.Cleanup(func() {
		in.HTTP.Close()
		in.J.Close()
		client.Close()
	})
	return in
}

type resp struct {
	Status int
	Header http.Header
	Body   []byte
}

func (r resp) json(t testing.TB, v any) {
	t.Helper()
	if err := json.Unmarshal(r.Body, v); err != nil {
		t.Fatalf("decode %q: %v", r.Body, err)
	}
}

func (r resp) code(t testing.TB) string {
	t.Helper()
	var e struct {
		Error struct {
			Code      string `json:"code"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	r.json(t, &e)
	return e.Error.Code
}

type req struct {
	method, path string
	token        string
	lease        string
	body         any
	raw          []byte
	headers      map[string]string
}

func (in *instance) do(r req) resp {
	in.t.Helper()
	res, err := in.tryDo(r)
	if err != nil {
		in.t.Fatalf("%s %s: %v", r.method, r.path, err)
	}
	return res
}

func (in *instance) tryDo(r req) (resp, error) {
	var body io.Reader
	switch {
	case r.raw != nil:
		body = bytes.NewReader(r.raw)
	case r.body != nil:
		b, err := json.Marshal(r.body)
		if err != nil {
			return resp{}, err
		}
		body = bytes.NewReader(b)
	}
	hr, err := http.NewRequest(r.method, in.base+r.path, body)
	if err != nil {
		return resp{}, err
	}
	if r.token != "" {
		hr.Header.Set("Authorization", "Bearer "+r.token)
	}
	if r.lease != "" {
		hr.Header.Set(agentwire.LeaseTokenHeader, r.lease)
	}
	for k, v := range r.headers {
		hr.Header.Set(k, v)
	}
	res, err := in.http.Do(hr)
	if err != nil {
		return resp{}, err
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return resp{Status: res.StatusCode, Header: res.Header, Body: b}, nil
}

type claimed struct {
	RunID         string `json:"runId"`
	SessionID     string `json:"sessionId"`
	Attempt       int    `json:"attempt"`
	LeaseToken    string `json:"leaseToken"`
	LeaseSeconds  int    `json:"leaseSeconds"`
	SessionSource string `json:"sessionSource"`
	QueuedBy      string `json:"queuedBy"`
}

func (in *instance) claim(thread string, wait int) (resp, *claimed) {
	in.t.Helper()
	r := in.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: map[string]any{"agentThreadId": thread, "waitSeconds": wait}})
	if r.Status != http.StatusOK {
		return r, nil
	}
	var c claimed
	r.json(in.t, &c)
	return r, &c
}

func (in *instance) startAndClaim(text string) *claimed {
	in.t.Helper()
	if _, err := in.S.StartSession(context.Background(), queue.StartInput{Input: queue.Input{Source: session.SourceHuman, User: "ann", Text: text}}); err != nil {
		in.t.Fatalf("start: %v", err)
	}
	r, c := in.claim("t-"+text, 1)
	if c == nil {
		in.t.Fatalf("claim: %d %s", r.Status, r.Body)
	}
	return c
}

func (in *instance) appendRecords(c *claimed, batch uint64, records ...map[string]any) resp {
	in.t.Helper()
	return in.do(req{method: "POST", path: "/v1/agent/runs/" + c.RunID + "/records", token: agentToken, lease: c.LeaseToken,
		body: map[string]any{"batchSeq": batch, "records": records}})
}

func note(text string) map[string]any {
	return map[string]any{"type": "llm_turn", "data": map[string]any{"text": text}}
}

func (e *env) transcript(sid string) []session.Record {
	e.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	client, err := grpcstore.Dial(ctx, e.socket)
	if err != nil {
		e.t.Fatal(err)
	}
	defer client.Close()
	it, err := client.Read(ctx, sessionstore.SessionID(sid), 0)
	if err != nil {
		e.t.Fatal(err)
	}
	defer it.Close()
	var lines [][]byte
	for it.Next() {
		lines = append(lines, bytes.Clone(it.Line()))
	}
	if err := it.Err(); err != nil {
		e.t.Fatal(err)
	}
	v := session.NewVerifier(sid, 0, "")
	recs := make([]session.Record, 0, len(lines))
	for _, l := range lines {
		r, err := v.Next(l)
		if err != nil {
			e.t.Fatalf("transcript of %s does not verify: %v", sid, err)
		}
		recs = append(recs, r)
	}
	return recs
}

func startInput(text string) queue.StartInput {
	return queue.StartInput{Input: queue.Input{Source: session.SourceHuman, User: "ann", Text: text}}
}

func keys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	return out
}

func (in *instance) probes() http.Handler { return in.Srv.Probes(in.Reg) }

func doProbe(h http.Handler, path string) int {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest("GET", path, nil))
	return rec.Code
}
