package tools_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/agent/tools"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

var ids = api.IDs{Session: "ses-1", Run: "run-1"}

type rig struct {
	srv       *httptest.Server
	client    *tools.Client
	tokenFile string
	caFile    string
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

// newRig starts a TLS server running h and a Client that trusts it.
func newRig(t *testing.T, h http.HandlerFunc) *rig {
	t.Helper()
	srv := httptest.NewTLSServer(h)
	t.Cleanup(srv.Close)
	dir := t.TempDir()
	r := &rig{srv: srv, tokenFile: filepath.Join(dir, "token"), caFile: filepath.Join(dir, "ca.crt")}
	writeFile(t, r.tokenFile, "token-1\n")
	writeFile(t, r.caFile, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})))
	c, err := tools.New(tools.Config{Endpoint: srv.URL, TokenFile: r.tokenFile, CAFile: r.caFile, Timeout: 5 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	r.client = c
	return r
}

func reply(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, e *api.Error) {
	status, _ := api.Status(e.Reason)
	reply(w, status, api.ErrorBody{Error: *e})
}

func asAPIError(t *testing.T, err error) *api.Error {
	t.Helper()
	var e *api.Error
	if !errors.As(err, &e) {
		t.Fatalf("err = %v (%T), want *api.Error", err, err)
	}
	return e
}

func TestClient_CallSendsHeadersTokenAndBody(t *testing.T) {
	var got struct {
		method, path, auth, session, run, catalog, ctype string
		body                                             string
	}
	r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		got.method, got.path, got.body = req.Method, req.URL.Path, string(b)
		got.auth, got.ctype = req.Header.Get("Authorization"), req.Header.Get("Content-Type")
		got.session, got.run, got.catalog = req.Header.Get(api.HeaderSession), req.Header.Get(api.HeaderRun), req.Header.Get("Kaddie-Catalog")
		reply(w, 200, api.CallResult{Tool: "list_resources", ContentType: "application/json", Content: "[]", Truncated: true, OmittedBytes: 7,
			Attribution: api.Attribution{Namespaces: []string{"a"}, ClusterWide: false}})
	})
	res, err := r.client.Call(context.Background(), ids, "list_resources", json.RawMessage(`{"kind":"pods"}`))
	if err != nil {
		t.Fatal(err)
	}
	if got.method != "POST" || got.path != "/v1/tools/list_resources:call" || got.auth != "Bearer token-1" ||
		got.session != "ses-1" || got.run != "run-1" || got.catalog != "" || got.ctype != "application/json" {
		t.Errorf("request = %+v", got)
	}
	if got.body != `{"arguments":{"kind":"pods"}}` {
		t.Errorf("body = %s", got.body)
	}
	if res.Tool != "list_resources" || res.Content != "[]" || !res.Truncated || res.OmittedBytes != 7 || len(res.Namespaces) != 1 {
		t.Errorf("result = %+v", res)
	}
}

func TestClient_CallWithoutArgumentsSendsAnEmptyObject(t *testing.T) {
	var body string
	r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
		b, _ := io.ReadAll(req.Body)
		body = string(b)
		reply(w, 200, api.CallResult{})
	})
	if _, err := r.client.Call(context.Background(), ids, "list_api_resources", nil); err != nil {
		t.Fatal(err)
	}
	if body != `{"arguments":{}}` {
		t.Errorf("body = %s", body)
	}
}

func TestClient_RereadsTheTokenOnEveryRequest(t *testing.T) {
	var seen []string
	r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
		seen = append(seen, req.Header.Get("Authorization"))
		reply(w, 200, api.Mode{Mode: "Enabled"})
	})
	for _, tok := range []string{"token-1", "token-2", "token-3"} {
		writeFile(t, r.tokenFile, "  "+tok+"\n")
		if _, err := r.client.Mode(context.Background(), ids); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(seen, ",") != "Bearer token-1,Bearer token-2,Bearer token-3" {
		t.Errorf("tokens = %v", seen)
	}
	writeFile(t, r.tokenFile, "\n")
	if _, err := r.client.Mode(context.Background(), ids); err == nil {
		t.Error("an empty token file is accepted")
	}
	if err := os.Remove(r.tokenFile); err != nil {
		t.Fatal(err)
	}
	if _, err := r.client.Mode(context.Background(), ids); err == nil {
		t.Error("a missing token file is accepted")
	}
}

func TestClient_CatalogModeAndProposals(t *testing.T) {
	r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case api.PathCatalog:
			reply(w, 200, api.Catalog{Tools: []api.ToolDef{{WireName: "get_resource"}}})
		case api.PathMode:
			reply(w, 200, api.Mode{Mode: "Halted", ObservedAt: time.Unix(5, 0).UTC()})
		case api.PathProposals:
			q := req.URL.Query()
			reply(w, 200, api.Proposals{Items: []api.ProposalView{{Name: "s=" + q.Get("session") + ",r=" + q.Get("run")}}})
		default:
			http.NotFound(w, req)
		}
	})
	cat, err := r.client.Catalog(context.Background(), ids)
	if err != nil || len(cat.Tools) != 1 {
		t.Errorf("catalog = %+v, %v", cat, err)
	}
	m, err := r.client.Mode(context.Background(), ids)
	if err != nil || m.Mode != "Halted" || !m.ObservedAt.Equal(time.Unix(5, 0)) {
		t.Errorf("mode = %+v, %v", m, err)
	}
	s, err := r.client.SessionProposals(context.Background(), api.IDs{Session: "a b&c", Run: "r"})
	if err != nil || s.Items[0].Name != "s=a b&c,r=" {
		t.Errorf("session proposals = %+v, %v", s, err)
	}
	p, err := r.client.RunProposals(context.Background(), ids)
	if err != nil || p.Items[0].Name != "s=,r=run-1" {
		t.Errorf("run proposals = %+v, %v", p, err)
	}
}

func TestClient_ErrorBodyComesBackAsAPIError(t *testing.T) {
	r := newRig(t, func(w http.ResponseWriter, _ *http.Request) {
		e := api.NewError(api.ReasonInvalidArguments, "/kind is required")
		e.Details = map[string]any{"violations": []any{"/kind"}}
		fail(w, e)
	})
	_, err := r.client.Call(context.Background(), ids, "get_resource", nil)
	e := asAPIError(t, err)
	if e.Reason != api.ReasonInvalidArguments || e.Message != "/kind is required" || e.Retryable || e.Details["violations"] == nil {
		t.Errorf("error = %+v", e)
	}
}

func TestClient_AnErrorWithoutABodyIsNotAnAPIError(t *testing.T) {
	r := newRig(t, func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "upstream says: secret-looking text", http.StatusBadGateway)
	})
	_, err := r.client.Mode(context.Background(), ids)
	var e *api.Error
	if err == nil || errors.As(err, &e) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "secret-looking") {
		t.Errorf("the body leaked into the error: %v", err)
	}
}

func TestClient_RetriesOnceOnANewConnection(t *testing.T) {
	for _, tc := range []struct {
		name      string
		first     func(w http.ResponseWriter)
		wantCalls int32
		wantErr   string
	}{
		{"RateLimited", func(w http.ResponseWriter) {
			e := api.NewError(api.ReasonRateLimited, "slow down")
			e.Details = map[string]any{"retryAfterSeconds": 0.01}
			fail(w, e)
		}, 2, ""},
		{"SourceUnavailable", func(w http.ResponseWriter) { fail(w, api.NewError(api.ReasonSourceUnavailable, "down")) }, 2, ""},
		{"dropped connection", func(w http.ResponseWriter) {
			c, _, _ := w.(http.Hijacker).Hijack()
			_ = c.Close()
		}, 2, ""},
		{"Halted is final", func(w http.ResponseWriter) { fail(w, api.NewError(api.ReasonHalted, "halted")) }, 1, api.ReasonHalted},
		{"Forbidden is final", func(w http.ResponseWriter) { fail(w, api.NewError(api.ReasonForbidden, "no")) }, 1, api.ReasonForbidden},
		{"Internal is final", func(w http.ResponseWriter) { fail(w, api.NewError(api.ReasonInternal, "boom")) }, 1, api.ReasonInternal},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var calls atomic.Int32
			var addrs [2]string
			r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
				n := calls.Add(1)
				if n <= 2 {
					addrs[n-1] = req.RemoteAddr
				}
				if n == 1 {
					tc.first(w)
					return
				}
				reply(w, 200, api.CallResult{Content: "ok"})
			})
			// Warm a pooled connection so a reused one would show.
			_, _ = r.client.Mode(context.Background(), ids)
			calls.Store(0)
			res, err := r.client.Call(context.Background(), ids, "get_resource", nil)
			if got := calls.Load(); got != tc.wantCalls {
				t.Fatalf("server saw %d calls, want %d", got, tc.wantCalls)
			}
			if tc.wantErr != "" {
				if e := asAPIError(t, err); e.Reason != tc.wantErr {
					t.Errorf("reason = %s", e.Reason)
				}
				return
			}
			if err != nil || res.Content != "ok" {
				t.Fatalf("result = %+v, %v", res, err)
			}
			if addrs[0] == addrs[1] {
				t.Errorf("the retry reused connection %s", addrs[0])
			}
		})
	}
}

func TestClient_RetriesOnlyOnce(t *testing.T) {
	var calls atomic.Int32
	r := newRig(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		e := api.NewError(api.ReasonRateLimited, "slow down")
		e.Details = map[string]any{"retryAfterSeconds": 0.01}
		fail(w, e)
	})
	_, err := r.client.Call(context.Background(), ids, "get_resource", nil)
	if e := asAPIError(t, err); e.Reason != api.ReasonRateLimited || !e.Retryable {
		t.Errorf("error = %+v", e)
	}
	if calls.Load() != 2 {
		t.Errorf("server saw %d calls, want 2", calls.Load())
	}
}

func TestClient_NoRetryOnceTheContextEnds(t *testing.T) {
	var calls atomic.Int32
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	r := newRig(t, func(w http.ResponseWriter, _ *http.Request) {
		calls.Add(1)
		cancel()
		time.Sleep(50 * time.Millisecond)
		reply(w, 503, api.ErrorBody{Error: api.Error{Reason: api.ReasonSourceUnavailable}})
	})
	_, err := r.client.Mode(ctx, ids)
	if !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v, want the context's", err)
	}
	if calls.Load() != 1 {
		t.Errorf("server saw %d calls, want 1", calls.Load())
	}
}

func TestClient_ReadsALargeCatalog(t *testing.T) {
	def := api.ToolDef{WireName: "g__t", InputSchema: json.RawMessage(`{"type":"object","description":"` + strings.Repeat("s", 16<<10) + `"}`)}
	want := api.Catalog{}
	for range 1000 {
		want.Deferred = append(want.Deferred, def)
	}
	r := newRig(t, func(w http.ResponseWriter, _ *http.Request) { reply(w, 200, want) })
	cat, err := r.client.Catalog(context.Background(), ids)
	if err != nil || len(cat.Deferred) != 1000 {
		t.Fatalf("a catalog of 1000 deferred tools with 16 KiB schemas: %d tools, %v", len(cat.Deferred), err)
	}
}

func TestClient_CapsTheResponse(t *testing.T) {
	r := newRig(t, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"mode":"` + strings.Repeat("a", 33<<20) + `"}`))
	})
	if _, err := r.client.Mode(context.Background(), ids); err == nil || !strings.Contains(err.Error(), "response over") {
		t.Fatalf("err = %v", err)
	}
}

func TestClient_DoesNotFollowRedirects(t *testing.T) {
	var elsewhere atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		elsewhere.Add(1)
		reply(w, 200, api.Mode{})
	}))
	defer other.Close()
	r := newRig(t, func(w http.ResponseWriter, req *http.Request) {
		http.Redirect(w, req, other.URL, http.StatusTemporaryRedirect)
	})
	if _, err := r.client.Mode(context.Background(), ids); err == nil {
		t.Error("a redirect is accepted")
	}
	if elsewhere.Load() != 0 {
		t.Error("the redirect target was contacted")
	}
}

func selfSigned(t *testing.T) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "other"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}, KeyUsage: x509.KeyUsageDigitalSignature,
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestClient_RefusesAWrongServerCertificate(t *testing.T) {
	r := newRig(t, func(w http.ResponseWriter, _ *http.Request) { reply(w, 200, api.Mode{}) })
	other := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { reply(w, 200, api.Mode{}) }))
	other.TLS = &tls.Config{Certificates: []tls.Certificate{selfSigned(t)}}
	other.StartTLS()
	defer other.Close()
	c, err := tools.New(tools.Config{Endpoint: other.URL, TokenFile: r.tokenFile, CAFile: r.caFile})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := c.Mode(context.Background(), ids); err == nil {
		t.Error("a certificate the CA didn't sign is accepted")
	}
}

func TestNew_Refusals(t *testing.T) {
	dir := t.TempDir()
	token := filepath.Join(dir, "token")
	writeFile(t, token, "t")
	junk := filepath.Join(dir, "junk.pem")
	writeFile(t, junk, "not a certificate")
	for name, cfg := range map[string]tools.Config{
		"plain http":      {Endpoint: "http://kaddie-tools.kaddie-system.svc:8443", TokenFile: token},
		"no host":         {Endpoint: "https://", TokenFile: token},
		"has a path":      {Endpoint: "https://x:8443/v1", TokenFile: token},
		"has credentials": {Endpoint: "https://u:p@x:8443", TokenFile: token},
		"no token file":   {Endpoint: "https://x:8443"},
		"missing CA":      {Endpoint: "https://x:8443", TokenFile: token, CAFile: filepath.Join(dir, "absent")},
		"junk CA":         {Endpoint: "https://x:8443", TokenFile: token, CAFile: junk},
	} {
		if _, err := tools.New(cfg); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
	for _, ok := range []string{"http://127.0.0.1:8080", "http://localhost:8080", "https://kaddie-tools.kaddie-system.svc:8443/"} {
		if _, err := tools.New(tools.Config{Endpoint: ok, TokenFile: token}); err != nil {
			t.Errorf("%s: %v", ok, err)
		}
	}
}
