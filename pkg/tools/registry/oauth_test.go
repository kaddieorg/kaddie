package registry_test

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	httpsource "github.com/kaddieorg/kaddie/pkg/tools/http"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
	mock "github.com/kaddieorg/kaddie/test/mocks/mcp"
)

const (
	clientSecretCanary = "canary-client-secret-9b1e"
	tokenFailedMessage = "kaddie-tools could not get an access token for source dd from its token endpoint, so its tools don't work until that recovers"
)

// oauthRig is one oauth2 http source, dd, whose API and token endpoint are
// the mock behind two TLS servers, so on two origins, both of which require a
// client certificate.
type oauthRig struct {
	*rig
	mock     *mock.Server
	api, idp *httptest.Server
	dir      string
	clients  *x509.CertPool
}

type oauthOptions struct {
	// tokenURL replaces the token endpoint's URL, and noLoopback makes the
	// egress rules refuse loopback.
	tokenURL   string
	noLoopback bool
	backoff    time.Duration
	// idp replaces the token endpoint's handler.
	idp http.Handler
	// ca replaces the CA bundle.
	ca       []byte
	noSecret bool
}

func newTLSServer(t *testing.T, h http.Handler, clients *x509.CertPool) *httptest.Server {
	t.Helper()
	srv := httptest.NewUnstartedServer(h)
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: clients, MinVersion: tls.VersionTLS12}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	return srv
}

func (r *oauthRig) doc(tokenURL string) string {
	return fmt.Sprintf(`
sources:
  - name: dd
    type: http
    url: %s
    secret: dd-creds
    auth:
      type: oauth2
      keys: { clientId: clientId, clientSecret: clientSecret }
      oauth2: { tokenUrl: "%s" }
    tls: { caSecret: dd-ca, clientCertSecret: dd-client }
    tools:
      - name: get
        description: Return the one record the mock API holds.
        request: { path: /api/record }
`, r.api.URL, tokenURL)
}

func (r *oauthRig) writeSecret(secret string) {
	writeFile(r.t, filepath.Join(r.dir, "dd", "clientId"), []byte("dd-client-id\n"))
	writeFile(r.t, filepath.Join(r.dir, "dd", "clientSecret"), []byte(secret+"\n"))
}

func (r *oauthRig) writeClientCert(cn string) {
	crt, key := clientCert(r.t, cn, r.clients)
	writeFile(r.t, filepath.Join(r.dir, "dd-client", "tls.crt"), crt)
	writeFile(r.t, filepath.Join(r.dir, "dd-client", "tls.key"), key)
}

func newOAuthRig(t *testing.T, o mock.OAuth, edit ...func(*oauthOptions)) *oauthRig {
	t.Helper()
	opts := oauthOptions{backoff: 10 * time.Millisecond}
	for _, e := range edit {
		e(&opts)
	}
	o.ClientID, o.ClientSecret = "dd-client-id", clientSecretCanary
	r := &oauthRig{
		rig: &rig{t: t, logs: &syncBuffer{}, prom: prometheus.NewRegistry()},
		dir: mountRoot(t), clients: x509.NewCertPool(),
		mock: mock.New(mock.Config{OAuth: &o, Routes: []mock.Route{{Path: "/api/record", ContentType: "application/json", Body: `{"ok":true}`}}}),
	}
	r.writeClientCert("client-1")
	r.api = newTLSServer(t, r.mock.Handler(), r.clients)
	idp := opts.idp
	if idp == nil {
		idp = r.mock.Handler()
	}
	r.idp = newTLSServer(t, idp, r.clients)
	ca := opts.ca
	if ca == nil {
		ca = caPEM(r.api)
	}
	writeFile(t, filepath.Join(r.dir, "dd-ca", "ca.crt"), ca)
	if !opts.noSecret {
		r.writeSecret(clientSecretCanary)
	}
	tokenURL := opts.tokenURL
	if tokenURL == "" {
		tokenURL = r.idp.URL + mock.DefaultTokenPath
	}
	r.path = filepath.Join(t.TempDir(), "config.yaml")
	r.write(r.doc(tokenURL))
	file, err := config.Load(r.path)
	if err != nil || len(file.Config.Invalid) != 0 {
		t.Fatalf("config: %v %v", err, file.Config.Invalid)
	}
	r.rejects = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "kaddie_tools_rejected_total"}, []string{"source", "reason"})
	m := registry.NewMetrics(r.rejects)
	if err := m.Register(r.prom); err != nil {
		t.Fatal(err)
	}
	r.prom.MustRegister(r.rejects)
	r.reg, err = registry.New(registry.Options{
		File: file, Log: slog.New(slog.NewJSONHandler(r.logs, nil)), Metrics: m,
		Types: registry.Factories{config.TypeHTTP: httpsource.New, config.TypeGit: func(registry.Env) (registry.Source, error) { return &fake{}, nil }},
		NewClient: func(c egress.Config) (*egress.Client, error) {
			c.AllowLoopback = !opts.noLoopback
			return egress.New(c)
		},
		ReloadInterval: pollInterval, CredentialInterval: pollInterval,
		TokenBackoffMin: opts.backoff, TokenBackoffMax: opts.backoff,
	})
	if err != nil {
		t.Fatal(err)
	}
	r.run()
	return r
}

// state is what an operator and the agent see of dd: its reason in the
// catalog, the tools listed and the source_up gauge.
func (r *oauthRig) state() string {
	c := r.catalog()
	var reasons []string
	for _, u := range c.Unavailable {
		reasons = append(reasons, u.Reason)
	}
	up, _ := r.metric("kaddie_tools_source_up", "source", "dd")
	return fmt.Sprintf("unavailable=%s tools=%s up=%v", strings.Join(reasons, ","), wires(c.Tools), up)
}

const (
	stateServing = "unavailable= tools=dd__get up=1"
	stateNever   = "unavailable=TokenRequestFailed tools= up=0"
	stateDown    = "unavailable= tools=dd__get up=0"
)

func (r *oauthRig) await(want string) {
	r.t.Helper()
	eventually(r.t, want, func() error {
		if got := r.state(); got != want {
			return fmt.Errorf("state %q", got)
		}
		return nil
	})
}

// seen are the requests the mock got under path: the bearer token each
// carried, or for a token request the client certificate's name.
func (r *oauthRig) seen(path string) []mock.Request {
	var out []mock.Request
	for _, q := range r.mock.Requests() {
		if q.Path == path {
			out = append(out, q)
		}
	}
	return out
}

func bearer(q mock.Request) string {
	return strings.TrimPrefix(q.Header.Get("Authorization"), "Bearer ")
}

// wantTokenFailed calls the tool, which must give the error of a source whose
// token endpoint fails.
func (r *oauthRig) wantTokenFailed() {
	r.t.Helper()
	_, err := r.call("dd__get")
	var ae *api.Error
	if !errors.As(err, &ae) || ae.Reason != api.ReasonSourceUnavailable || ae.Details["reason"] != api.AvailTokenRequestFailed || ae.Message != tokenFailedMessage {
		r.t.Fatalf("err = %#v", err)
	}
}

func (r *oauthRig) wantOK() {
	r.t.Helper()
	res, err := r.call("dd__get")
	if err != nil || res.Content != `{"ok":true}` {
		r.t.Fatalf("call = %q, %v", res.Content, err)
	}
}

// noSecrets fails if the client secret, a token or the token endpoint's text
// shows up in a log line or a metric.
func (r *oauthRig) noSecrets() {
	r.t.Helper()
	fams, err := r.prom.Gather()
	if err != nil {
		r.t.Fatal(err)
	}
	secrets := []string{clientSecretCanary, "do-not-repeat", "mock-token-"}
	for where, text := range map[string]string{"logs": r.logs.String(), "metrics": fmt.Sprint(fams)} {
		for _, s := range secrets {
			if strings.Contains(text, s) {
				r.t.Errorf("the %s hold %q:\n%s", where, s, text)
			}
		}
	}
}

func TestTT20_ARefusedTokenIsRefreshedOnceAndTheCallRetried(t *testing.T) {
	r := newOAuthRig(t, mock.OAuth{ExpiresIn: 3600})
	r.await(stateServing)
	r.wantOK()
	r.wantOK()
	if n := len(r.seen(mock.DefaultTokenPath)); n != 1 {
		t.Fatalf("%d token requests for two calls, want 1", n)
	}
	if cn := r.seen(mock.DefaultTokenPath)[0].ClientCN; cn != "client-1" {
		t.Errorf("the token endpoint saw client certificate %q", cn)
	}

	r.mock.Reset()
	r.mock.RevokeTokens()
	r.wantOK()
	calls := r.seen("/api/record")
	if len(calls) != 2 || calls[0].Status != 401 || calls[1].Status != 200 || bearer(calls[0]) == bearer(calls[1]) || len(r.seen(mock.DefaultTokenPath)) != 1 {
		t.Fatalf("calls %+v, %d token requests", calls, len(r.seen(mock.DefaultTokenPath)))
	}

	// A source that refuses the new token too: one retry, then
	// SourceAuthFailed.
	c := r.mock.Config()
	c.Auth.Headers = map[string]string{"X-Never": "sent"}
	r.mock.SetConfig(c)
	r.mock.Reset()
	_, err := r.call("dd__get")
	if reason, _ := reasonOf(err); reason != api.ReasonSourceAuthFailed {
		t.Fatalf("err = %v", err)
	}
	if a, tk := len(r.seen("/api/record")), len(r.seen(mock.DefaultTokenPath)); a != 2 || tk != 1 {
		t.Fatalf("%d calls and %d token requests, want 2 and 1", a, tk)
	}
	r.noSecrets()
}

func TestTT20_ASourceThatNeverHadATokenIsUnavailableUntilItGetsOne(t *testing.T) {
	r := newOAuthRig(t, mock.OAuth{Fail: 503})
	eventually(t, "the endpoint is retried", func() error {
		if n := len(r.seen(mock.DefaultTokenPath)); n < 3 {
			return fmt.Errorf("%d requests", n)
		}
		return nil
	})
	r.await(stateNever)
	if v, _ := r.metric("kaddie_tools_token_refresh_total", "source", "dd", "outcome", "http_status"); v < 3 {
		t.Errorf("token_refresh_total{outcome=http_status} = %v", v)
	}
	if l := r.lines("token request failed"); len(l) == 0 || l[0]["status"] != 503.0 {
		t.Errorf("log lines %v", l)
	}
	// It recovers with no call and no restart.
	r.mock.SetOAuth(mock.OAuth{ClientID: "dd-client-id", ClientSecret: clientSecretCanary})
	r.await(stateServing)
	r.wantOK()
	if v, _ := r.metric("kaddie_tools_token_refresh_total", "source", "dd", "outcome", "success"); v != 1 {
		t.Errorf("token_refresh_total{outcome=success} = %v", v)
	}
	r.noSecrets()
}

func TestTT20_ASourceThatWasServingKeepsItsToolsWhileTheTokenEndpointFails(t *testing.T) {
	r := newOAuthRig(t, mock.OAuth{ExpiresIn: 3600})
	r.await(stateServing)
	r.wantOK()
	before := r.catalog()
	r.mock.SetOAuth(mock.OAuth{ClientID: "dd-client-id", ClientSecret: clientSecretCanary, Fail: 500})
	r.mock.RevokeTokens()
	r.mock.Reset()
	r.wantTokenFailed()
	r.await(stateDown)
	if after := r.catalog(); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("the catalog changed during the outage:\n%v\n%v", before, after)
	}
	if v, _ := r.metric("kaddie_tools_tool_available", "source", "dd", "tool", "dd.get"); v != 1 {
		t.Errorf("tool_available = %v", v)
	}
	for range 3 {
		r.wantTokenFailed()
	}
	if n := len(r.seen("/api/record")); n != 1 {
		t.Errorf("%d requests reached the API during the outage, want the refused one", n)
	}
	// The message the model gets passes the server's redaction unchanged.
	red, err := redact.New(redact.Config{Key: []byte(strings.Repeat("k", 32)), CRDs: noCRDs{}})
	if err != nil {
		t.Fatal(err)
	}
	if got, err := red.RedactText(context.Background(), tokenFailedMessage); err != nil || got != tokenFailedMessage {
		t.Errorf("redacted to %q, %v", got, err)
	}
	r.mock.SetOAuth(mock.OAuth{ClientID: "dd-client-id", ClientSecret: clientSecretCanary, ExpiresIn: 3600})
	r.await(stateServing)
	r.wantOK()
	r.noSecrets()
}

func TestTT20_ARotatedClientSecretIsUsedFromTheNextCall(t *testing.T) {
	r := newOAuthRig(t, mock.OAuth{ExpiresIn: 3600})
	r.await(stateServing)
	r.wantOK()
	old := bearer(r.seen("/api/record")[0])
	// The old token stays valid, so only dropping it gets a new one.
	r.mock.SetOAuth(mock.OAuth{ClientID: "dd-client-id", ClientSecret: "rotated-secret", ExpiresIn: 3600})
	r.writeSecret("rotated-secret")
	eventually(t, "a call uses a new token", func() error {
		r.wantOK()
		calls := r.seen("/api/record")
		if bearer(calls[len(calls)-1]) == old {
			return fmt.Errorf("still the old token")
		}
		return nil
	})
	if n := len(r.seen(mock.DefaultTokenPath)); n != 2 {
		t.Errorf("%d token requests, want 2", n)
	}
}

func TestTT20_ARotatedClientCertificateReachesTheTokenEndpoint(t *testing.T) {
	r := newOAuthRig(t, mock.OAuth{ExpiresIn: 3600})
	r.await(stateServing)
	r.writeClientCert("client-2")
	eventually(t, "the token endpoint sees the new certificate", func() error {
		r.mock.RevokeTokens()
		r.wantOK()
		tk := r.seen(mock.DefaultTokenPath)
		if cn := tk[len(tk)-1].ClientCN; cn != "client-2" {
			return fmt.Errorf("saw %q", cn)
		}
		return nil
	})
}

func TestTT20_TheTokenEndpointIsVerifiedAgainstTheSourcesCA(t *testing.T) {
	other, _ := clientCert(t, "another-ca", x509.NewCertPool())
	r := newOAuthRig(t, mock.OAuth{}, func(o *oauthOptions) { o.ca = other })
	eventually(t, "the handshake is refused", func() error {
		l := r.lines("token request failed")
		if len(l) == 0 || l[0]["cause"] != "the token endpoint's certificate was not accepted" {
			return fmt.Errorf("lines %v", l)
		}
		return nil
	})
	r.await(stateNever)
	writeFile(t, filepath.Join(r.dir, "dd-ca", "ca.crt"), caPEM(r.api))
	r.await(stateServing)
	r.wantOK()
}

func TestTT20_ASecretCreatedLateStartsTheSource(t *testing.T) {
	r := newOAuthRig(t, mock.OAuth{}, func(o *oauthOptions) { o.noSecret, o.backoff = true, time.Hour })
	r.await("unavailable=SecretNotMounted tools= up=0")
	r.writeSecret(clientSecretCanary)
	r.await(stateServing)
}

func TestTT20_AReloadWithAnotherTokenURLUsesIt(t *testing.T) {
	r := newOAuthRig(t, mock.OAuth{})
	r.await(stateServing)
	m := r.mock.Config()
	o := *m.OAuth
	o.TokenPath = "/oauth/other"
	r.mock.SetOAuth(o)
	r.write(r.doc(r.idp.URL + "/oauth/other"))
	eventually(t, "the new tokenUrl is asked", func() error {
		if len(r.seen("/oauth/other")) == 0 {
			return fmt.Errorf("no request")
		}
		return nil
	})
	r.await(stateServing)
}

// One refused dial is one log line and one count, and no other server is
// reached (TT12-TT14 with an oauth2 source).
func TestTT13_TT20_ATokenEndpointOnARefusedAddressIsCountedOnce(t *testing.T) {
	for name, url := range map[string]string{
		"loopback": "", "metadata": "https://169.254.169.254/token", "metadata v6": "https://[fd00:ec2::254]/token",
	} {
		t.Run(name, func(t *testing.T) {
			r := newOAuthRig(t, mock.OAuth{}, func(o *oauthOptions) { o.tokenURL, o.noLoopback, o.backoff = url, true, time.Hour })
			eventually(t, "the request is refused", func() error {
				if v, _ := r.metric("kaddie_tools_token_refresh_total", "source", "dd", "outcome", "refused"); v != 1 {
					return fmt.Errorf("refused = %v", v)
				}
				return nil
			})
			r.await(stateNever)
			if v, _ := r.metric("kaddie_tools_rejected_total", "source", "dd", "reason", "Destination"); v != 1 {
				t.Errorf("rejected_total{reason=Destination} = %v, want 1", v)
			}
			if n := len(r.lines("destination refused")); n != 1 {
				t.Errorf("%d destination refused lines, want 1", n)
			}
			if n := len(r.mock.Requests()); n != 0 {
				t.Errorf("%d requests reached the mock", n)
			}
		})
	}
}

func TestTT12_TT20_ATokenEndpointRedirectToAnotherOriginIsRefused(t *testing.T) {
	var mu sync.Mutex
	reached := 0
	elsewhere := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		reached++
	}))
	t.Cleanup(elsewhere.Close)
	r := newOAuthRig(t, mock.OAuth{}, func(o *oauthOptions) {
		o.idp = http.RedirectHandler(elsewhere.URL+"/token", http.StatusTemporaryRedirect)
	})
	eventually(t, "the redirect is refused", func() error {
		if v, _ := r.metric("kaddie_tools_token_refresh_total", "source", "dd", "outcome", "refused"); v < 2 {
			return fmt.Errorf("refused = %v", v)
		}
		return nil
	})
	r.await(stateNever)
	mu.Lock()
	defer mu.Unlock()
	if reached != 0 {
		t.Errorf("the other origin got %d requests", reached)
	}
}

func TestTT14_TT20_TheTokenRequestIgnoresProxyVariables(t *testing.T) {
	var mu sync.Mutex
	proxied := 0
	proxy := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		proxied++
	}))
	t.Cleanup(proxy.Close)
	t.Setenv("HTTPS_PROXY", proxy.URL)
	t.Setenv("HTTP_PROXY", proxy.URL)
	r := newOAuthRig(t, mock.OAuth{}, func(o *oauthOptions) { o.tokenURL = "https://idp.invalid/token" })
	eventually(t, "the request fails", func() error {
		if v, _ := r.metric("kaddie_tools_token_refresh_total", "source", "dd", "outcome", "request_failed"); v < 1 {
			return fmt.Errorf("request_failed = %v", v)
		}
		return nil
	})
	mu.Lock()
	defer mu.Unlock()
	if proxied != 0 {
		t.Errorf("the proxy got %d requests", proxied)
	}
}

type noCRDs struct{}

func (noCRDs) CRD(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
	return nil, nil
}
