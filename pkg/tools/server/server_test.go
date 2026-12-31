package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/server"
)

const (
	secret    = "ghp_abcdefghijklmnopqrstuvwxyz0123456789"
	agentTok  = "agent-token"
	sessionID = "ses_01"
	runID     = "run_01"
)

type fakeMode struct {
	mu sync.Mutex
	m  v1alpha1.Mode
}

func (f *fakeMode) Mode(context.Context) (v1alpha1.Mode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.m, nil
}

func (f *fakeMode) set(m v1alpha1.Mode) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.m = m
}

type fakeRedactor struct{ err atomic.Value }

func (f *fakeRedactor) RedactText(_ context.Context, s string) (string, error) {
	if e, _ := f.err.Load().(error); e != nil {
		return "", e
	}
	return strings.ReplaceAll(s, secret, "<redacted:cloud-key:12345678>"), nil
}

type fakeProposals struct {
	by  server.ProposalBy
	id  string
	err error
}

func (f *fakeProposals) List(_ context.Context, by server.ProposalBy, id string) (api.Proposals, error) {
	f.by, f.id = by, id
	return api.Proposals{Items: []api.ProposalView{{Name: "proposal-abc"}}}, f.err
}

type rig struct {
	t       *testing.T
	srv     *server.Server
	ts      *httptest.Server
	mode    *fakeMode
	red     *fakeRedactor
	props   *fakeProposals
	store   *catalog.Store
	metrics *server.Metrics
	repos   func(context.Context) ([]api.Repository, error)
	health  func(context.Context) ([]api.RepositoryHealth, error)
	logs    *bytes.Buffer
}

type syncWriter struct {
	mu sync.Mutex
	b  *bytes.Buffer
}

func (w *syncWriter) Write(p []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.b.Write(p)
}

func def(name string) api.ToolDef {
	return api.ToolDef{
		WireName: name, Description: name,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"text":{"type":"string","maxLength":2000},"n":{"type":"integer","maximum":1000000}}}`),
	}
}

func tools(release <-chan struct{}) []catalog.Builtin {
	text := func(c catalog.Call) string {
		var a struct{ Text string }
		_ = json.Unmarshal(c.Args, &a)
		return a.Text
	}
	return []catalog.Builtin{
		{Def: def("echo"), Handle: func(_ context.Context, c catalog.Call) (catalog.Result, error) {
			return catalog.Result{ContentType: "text/plain", Content: text(c) + "|" + c.Session + "|" + c.Run,
				Attribution: api.Attribution{Namespaces: []string{"payments"}, Objects: []session.ObjectRef{{Kind: "Pod", Namespace: "payments", Name: "a"}}}}, nil
		}},
		{Def: def("big"), Handle: func(_ context.Context, c catalog.Call) (catalog.Result, error) {
			var a struct{ N int }
			_ = json.Unmarshal(c.Args, &a)
			return catalog.Result{ContentType: "text/plain", Content: strings.Repeat("é", a.N)}, nil
		}},
		{Def: def("created"), Handle: func(_ context.Context, c catalog.Call) (catalog.Result, error) {
			var a struct{ N int }
			_ = json.Unmarshal(c.Args, &a)
			return catalog.Result{ContentType: api.ContentTypeProposalCreated, Content: strings.Repeat("é", a.N)}, nil
		}},
		{Def: api.ToolDef{WireName: "ext__created", Kind: api.KindExternal, Source: "ext", Description: "ext",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"n":{"type":"integer","maximum":1000000}}}`)},
			Handle: func(_ context.Context, c catalog.Call) (catalog.Result, error) {
				var a struct{ N int }
				_ = json.Unmarshal(c.Args, &a)
				return catalog.Result{ContentType: api.ContentTypeProposalCreated, Content: strings.Repeat("é", a.N)}, nil
			}},
		{Def: api.ToolDef{WireName: "large", Kind: api.KindBuiltin, Description: "large",
			InputSchema: json.RawMessage(`{"type":"object","properties":{"s":{"type":"string"}}}`)},
			MaxArgumentBytes: 64 << 10,
			Handle: func(_ context.Context, c catalog.Call) (catalog.Result, error) {
				return catalog.Result{ContentType: "text/plain", Content: strconv.Itoa(len(c.Args))}, nil
			}},
		{Def: def("fails"), Handle: func(_ context.Context, c catalog.Call) (catalog.Result, error) {
			return catalog.Result{}, api.NewError(api.ReasonNotFound, `configmaps "`+text(c)+`" not found`)
		}},
		{Def: def("forbids"), Handle: func(_ context.Context, c catalog.Call) (catalog.Result, error) {
			e := api.NewError(api.ReasonForbidden, "no")
			e.Resource = text(c)
			return catalog.Result{}, e
		}},
		{Def: def("breaks"), Handle: func(_ context.Context, c catalog.Call) (catalog.Result, error) {
			return catalog.Result{}, errors.New("connection to etcd at " + text(c) + " refused")
		}},
		{Def: def("redaction_failed"), Handle: func(context.Context, catalog.Call) (catalog.Result, error) {
			return catalog.Result{}, redact.ErrRedactionFailed
		}},
		{Def: def("panics"), Handle: func(context.Context, catalog.Call) (catalog.Result, error) { panic("boom " + secret) }},
		{Def: def("slow"), Handle: func(ctx context.Context, _ catalog.Call) (catalog.Result, error) {
			select {
			case <-ctx.Done():
				return catalog.Result{}, ctx.Err()
			case <-release:
				return catalog.Result{Content: "late"}, nil
			}
		}},
	}
}

func newRig(t *testing.T, limits server.Limits) *rig {
	t.Helper()
	r := &rig{t: t, mode: &fakeMode{m: v1alpha1.ModeEnabled}, red: &fakeRedactor{}, props: &fakeProposals{}, metrics: server.NewMetrics(), logs: &bytes.Buffer{}}
	cat, err := catalog.New(tools(nil), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.store = catalog.NewStore(cat)
	reviewer := &authn.FakeTokenReviewer{Tokens: map[string]authn.TokenStatus{
		agentTok:     {Authenticated: true, Username: authn.AgentUsername, Audiences: []string{authn.ToolsAudience}},
		"sessions":   {Authenticated: true, Username: authn.AgentUsername, Audiences: []string{authn.Audience}},
		"default":    {Authenticated: true, Username: authn.AgentUsername, Audiences: []string{"https://kubernetes.default.svc"}},
		"other-sa":   {Authenticated: true, Username: "system:serviceaccount:kaddie-system:kaddie-tools", Audiences: []string{authn.ToolsAudience}},
		"ui-tools":   {Authenticated: true, Username: authn.UIUsername, Audiences: []string{authn.ToolsAudience}},
		"agent-both": {Authenticated: true, Username: authn.AgentUsername, Audiences: []string{authn.Audience, authn.ToolsAudience}},
	}}
	log := slog.New(slog.NewJSONHandler(&syncWriter{b: r.logs}, nil))
	r.srv = server.New(server.Config{
		Authn:    authn.NewAuthenticator(authn.AuthenticatorConfig{Reviewer: reviewer, Audience: authn.ToolsAudience, Log: log}),
		Catalog:  r.store,
		Mode:     r.mode,
		Redactor: r.red, Proposals: r.props, Limits: limits, Repositories: func(ctx context.Context) ([]api.Repository, error) {
			if r.repos == nil {
				return nil, nil
			}
			return r.repos(ctx)
		}, RepositoryHealth: func(ctx context.Context) ([]api.RepositoryHealth, error) { return r.health(ctx) },
		GitCredentialsSecret: "kaddie-git-credentials", Metrics: r.metrics, Log: log,
	})
	r.ts = httptest.NewServer(r.srv.Handler())
	t.Cleanup(r.ts.Close)
	return r
}

type reply struct {
	status int
	body   []byte
	header http.Header
}

func (p reply) err(t *testing.T) api.Error {
	t.Helper()
	var eb api.ErrorBody
	if err := json.Unmarshal(p.body, &eb); err != nil || eb.Error.Reason == "" {
		t.Fatalf("not an error body (%d): %s", p.status, p.body)
	}
	return eb.Error
}

func (p reply) result(t *testing.T) api.CallResult {
	t.Helper()
	if p.status != http.StatusOK {
		t.Fatalf("status %d: %s", p.status, p.body)
	}
	var cr api.CallResult
	if err := json.Unmarshal(p.body, &cr); err != nil {
		t.Fatal(err)
	}
	return cr
}

type opts struct {
	token, session, run string
	body                string
	noToken             bool
}

func (r *rig) do(method, path string, o opts) reply {
	r.t.Helper()
	if o.token == "" && !o.noToken {
		o.token = agentTok
	}
	if o.session == "" {
		o.session = sessionID
	}
	if o.run == "" {
		o.run = runID
	}
	req, _ := http.NewRequest(method, r.ts.URL+path, strings.NewReader(o.body))
	if o.token != "" {
		req.Header.Set("Authorization", "Bearer "+o.token)
	}
	if o.session != "-" {
		req.Header.Set(api.HeaderSession, o.session)
	}
	if o.run != "-" {
		req.Header.Set(api.HeaderRun, o.run)
	}
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return reply{res.StatusCode, b, res.Header}
}

func (r *rig) call(tool string, args string, o opts) reply {
	r.t.Helper()
	o.body = `{"arguments":` + args + `}`
	return r.do("POST", api.PathCallPrefix+tool+api.PathCallSuffix, o)
}

func TestTT10_TokensAndIDs(t *testing.T) {
	r := newRig(t, server.Limits{})
	routes := []struct {
		name, method, path string
	}{
		{"catalog", "GET", api.PathCatalog},
		{"mode", "GET", api.PathMode},
		{"proposals", "GET", api.PathProposals + "?session=ses_01"},
		{"call", "POST", api.PathCallPrefix + "echo" + api.PathCallSuffix},
	}
	for _, rt := range routes {
		for name, tok := range map[string]string{
			"default audience":         "default",
			"kaddie-sessions audience": "sessions",
			"another ServiceAccount":   "other-sa",
			"kaddie-ui":                "ui-tools",
			"unknown token":            "garbage",
		} {
			p := r.do(rt.method, rt.path, opts{token: tok, body: `{"arguments":{}}`})
			if p.status != http.StatusUnauthorized || p.err(t).Reason != api.ReasonUnauthenticated {
				t.Errorf("%s with %s: %d %s", rt.name, name, p.status, p.body)
			}
		}
		if p := r.do(rt.method, rt.path, opts{noToken: true, body: `{"arguments":{}}`}); p.status != http.StatusUnauthorized {
			t.Errorf("%s without a token: %d", rt.name, p.status)
		}
		for _, o := range []opts{{session: "-"}, {run: "-"}, {session: "bad id with spaces"}} {
			o.body = `{"arguments":{}}`
			p := r.do(rt.method, rt.path, o)
			if p.status != http.StatusBadRequest || p.err(t).Reason != api.ReasonMissingIDs {
				t.Errorf("%s with IDs %+v: %d %s", rt.name, o, p.status, p.body)
			}
		}
	}
	if p := r.call("echo", `{"text":"x"}`, opts{token: "agent-both"}); p.status != http.StatusOK {
		t.Errorf("a token for both audiences: %d %s", p.status, p.body)
	}
}

func TestUIRoutes_AnswerOnlyKaddieUIAndAlsoWhileHalted(t *testing.T) {
	r := newRig(t, server.Limits{})
	row := api.RepositoryHealth{Name: "infra", URL: "https://git.example.com/infra.git", TargetBranch: "main", Credential: true, TipReadable: true, TipSHA: "abc"}
	r.health = func(context.Context) ([]api.RepositoryHealth, error) { return []api.RepositoryHealth{row}, nil }
	asUI := opts{token: "ui-tools", session: "-", run: "-"}
	for _, mode := range []v1alpha1.Mode{v1alpha1.ModeEnabled, v1alpha1.ModeHalted} {
		r.mode.set(mode)
		for _, path := range []string{api.PathUICatalog, api.PathUIRepositories} {
			for _, tok := range []string{agentTok, "sessions", "default", "other-sa", "garbage"} {
				if p := r.do("GET", path, opts{token: tok}); p.status != http.StatusUnauthorized || p.err(t).Reason != api.ReasonUnauthenticated {
					t.Errorf("%s: %s with token %s: %d %s", mode, path, tok, p.status, p.body)
				}
			}
		}
		var cat api.Catalog
		if p := r.do("GET", api.PathUICatalog, asUI); p.status != http.StatusOK || json.Unmarshal(p.body, &cat) != nil || len(cat.Tools) == 0 {
			t.Errorf("%s: catalog: %d %s", mode, p.status, p.body)
		}
		var got api.Repositories
		p := r.do("GET", api.PathUIRepositories, asUI)
		if p.status != http.StatusOK || json.Unmarshal(p.body, &got) != nil {
			t.Fatalf("%s: repositories: %d %s", mode, p.status, p.body)
		}
		if got.CredentialsSecret != "kaddie-git-credentials" || time.Since(got.ReadAt).Abs() > time.Minute || !slices.Equal(got.Repositories, []api.RepositoryHealth{row}) {
			t.Errorf("%s: repositories = %+v", mode, got)
		}
	}

	r.health = func(context.Context) ([]api.RepositoryHealth, error) {
		return nil, errors.New("connection to etcd refused")
	}
	if p := r.do("GET", api.PathUIRepositories, asUI); p.status/100 != 5 || strings.Contains(string(p.body), "etcd") {
		t.Errorf("SREConfig can't be read: %d %s", p.status, p.body)
	}
}

func TestCallPassesIDsFromHeadersAndAttribution(t *testing.T) {
	r := newRig(t, server.Limits{})
	cr := r.call("echo", `{"text":"hi"}`, opts{session: "ses_hdr", run: "run_hdr"}).result(t)
	if cr.Content != "hi|ses_hdr|run_hdr" || cr.Tool != "echo" || cr.Source != "" || cr.ContentType != "text/plain" || cr.Truncated || cr.OmittedBytes != 0 {
		t.Errorf("result = %+v", cr)
	}
	if len(cr.Namespaces) != 1 || cr.Namespaces[0] != "payments" || cr.ClusterWide || len(cr.Objects) != 1 {
		t.Errorf("attribution = %+v", cr.Attribution)
	}
}

func TestTT1_CatalogEndpoint(t *testing.T) {
	r := newRig(t, server.Limits{})
	p := r.do("GET", api.PathCatalog, opts{})
	if p.status != 200 {
		t.Fatalf("catalog: %d %s", p.status, p.body)
	}
	var c api.Catalog
	if err := json.Unmarshal(p.body, &c); err != nil {
		t.Fatal(err)
	}
	if len(c.Tools) != 11 || c.Tools[0].WireName != "echo" {
		t.Errorf("%d tools", len(c.Tools))
	}
	for _, key := range []string{`"deferred":[]`, `"sources":[]`, `"unavailable":[]`, `"repositories":[]`} {
		if !strings.Contains(string(p.body), key) {
			t.Errorf("catalog body lacks %s: %s", key, p.body)
		}
	}
	if strings.Contains(strings.ToLower(string(p.body)), "hash") {
		t.Errorf("catalog body carries a hash: %s", p.body)
	}
}

func TestCatalogCarriesTheRepositoriesRegisteredAtEachRequest(t *testing.T) {
	r := newRig(t, server.Limits{})
	for _, want := range [][]api.Repository{
		{{Name: "infra", TargetBranch: "main", DeployPaths: []api.DeployPath{{Name: "api", Path: "charts/api"}}}},
		{{Name: "infra", TargetBranch: "main", DeployPaths: []api.DeployPath{}}, {Name: "web", TargetBranch: "prod", DeployPaths: []api.DeployPath{}}},
	} {
		r.repos = func(context.Context) ([]api.Repository, error) { return want, nil }
		p := r.do("GET", api.PathCatalog, opts{})
		var c api.Catalog
		if err := json.Unmarshal(p.body, &c); err != nil || p.status != 200 {
			t.Fatalf("catalog: %d %s: %v", p.status, p.body, err)
		}
		if !reflect.DeepEqual(c.Repositories, want) || len(c.Tools) != 11 {
			t.Errorf("repositories = %+v with %d tools, want %+v with 11", c.Repositories, len(c.Tools), want)
		}
	}
}

func TestCatalogIsRefusedWhenTheRepositoriesCannotBeListed(t *testing.T) {
	for _, tc := range []struct {
		err       error
		reason    string
		retryable bool
	}{
		{errors.New("dial " + secret), api.ReasonSourceUnavailable, true},
		{redact.ErrRedactionFailed, api.ReasonRedactionFailed, false},
	} {
		r := newRig(t, server.Limits{})
		r.repos = func(context.Context) ([]api.Repository, error) { return nil, tc.err }
		p := r.do("GET", api.PathCatalog, opts{})
		if e := p.err(t); e.Reason != tc.reason || e.Retryable != tc.retryable {
			t.Errorf("%v: %+v, want %s", tc.err, e, tc.reason)
		}
		if strings.Contains(string(p.body)+r.logs.String(), secret) {
			t.Errorf("%s: the secret is in the answer or the log", tc.reason)
		}
	}
}

func TestACallIsServedWithTheDefinitionTheReplicaHasNow(t *testing.T) {
	r := newRig(t, server.Limits{})
	changed := tools(nil)
	changed[1].Def.Description = "big, now different"
	changed = changed[:len(changed)-1] // slow is gone
	next, err := catalog.New(changed, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.store.Replace(next)

	for _, tool := range []string{"echo", "big"} {
		if p := r.call(tool, `{"n":1,"text":"x"}`, opts{}); p.status != 200 {
			t.Errorf("%s: %d %s", tool, p.status, p.body)
		}
	}
	if p := r.call("slow", `{}`, opts{}); p.status != http.StatusNotFound || p.err(t).Reason != api.ReasonUnknownTool {
		t.Errorf("a removed tool: %d %s", p.status, p.body)
	}
}

func TestCallRefusals(t *testing.T) {
	r := newRig(t, server.Limits{})
	tests := []struct {
		name   string
		do     func() reply
		status int
		reason string
	}{
		{"unknown tool", func() reply { return r.call("nope", `{}`, opts{}) }, 404, api.ReasonUnknownTool},
		{"no :call suffix", func() reply {
			return r.do("POST", api.PathCallPrefix+"echo", opts{body: `{"arguments":{}}`})
		}, 404, api.ReasonUnknownTool},
		{"body is not the call shape", func() reply {
			return r.do("POST", api.PathCallPrefix+"echo"+api.PathCallSuffix, opts{body: `{"args":{}}`})
		}, 400, api.ReasonInvalidArguments},
		{"body is not JSON", func() reply {
			return r.do("POST", api.PathCallPrefix+"echo"+api.PathCallSuffix, opts{body: `nope`})
		}, 400, api.ReasonInvalidArguments},
		{"body over 512 KiB", func() reply {
			return r.do("POST", api.PathCallPrefix+"echo"+api.PathCallSuffix, opts{body: `{"arguments":{"text":"` + strings.Repeat("a", api.MaxRequestBytes) + `"}}`})
		}, 400, api.ReasonInvalidArguments},
		{"unknown route", func() reply { return r.do("GET", "/v1/nothing", opts{}) }, 404, api.ReasonUnknownTool},
	}
	for _, tt := range tests {
		p := tt.do()
		if p.status != tt.status || p.err(t).Reason != tt.reason {
			t.Errorf("%s: %d %s", tt.name, p.status, p.body)
		}
	}
}

func TestTT23_ArgumentsAreValidatedBeforeAnyToolRuns(t *testing.T) {
	r := newRig(t, server.Limits{})
	for name, args := range map[string]string{
		"over maxLength":     `{"text":"` + strings.Repeat("a", 2001) + `"}`,
		"wrong type":         `{"n":"x"}`,
		"unknown property":   `{"zzz":1}`,
		"over 16 KiB":        `{"text":"` + strings.Repeat("a", 17000) + `"}`,
		"control character":  `{"text":"a\u0001b"}`,
		"not an object":      `[1]`,
		"nested over 8 deep": `{"text":"x","n":{"a":{"a":{"a":{"a":{"a":{"a":{"a":{"a":1}}}}}}}}}`,
	} {
		p := r.call("echo", args, opts{})
		e := p.err(t)
		if p.status != 400 || e.Reason != api.ReasonInvalidArguments || e.Retryable {
			t.Errorf("%s: %d %s", name, p.status, p.body)
		}
	}
	e := r.call("echo", `{"text":"`+strings.Repeat("a", 2001)+`"}`, opts{}).err(t)
	if !strings.Contains(e.Message, "/text") {
		t.Errorf("message %q does not name the field", e.Message)
	}
	if got := testutil.ToFloat64(r.metrics.Rejected.WithLabelValues("", api.ReasonInvalidArguments)); got < 7 {
		t.Errorf("rejected_total{InvalidArguments} = %v", got)
	}
}

func TestTruncationMarkerAndUTF8Boundary(t *testing.T) {
	const max = 1000
	r := newRig(t, server.Limits{MaxResultBytes: max})
	cr := r.call("big", `{"n":5000}`, opts{}).result(t) // 10000 bytes of é
	if !cr.Truncated || len(cr.Content) > max {
		t.Fatalf("truncated=%v len=%d", cr.Truncated, len(cr.Content))
	}
	i := strings.LastIndex(cr.Content, "\n[kaddie-tools: result truncated, ")
	if i < 0 {
		t.Fatalf("no marker line: %q", cr.Content[len(cr.Content)-200:])
	}
	kept, marker := cr.Content[:i], cr.Content[i+1:]
	if strings.ContainsRune(kept, '�') || len(kept)%2 != 0 {
		t.Errorf("the cut is not on a character boundary (len %d)", len(kept))
	}
	want := "[kaddie-tools: result truncated, " + itoa(cr.OmittedBytes) + " of 10000 bytes omitted. Narrow the query (shorter range, more filters, a limit) to see the rest.]"
	if marker != want {
		t.Errorf("marker = %q\nwant     %q", marker, want)
	}
	if cr.OmittedBytes != 10000-len(kept) {
		t.Errorf("omittedBytes %d, kept %d", cr.OmittedBytes, len(kept))
	}
	if got := testutil.ToFloat64(r.metrics.Truncated.WithLabelValues("", "big")); got != 1 {
		t.Errorf("results_truncated_total = %v", got)
	}
	small := r.call("big", `{"n":10}`, opts{}).result(t)
	if small.Truncated || small.OmittedBytes != 0 || len(small.Content) != 20 {
		t.Errorf("a result under the cap was touched: %+v", small)
	}
}

func itoa(n int) string { b, _ := json.Marshal(n); return string(b) }

func TestTT21_ARaisedMaxResultBytesIsNotCutAgain(t *testing.T) {
	r := newRig(t, server.Limits{MaxResultBytes: 131072})
	cr := r.call("big", `{"n":60000}`, opts{}).result(t) // 120000 bytes
	if cr.Truncated || len(cr.Content) != 120000 {
		t.Errorf("truncated=%v len=%d", cr.Truncated, len(cr.Content))
	}
}

func TestErrorTextsAreRedactedAndFailClosed(t *testing.T) {
	r := newRig(t, server.Limits{})
	p := r.call("fails", `{"text":"`+secret+`"}`, opts{})
	e := p.err(t)
	if p.status != 404 || e.Reason != api.ReasonNotFound || strings.Contains(string(p.body), secret) || !strings.Contains(e.Message, "<redacted:cloud-key:12345678>") {
		t.Errorf("a NotFound that echoes a secret: %d %s", p.status, p.body)
	}
	if p := r.call("echo", `{"text":"`+strings.Repeat("a", 2001)+secret+`"}`, opts{}); strings.Contains(string(p.body), secret) {
		t.Errorf("a validation message echoed a secret: %s", p.body)
	}

	r.red.err.Store(errors.New("redactor down"))
	p = r.call("fails", `{"text":"`+secret+`"}`, opts{})
	e = p.err(t)
	if p.status != 500 || e.Reason != api.ReasonRedactionFailed || strings.Contains(string(p.body), secret) || strings.Contains(string(p.body), "configmaps") {
		t.Errorf("redaction down: %d %s", p.status, p.body)
	}
	if testutil.ToFloat64(r.metrics.PayloadsDropped) < 1 {
		t.Error("payloads_dropped_total not counted")
	}
}

func TestRedactionFailedFromATool(t *testing.T) {
	r := newRig(t, server.Limits{})
	p := r.call("redaction_failed", `{}`, opts{})
	if p.status != 500 || p.err(t).Reason != api.ReasonRedactionFailed {
		t.Errorf("%d %s", p.status, p.body)
	}
}

func TestInternalErrorsNameNothingAndLogRedacted(t *testing.T) {
	r := newRig(t, server.Limits{})
	p := r.call("breaks", `{"text":"`+secret+`"}`, opts{})
	e := p.err(t)
	if p.status != 500 || e.Reason != api.ReasonInternal || e.Message != "internal error" || strings.Contains(string(p.body), secret) {
		t.Errorf("%d %s", p.status, p.body)
	}
	if strings.Contains(r.logs.String(), secret) || !strings.Contains(r.logs.String(), "connection to etcd") {
		t.Errorf("the log of an internal error: %s", r.logs.String())
	}
}

func TestPanicIsAnInternalError(t *testing.T) {
	r := newRig(t, server.Limits{})
	p := r.call("panics", `{}`, opts{})
	if p.status != 500 || p.err(t).Reason != api.ReasonInternal || strings.Contains(string(p.body), secret) {
		t.Errorf("%d %s", p.status, p.body)
	}
	if strings.Contains(r.logs.String(), secret) {
		t.Error("a panic value reached the log")
	}
}

func TestTimeoutIsRetryable(t *testing.T) {
	r := newRig(t, server.Limits{Timeout: 50 * time.Millisecond})
	p := r.call("slow", `{}`, opts{})
	e := p.err(t)
	if p.status != http.StatusGatewayTimeout || e.Reason != api.ReasonTimeout || !e.Retryable {
		t.Errorf("%d %s", p.status, p.body)
	}
}

func TestTT11_HaltedRefusesEverythingButModeAndCancelsInFlightCalls(t *testing.T) {
	r := newRig(t, server.Limits{})

	flightDone := make(chan reply, 1)
	go func() { flightDone <- r.call("slow", `{}`, opts{}) }()
	time.Sleep(100 * time.Millisecond)
	r.mode.set(v1alpha1.ModeHalted)
	start := time.Now()

	select {
	case p := <-flightDone:
		e := p.err(t)
		if p.status != http.StatusServiceUnavailable || e.Reason != api.ReasonHalted || e.Retryable {
			t.Errorf("in-flight call: %d %s", p.status, p.body)
		}
		if d := time.Since(start); d > 5*time.Second {
			t.Errorf("cancelled after %v", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("an in-flight call was not cancelled within 5 s of the switch")
	}

	for name, p := range map[string]reply{
		"catalog":   r.do("GET", api.PathCatalog, opts{}),
		"proposals": r.do("GET", api.PathProposals+"?run=run_01", opts{}),
		"call":      r.call("echo", `{"text":"x"}`, opts{}),
	} {
		if p.status != http.StatusServiceUnavailable || p.err(t).Reason != api.ReasonHalted {
			t.Errorf("%s in Halted: %d %s", name, p.status, p.body)
		}
	}
	p := r.do("GET", api.PathMode, opts{})
	var m api.Mode
	if p.status != 200 || json.Unmarshal(p.body, &m) != nil || m.Mode != "Halted" || m.ObservedAt.IsZero() {
		t.Errorf("mode in Halted: %d %s", p.status, p.body)
	}
	if p := r.do("GET", api.PathMode, opts{token: "default"}); p.status != 401 {
		t.Errorf("mode with a bad token in Halted: %d", p.status)
	}

	r.mode.set("")
	if p := r.call("echo", `{}`, opts{}); p.status != http.StatusServiceUnavailable {
		t.Errorf("a missing SREConfig (no mode): %d", p.status)
	}
	if p := r.do("GET", api.PathMode, opts{}); !strings.Contains(string(p.body), `"Halted"`) {
		t.Errorf("mode with no SREConfig: %s", p.body)
	}
}

func TestModeEnabledAndExecutionPausedServe(t *testing.T) {
	r := newRig(t, server.Limits{})
	for _, mode := range []v1alpha1.Mode{v1alpha1.ModeEnabled, v1alpha1.ModeExecutionPaused} {
		r.mode.set(mode)
		if p := r.call("echo", `{"text":"x"}`, opts{}); p.status != 200 {
			t.Errorf("%s: %d %s", mode, p.status, p.body)
		}
		var m api.Mode
		_ = json.Unmarshal(r.do("GET", api.PathMode, opts{}).body, &m)
		if m.Mode != string(mode) {
			t.Errorf("mode = %q, want %q", m.Mode, mode)
		}
	}
}

func TestProposalsRoute(t *testing.T) {
	r := newRig(t, server.Limits{})
	p := r.do("GET", api.PathProposals+"?session=ses_x", opts{})
	var got api.Proposals
	if p.status != 200 || json.Unmarshal(p.body, &got) != nil || len(got.Items) != 1 || r.props.by != server.BySession || r.props.id != "ses_x" {
		t.Errorf("by session: %d %s (%s %s)", p.status, p.body, r.props.by, r.props.id)
	}
	if p := r.do("GET", api.PathProposals+"?run=run_x", opts{}); p.status != 200 || r.props.by != server.ByRun || r.props.id != "run_x" {
		t.Errorf("by run: %d (%s %s)", p.status, r.props.by, r.props.id)
	}
	for _, q := range []string{"", "?session=a&run=b", "?session=bad%20id"} {
		if p := r.do("GET", api.PathProposals+q, opts{}); p.status != 400 || p.err(t).Reason != api.ReasonInvalidArguments {
			t.Errorf("%q: %d %s", q, p.status, p.body)
		}
	}
	r.props.err = redact.ErrRedactionFailed
	if p := r.do("GET", api.PathProposals+"?run=run_x", opts{}); p.status != 500 || p.err(t).Reason != api.ReasonRedactionFailed {
		t.Errorf("redaction failure: %d %s", p.status, p.body)
	}
}

func TestEveryCallLeavesOneLogLineWithoutArgumentsOrResults(t *testing.T) {
	r := newRig(t, server.Limits{})
	r.call("echo", `{"text":"`+secret+`"}`, opts{})
	var line map[string]any
	for _, l := range strings.Split(strings.TrimSpace(r.logs.String()), "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil && m["msg"] == "tool call" {
			line = m
		}
	}
	if line == nil {
		t.Fatalf("no 'tool call' line in %s", r.logs.String())
	}
	for _, k := range []string{"sessionId", "runId", "source", "tool", "outcome", "reason", "durationMs", "bytes", "truncated", "namespaces", "clusterWide", "argsLength", "argsSha256"} {
		if _, ok := line[k]; !ok {
			t.Errorf("log line lacks %s: %v", k, line)
		}
	}
	if line["sessionId"] != sessionID || line["tool"] != "echo" || line["outcome"] != "Ok" || len(line["argsSha256"].(string)) != 64 {
		t.Errorf("log line = %v", line)
	}
	if strings.Contains(r.logs.String(), secret) {
		t.Error("the arguments reached the log")
	}
	if got := testutil.ToFloat64(r.metrics.Calls.WithLabelValues("", "echo", "Ok")); got != 1 {
		t.Errorf("calls_total = %v", got)
	}
}

func TestHealth(t *testing.T) {
	var ready atomic.Bool
	cat, _ := catalog.New(tools(nil), nil, nil)
	srv := server.New(server.Config{
		Authn:   authn.NewAuthenticator(authn.AuthenticatorConfig{Reviewer: &authn.FakeTokenReviewer{}, Audience: authn.ToolsAudience}),
		Catalog: catalog.NewStore(cat),
		Mode:    &fakeMode{}, Redactor: &fakeRedactor{},
		Ready: func() error {
			if !ready.Load() {
				return errors.New("discovery snapshot not built")
			}
			return nil
		},
	})
	h := srv.Health()
	get := func(path string) *httptest.ResponseRecorder {
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest("GET", path, nil))
		return w
	}
	if w := get("/healthz"); w.Code != 200 {
		t.Errorf("/healthz = %d", w.Code)
	}
	if w := get("/readyz"); w.Code != 503 || !strings.Contains(w.Body.String(), "discovery snapshot") {
		t.Errorf("/readyz before ready = %d %s", w.Code, w.Body)
	}
	ready.Store(true)
	if w := get("/readyz"); w.Code != 200 {
		t.Errorf("/readyz after ready = %d", w.Code)
	}
}

func TestAProposalCreatedResultIsNeverTruncated(t *testing.T) {
	r := newRig(t, server.Limits{MaxResultBytes: 1000})
	cr := r.call("created", `{"n":5000}`, opts{}).result(t)
	if cr.Truncated || cr.OmittedBytes != 0 || len(cr.Content) != 10000 || cr.ContentType != api.ContentTypeProposalCreated {
		t.Errorf("truncated=%v omitted=%d len=%d type=%s", cr.Truncated, cr.OmittedBytes, len(cr.Content), cr.ContentType)
	}
}

func TestABuiltinsOwnArgumentCapReplacesTheConfiguredOne(t *testing.T) {
	r := newRig(t, server.Limits{})
	args := `{"s":"` + strings.Repeat("a", 40<<10) + `"}`
	if cr := r.call("large", args, opts{}).result(t); cr.Content != strconv.Itoa(len(args)) {
		t.Errorf("a 40 KiB call to a tool with a 64 KiB cap: content %q", cr.Content)
	}
	if e := r.call("large", `{"s":"`+strings.Repeat("a", 70<<10)+`"}`, opts{}).err(t); e.Reason != api.ReasonInvalidArguments {
		t.Errorf("a 70 KiB call: got %s, want InvalidArguments", e.Reason)
	}
}

func TestAnExternalToolCannotClaimTheProposalCreatedExemption(t *testing.T) {
	r := newRig(t, server.Limits{MaxResultBytes: 1000})
	cr := r.call("ext__created", `{"n":5000}`, opts{}).result(t)
	if !cr.Truncated || len(cr.Content) > 1000 {
		t.Errorf("an external tool's result with the proposal-created content type was not cut: truncated=%v len=%d", cr.Truncated, len(cr.Content))
	}
}

func TestAForbiddenReadIsCountedByResourceAndTheResourceNeverReachesTheWire(t *testing.T) {
	r := newRig(t, server.Limits{})
	for _, res := range []string{"pods/log", "pods/log", "widgets.example.com", ""} {
		p := r.call("forbids", `{"text":"`+res+`"}`, opts{})
		if p.status != http.StatusForbidden || p.err(t).Reason != api.ReasonForbidden {
			t.Fatalf("%d %s", p.status, p.body)
		}
		if res != "" && strings.Contains(string(p.body), res) {
			t.Errorf("the resource %q is in the response: %s", res, p.body)
		}
	}
	for res, want := range map[string]float64{"pods/log": 2, "widgets.example.com": 1, "unknown": 1} {
		if got := testutil.ToFloat64(r.metrics.ReadsForbidden.WithLabelValues(res)); got != want {
			t.Errorf("kaddie_agent_reads_forbidden_total{resource=%q} = %v, want %v", res, got, want)
		}
	}
}

func TestAnEntrysTimeoutAndMaxResultBytesOverrideTheDefaults(t *testing.T) {
	r := newRig(t, server.Limits{MaxResultBytes: 100000, Timeout: time.Minute})
	hang := func(ctx context.Context, _ catalog.Call) (catalog.Result, error) {
		<-ctx.Done()
		return catalog.Result{}, ctx.Err()
	}
	big := func(context.Context, catalog.Call) (catalog.Result, error) {
		return catalog.Result{ContentType: "text/plain", Content: strings.Repeat("a", 5000)}, nil
	}
	cat, err := catalog.New([]catalog.Builtin{
		{Def: def("hangs"), Handle: hang, Timeout: 100 * time.Millisecond},
		{Def: def("capped"), Handle: big, MaxResultBytes: 1000},
		{Def: def("uncapped"), Handle: big},
	}, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.store.Replace(cat)

	start := time.Now()
	p := r.call("hangs", `{}`, opts{})
	if e := p.err(t); p.status != http.StatusGatewayTimeout || e.Reason != api.ReasonTimeout || !strings.Contains(e.Message, "100ms") {
		t.Errorf("hangs: %d %s", p.status, p.body)
	}
	if d := time.Since(start); d > 5*time.Second {
		t.Errorf("the entry's timeout was not used: %v", d)
	}
	if cr := r.call("capped", `{}`, opts{}).result(t); !cr.Truncated || len(cr.Content) > 1000 {
		t.Errorf("capped: truncated=%v len=%d", cr.Truncated, len(cr.Content))
	}
	if cr := r.call("uncapped", `{}`, opts{}).result(t); cr.Truncated || len(cr.Content) != 5000 {
		t.Errorf("uncapped: truncated=%v len=%d", cr.Truncated, len(cr.Content))
	}
}

func TestSourceErrorsAre502AndHttpStatusKeepsItsCreatorsRetryable(t *testing.T) {
	r := newRig(t, server.Limits{})
	fail := func(reason string, retryable bool) catalog.Handler {
		return func(context.Context, catalog.Call) (catalog.Result, error) {
			e := api.NewError(reason, "m")
			if reason == api.ReasonHTTPStatus {
				e.Retryable = retryable
			}
			return catalog.Result{}, e
		}
	}
	var bs []catalog.Builtin
	cases := map[string]struct {
		reason    string
		retryable bool
	}{
		"redirect": {api.ReasonRedirectRefused, false}, "dest": {api.ReasonDestination, false},
		"toolarge": {api.ReasonResponseTooLarge, false}, "ctype": {api.ReasonUnsupportedContentType, false},
		"auth": {api.ReasonSourceAuthFailed, false}, "toolerr": {api.ReasonToolError, false},
		"http5xx": {api.ReasonHTTPStatus, true}, "http4xx": {api.ReasonHTTPStatus, false},
	}
	for name, c := range cases {
		bs = append(bs, catalog.Builtin{Def: def(name), Handle: fail(c.reason, c.retryable)})
	}
	cat, err := catalog.New(bs, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	r.store.Replace(cat)
	for name, c := range cases {
		p := r.call(name, `{}`, opts{})
		e := p.err(t)
		if p.status != http.StatusBadGateway || e.Reason != c.reason || e.Retryable != c.retryable {
			t.Errorf("%s: %d %s", name, p.status, p.body)
		}
	}
}
