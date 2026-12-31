package app_test

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"testing/fstest"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"

	kauthn "github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/ui/app"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
	"github.com/kaddieorg/kaddie/test/mocks/oidc"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

type flaky struct {
	http.Handler
	down atomic.Bool
}

func (f *flaky) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	if f.down.Load() {
		panic(http.ErrAbortHandler)
	}
	f.Handler.ServeHTTP(w, r)
}

func tlsServer(t *testing.T, h http.Handler) (*httptest.Server, *flaky) {
	t.Helper()
	f := &flaky{Handler: h}
	srv := httptest.NewUnstartedServer(f)
	srv.Config.ErrorLog = nil
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv, f
}

func writeCA(t *testing.T, srv *httptest.Server) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "ca.crt")
	pemBytes := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(p, pemBytes, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

type recorded struct {
	Method, Path, Query string
	Header              http.Header
	Body                string
}

type requestLog struct {
	mu   sync.Mutex
	reqs []recorded
}

func (l *requestLog) add(r *http.Request) recorded {
	body, _ := io.ReadAll(io.LimitReader(r.Body, 1<<20))
	l.mu.Lock()
	defer l.mu.Unlock()
	got := recorded{Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Header: r.Header.Clone(), Body: string(body)}
	l.reqs = append(l.reqs, got)
	return got
}

func (l *requestLog) all() []recorded {
	l.mu.Lock()
	defer l.mu.Unlock()
	return append([]recorded(nil), l.reqs...)
}

func (l *requestLog) count() int { return len(l.all()) }

func (l *requestLog) except(skip ...string) []recorded {
	var out []recorded
next:
	for _, r := range l.all() {
		for _, s := range skip {
			if r.Path == s {
				continue next
			}
		}
		out = append(out, r)
	}
	return out
}

const reviewPath = "/apis/authentication.k8s.io/v1/selfsubjectreviews"

type fakeKube struct {
	*httptest.Server
	down  *flaky
	log   *requestLog
	mu    sync.Mutex
	users map[string]kauthn.Identity
	// maySee are the tokens that may get sreconfigs/default.
	maySee map[string]bool
}

func newFakeKube(t *testing.T) *fakeKube {
	t.Helper()
	k := &fakeKube{log: &requestLog{}, users: map[string]kauthn.Identity{}, maySee: map[string]bool{}}
	k.Server, k.down = tlsServer(t, http.HandlerFunc(k.serve))
	return k
}

func (k *fakeKube) register(token string, id kauthn.Identity) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.users[token] = id
}

func (k *fakeKube) revoke(token string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	delete(k.users, token)
}

const accessReviewPath = "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews"

func (k *fakeKube) allowConfig(token string) {
	k.mu.Lock()
	defer k.mu.Unlock()
	k.maySee[token] = true
}

func (k *fakeKube) serve(w http.ResponseWriter, r *http.Request) {
	got := k.log.add(r)
	token := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
	k.mu.Lock()
	id, known := k.users[token]
	maySee := k.maySee[token]
	k.mu.Unlock()
	switch {
	case r.URL.Path == "/version":
		_, _ = w.Write([]byte(`{"major":"1","minor":"28"}`))
	case !known:
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"kind":"Status","code":401,"reason":"Unauthorized"}`))
	case r.URL.Path == reviewPath:
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(map[string]any{"status": map[string]any{"userInfo": map[string]any{
			"username": id.Username, "uid": id.UID, "groups": id.Groups, "extra": id.Extra,
		}}})
	case r.URL.Path == accessReviewPath && strings.Contains(got.Body, "sreconfigs"):
		var review authorizationv1.SelfSubjectAccessReview
		_ = json.Unmarshal([]byte(got.Body), &review)
		a := review.Spec.ResourceAttributes
		review.Status.Allowed = maySee && a != nil && *a == authorizationv1.ResourceAttributes{Verb: "get", Group: "kaddie.org", Resource: "sreconfigs", Name: "default"}
		w.WriteHeader(http.StatusCreated)
		_ = json.NewEncoder(w).Encode(review)
	case strings.HasSuffix(r.URL.Path, "/forbidden"):
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"kind":"Status","code":403,"reason":"Forbidden","details":{"resource":"pods"}}`))
	case strings.HasSuffix(r.URL.Path, "/teapot"):
		w.WriteHeader(http.StatusTeapot)
		_, _ = w.Write([]byte("short and stout"))
	case r.URL.Query().Get("watch") == "true":
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)
		_, _ = w.Write([]byte(`{"type":"ADDED"}` + "\n"))
		fl.Flush()
		select {
		case <-r.Context().Done():
		case <-time.After(5 * time.Second):
		}
		_, _ = w.Write([]byte(`{"type":"MODIFIED"}` + "\n"))
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"ok":true}`))
	}
}

const sessionsUIAudience = "kaddie-sessions"

type fakeSessions struct {
	*httptest.Server
	down         *flaky
	log          *requestLog
	reject       atomic.Bool
	release      chan struct{}
	followClosed chan struct{}
	followOnce   sync.Once
}

func newFakeSessions(t *testing.T) *fakeSessions {
	t.Helper()
	s := &fakeSessions{log: &requestLog{}, release: make(chan struct{}), followClosed: make(chan struct{})}
	s.Server, s.down = tlsServer(t, http.HandlerFunc(s.serve))
	return s
}

func audienceOf(authorization string) string {
	parts := strings.Split(strings.TrimPrefix(authorization, "Bearer "), ".")
	if len(parts) != 3 {
		return ""
	}
	raw, _ := base64.RawURLEncoding.DecodeString(parts[1])
	var c struct {
		Aud string `json:"aud"`
	}
	_ = json.Unmarshal(raw, &c)
	return c.Aud
}

func (s *fakeSessions) serve(w http.ResponseWriter, r *http.Request) {
	if r.URL.Path == "/" {
		http.NotFound(w, r)
		return
	}
	s.log.add(r)
	if s.reject.Load() || audienceOf(r.Header.Get("Authorization")) != sessionsUIAudience {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusUnauthorized)
		_, _ = w.Write([]byte(`{"error":{"code":"Unauthenticated","message":"unauthenticated: wrong_audience"}}`))
		return
	}
	switch {
	case strings.HasSuffix(r.URL.Path, "/follow"):
		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.WriteHeader(http.StatusOK)
		fl := w.(http.Flusher)
		_, _ = w.Write([]byte(": keepalive\n\nid: 1\nevent: record\ndata: {\"seq\":1}\n\n"))
		fl.Flush()
		select {
		case <-s.release:
			_, _ = w.Write([]byte("id: 2\nevent: record\ndata: {\"seq\":2}\n\n"))
			fl.Flush()
			<-r.Context().Done()
		case <-r.Context().Done():
		}
		s.followOnce.Do(func() { close(s.followClosed) })
	case strings.HasSuffix(r.URL.Path, "/visible-to-nobody"):
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusForbidden)
		_, _ = w.Write([]byte(`{"error":{"code":"VisibilityDenied","message":"no","retryable":false}}`))
	default:
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"sessions":[]}`))
	}
}

type fakeTools struct {
	*httptest.Server
	down   *flaky
	log    *requestLog
	status atomic.Int32
}

func newFakeTools(t *testing.T) *fakeTools {
	t.Helper()
	f := &fakeTools{log: &requestLog{}}
	f.Server, f.down = tlsServer(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.log.add(r)
		w.Header().Set("Content-Type", "application/json")
		if s := int(f.status.Load()); s != 0 {
			w.WriteHeader(s)
			_, _ = w.Write([]byte(`{"error":{"reason":"Internal","message":"internal error"}}`))
			return
		}
		_, _ = w.Write([]byte(`{"servedAt":"` + r.URL.Path + `"}`))
	}))
	return f
}

type rig struct {
	t        *testing.T
	Issuer   *oidc.Issuer
	IssuerS  *httptest.Server
	issuerUp *flaky
	Kube     *fakeKube
	Sessions *fakeSessions
	Tools    *fakeTools
	Logs     *syncBuf
	Server   *server.Server
	UI       *httptest.Server
	Metrics  *httptest.Server

	TokenFile      string
	ToolsTokenFile string
	SecretFile     string
	Cfg            *app.Config
}

type rigOpts struct {
	clientErrors  bool
	noEndSession  bool
	secretFile    string
	clientID      *string
	tokenAudience *string
}

func str(s string) *string { return &s }

func newRig(t *testing.T, o rigOpts) *rig {
	t.Helper()
	r := &rig{t: t, Logs: &syncBuf{}, Kube: newFakeKube(t), Sessions: newFakeSessions(t), Tools: newFakeTools(t)}

	r.IssuerS = httptest.NewUnstartedServer(nil)
	r.IssuerS.StartTLS()
	t.Cleanup(r.IssuerS.Close)
	iss, err := oidc.New(r.IssuerS.URL)
	if err != nil {
		t.Fatal(err)
	}
	iss.AddUser(oidc.User{Subject: "alice@example.com", Email: "alice@example.com", Groups: []string{"devs", "sre"}})
	iss.SetOptions(o.noEndSession, "", 0)
	r.Issuer = iss
	r.issuerUp = &flaky{Handler: iss.Handler()}
	r.IssuerS.Config.Handler = r.issuerUp

	dir := t.TempDir()
	r.TokenFile = filepath.Join(dir, "kaddie-sessions")
	aud := sessionsUIAudience
	if o.tokenAudience != nil {
		aud = *o.tokenAudience
	}
	if aud != "" {
		r.WriteSessionsToken(aud, "")
	}
	r.ToolsTokenFile = filepath.Join(dir, "kaddie-tools")
	clientID := "kaddie-ui"
	if o.clientID != nil {
		clientID = *o.clientID
	}
	cfgYAML := fmt.Sprintf(`
oidc:
  issuer: %s
  clientID: %q
  caFile: %s
  clientSecretName: kaddie-ui-oidc
%ssessionsURL: %s
caFile: %s
sessionsTokenFile: %s
toolsURL: %s
toolsTokenFile: %s
clientErrorReporting: %t
`, r.IssuerS.URL, "kaddie-ui", writeCA(t, r.IssuerS), secretLine(o.secretFile), r.Sessions.URL, writeCA(t, r.Sessions.Server), r.TokenFile, r.Tools.URL, r.ToolsTokenFile, o.clientErrors)
	cfgPath := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(cfgYAML), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.LoadConfig(cfgPath)
	if err != nil {
		t.Fatal(err)
	}
	cfg.OIDC.ClientID = clientID
	r.Cfg, r.SecretFile = cfg, o.secretFile

	web := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>spa")}}
	flags := app.Flags{KubeAPIServer: r.Kube.URL, KubeCAFile: writeCA(t, r.Kube.Server)}
	srv, err := app.Build(cfg, flags, web, slog.New(slog.NewJSONHandler(r.Logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	r.Server = srv
	r.UI = httptest.NewServer(srv.Handler())
	t.Cleanup(r.UI.Close)
	r.Metrics = httptest.NewServer(srv.MetricsHandler())
	t.Cleanup(r.Metrics.Close)
	return r
}

func secretLine(file string) string {
	if file == "" {
		return ""
	}
	return "  clientSecretFile: " + file + "\n"
}

func (r *rig) WriteSessionsToken(audience, marker string) string {
	r.t.Helper()
	enc := func(v any) string { b, _ := json.Marshal(v); return base64.RawURLEncoding.EncodeToString(b) }
	tok := enc(map[string]string{"alg": "RS256"}) + "." + enc(map[string]any{"aud": audience, "marker": marker, "exp": time.Now().Add(time.Hour).Unix()}) + ".c2ln"
	if err := os.WriteFile(r.TokenFile, []byte(tok), 0o600); err != nil {
		r.t.Fatal(err)
	}
	return tok
}

func (r *rig) Ready() int {
	r.t.Helper()
	resp, err := http.Get(r.Metrics.URL + "/readyz")
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	return resp.StatusCode
}

func (r *rig) MetricsText() string {
	r.t.Helper()
	resp, err := http.Get(r.Metrics.URL + "/metrics")
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

type reply struct {
	StatusCode int
	Header     http.Header
}

func (r *rig) Do(method, target, body string, headers ...string) (*reply, string) {
	r.t.Helper()
	req, err := http.NewRequest(method, r.UI.URL+target, strings.NewReader(body))
	if err != nil {
		r.t.Fatal(err)
	}
	for _, h := range headers {
		k, v, _ := strings.Cut(h, ": ")
		req.Header.Add(k, v)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		r.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return &reply{StatusCode: resp.StatusCode, Header: resp.Header}, string(b)
}

type envelope struct {
	Error struct{ Code, Message string }
}

func errCode(body string) string {
	var e envelope
	_ = json.Unmarshal([]byte(body), &e)
	return e.Error.Code
}

func (r *rig) Login(hint string) (idToken, refreshToken string) {
	r.t.Helper()
	code, verifier, nonce, redirect := r.authorize(hint)
	resp, body := r.Do("POST", "/api/auth/callback", fmt.Sprintf(`{"code":%q,"codeVerifier":%q,"redirectURI":%q,"nonce":%q}`, code, verifier, redirect, nonce))
	if resp.StatusCode != http.StatusOK {
		r.t.Fatalf("callback = %d %s", resp.StatusCode, body)
	}
	var out struct {
		IDToken      string `json:"idToken"`
		RefreshToken string `json:"refreshToken"`
		ExpiresAt    int64  `json:"expiresAt"`
	}
	if err := json.Unmarshal([]byte(body), &out); err != nil {
		r.t.Fatal(err)
	}
	return out.IDToken, out.RefreshToken
}

const (
	testRedirect = "https://ui.example.com/auth/callback"
	testVerifier = "a-long-enough-pkce-verifier-0123456789-abc"
)

func (r *rig) authorize(hint string) (code, verifier, nonce, redirect string) {
	r.t.Helper()
	nonce = "nonce-0123456789"
	q := url.Values{
		"response_type": {"code"}, "client_id": {r.Cfg.OIDC.ClientID}, "redirect_uri": {testRedirect}, "state": {"s"},
		"nonce": {nonce}, "code_challenge": {challenge(testVerifier)}, "code_challenge_method": {"S256"},
		"scope": {"openid"}, "login_hint": {hint},
	}
	client := &http.Client{
		Transport:     &http.Transport{TLSClientConfig: &tls.Config{RootCAs: nil, InsecureSkipVerify: true}},
		CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
	}
	resp, err := client.Get(r.IssuerS.URL + "/authorize?" + q.Encode())
	if err != nil {
		r.t.Fatal(err)
	}
	resp.Body.Close()
	loc, err := url.Parse(resp.Header.Get("Location"))
	if err != nil || loc.Query().Get("code") == "" {
		r.t.Fatalf("authorize answered %d, Location %q", resp.StatusCode, resp.Header.Get("Location"))
	}
	return loc.Query().Get("code"), testVerifier, nonce, testRedirect
}

func (r *rig) logLines() []map[string]any {
	var out []map[string]any
	for _, l := range strings.Split(r.Logs.String(), "\n") {
		if l == "" {
			continue
		}
		var m map[string]any
		if json.Unmarshal([]byte(l), &m) == nil {
			out = append(out, m)
		}
	}
	return out
}

func withTimeout(t *testing.T, d time.Duration, what string, f func()) {
	t.Helper()
	done := make(chan struct{})
	go func() { defer close(done); f() }()
	select {
	case <-done:
	case <-time.After(d):
		t.Fatalf("timed out waiting for %s", what)
	}
}

func challenge(verifier string) string {
	sum := sha256.Sum256([]byte(verifier))
	return base64.RawURLEncoding.EncodeToString(sum[:])
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
