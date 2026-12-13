package server_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const wantCSP = "default-src 'self'; connect-src 'self'; img-src 'self' data:; frame-ancestors 'none'; " +
	"base-uri 'none'; form-action 'self' https://issuer.example.com:8443; frame-src 'none'"

const indexHTML = "<!doctype html><title>spa</title>"

func webFS() fs.FS {
	return fstest.MapFS{
		"index.html":         {Data: []byte(indexHTML)},
		"assets/app-1a2b.js": {Data: []byte("console.log(1)")},
		"favicon.svg":        {Data: []byte("<svg/>")},
	}
}

func newServer(t *testing.T, ready server.Readiness) *server.Server {
	t.Helper()
	s, err := server.New(server.Config{
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)), Version: "v-test",
		IssuerOrigin: "https://issuer.example.com:8443", Web: webFS(), Ready: ready,
	})
	if err != nil {
		t.Fatal(err)
	}
	return s
}

func get(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func TestSecurityHeadersOnEveryResponse(t *testing.T) {
	s := newServer(t, nil)
	s.Mux().HandleFunc("GET /api/probe", func(w http.ResponseWriter, _ *http.Request) { server.WriteJSON(w, struct{}{}) })
	for _, target := range []string{"/", "/sessions/x", "/assets/app-1a2b.js", "/assets/missing.js", "/api/probe", "/api/nope", "/healthz"} {
		t.Run(target, func(t *testing.T) {
			h := get(s.Handler(), http.MethodGet, target).Header()
			if got := h.Get("Content-Security-Policy"); got != wantCSP {
				t.Errorf("CSP = %q\nwant  %q", got, wantCSP)
			}
			if got := h.Get("Referrer-Policy"); got != "no-referrer" {
				t.Errorf("Referrer-Policy = %q", got)
			}
			if got := h.Get("X-Content-Type-Options"); got != "nosniff" {
				t.Errorf("X-Content-Type-Options = %q", got)
			}
		})
	}
}

func TestSPAFallbackAndAPINotFound(t *testing.T) {
	h := newServer(t, nil).Handler()

	rec := get(h, http.MethodGet, "/sessions/x")
	if rec.Code != http.StatusOK || rec.Body.String() != indexHTML {
		t.Fatalf("/sessions/x = %d %q, want index.html", rec.Code, rec.Body.String())
	}
	if rec.Header().Get("Cache-Control") != "no-cache" {
		t.Errorf("index.html Cache-Control = %q", rec.Header().Get("Cache-Control"))
	}
	if rec := get(h, http.MethodGet, "/objects/ns/my.pod.name"); rec.Body.String() != indexHTML {
		t.Errorf("dotted deep link did not fall back to index.html: %q", rec.Body.String())
	}

	rec = get(h, http.MethodGet, "/api/nope")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("/api/nope = %d", rec.Code)
	}
	var env struct {
		Error struct{ Code, Message string }
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &env); err != nil || env.Error.Code != "NotFound" || env.Error.Message == "" {
		t.Fatalf("/api/nope body = %q, want the NotFound envelope (%v)", rec.Body.String(), err)
	}
	if !strings.HasPrefix(rec.Header().Get("Content-Type"), "application/json") {
		t.Errorf("Content-Type = %q", rec.Header().Get("Content-Type"))
	}
	if rec.Header().Get("Cache-Control") != "no-store" {
		t.Errorf("/api Cache-Control = %q, want no-store", rec.Header().Get("Cache-Control"))
	}

	if rec := get(h, http.MethodGet, "/assets/missing.js"); rec.Code != http.StatusNotFound || strings.Contains(rec.Body.String(), "<title>") {
		t.Errorf("a missing asset = %d %q, want a plain 404", rec.Code, rec.Body.String())
	}
	if rec := get(h, http.MethodPost, "/sessions/x"); rec.Code != http.StatusMethodNotAllowed {
		t.Errorf("POST to an SPA path = %d, want 405", rec.Code)
	}
}

func TestAssetCaching(t *testing.T) {
	h := newServer(t, nil).Handler()
	rec := get(h, http.MethodGet, "/assets/app-1a2b.js")
	if rec.Code != http.StatusOK || rec.Body.String() != "console.log(1)" {
		t.Fatalf("asset = %d %q", rec.Code, rec.Body.String())
	}
	if cc := rec.Header().Get("Cache-Control"); !strings.Contains(cc, "immutable") || !strings.Contains(cc, "max-age=31536000") {
		t.Errorf("hashed asset Cache-Control = %q, want long and immutable", cc)
	}
	if cc := get(h, http.MethodGet, "/favicon.svg").Header().Get("Cache-Control"); cc != "no-cache" {
		t.Errorf("unhashed file Cache-Control = %q, want no-cache", cc)
	}
}

func TestNewRefusesAWebFSWithoutIndex(t *testing.T) {
	_, err := server.New(server.Config{Log: slog.Default(), Web: fstest.MapFS{}})
	if err == nil || !strings.Contains(err.Error(), "index.html") {
		t.Fatalf("err = %v, want one naming index.html", err)
	}
}

func TestErrorEnvelope(t *testing.T) {
	s := newServer(t, nil)
	s.Mux().HandleFunc("GET /api/probe", func(w http.ResponseWriter, r *http.Request) {
		server.WriteError(w, r, http.StatusForbidden, server.CodeNotAllowed, "not on the allowlist")
	})
	rec := get(s.Handler(), http.MethodGet, "/api/probe")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status = %d", rec.Code)
	}
	if got, want := strings.TrimSpace(rec.Body.String()), `{"error":{"code":"NotAllowed","message":"not on the allowlist"}}`; got != want {
		t.Fatalf("body = %s, want %s", got, want)
	}
}

func TestMetricsEndpoint(t *testing.T) {
	s := newServer(t, nil)
	get(s.Handler(), http.MethodGet, "/api/nope")
	rec := get(s.MetricsHandler(), http.MethodGet, "/metrics")
	body := rec.Body.String()
	for _, want := range []string{
		`kaddie_ui_build_info{version="v-test"} 1`,
		`kaddie_ui_requests_total{outcome="NotFound",route="/api/",upstream=""} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("/metrics lacks %s", want)
		}
	}
}

func TestMetricsDeclareSpecLabels(t *testing.T) {
	m := server.NewMetrics("v")
	m.Requests.WithLabelValues("r", "u", "o")
	m.UpstreamLatency.WithLabelValues("u").Observe(1)
	m.Auth.WithLabelValues("o")
	m.Assertions.Inc()
	m.HighRisk.WithLabelValues("t", "r")
	m.HighRiskConfirmation.WithLabelValues("t", "a")
	m.Previews.WithLabelValues("t", "o")
	m.Executions.WithLabelValues("t", "o")
	m.ExecutionRefused.WithLabelValues("r")
	m.ExecutionHashMismatch.Inc()
	m.Simulations.WithLabelValues("o")
	m.FollowStreamsActive.Set(0)
	m.RBACDenied.WithLabelValues("res")

	want := map[string][]string{
		"kaddie_ui_requests_total":                {"outcome", "route", "upstream"},
		"kaddie_ui_upstream_latency_seconds":      {"upstream"},
		"kaddie_ui_auth_total":                    {"outcome"},
		"kaddie_ui_assertions_total":              nil,
		"kaddie_ui_high_risk_total":               {"reason", "type"},
		"kaddie_ui_high_risk_confirmations_total": {"action", "type"},
		"kaddie_ui_previews_total":                {"outcome", "type"},
		"kaddie_ui_executions_total":              {"outcome", "type"},
		"kaddie_ui_execution_refused_total":       {"reason"},
		"kaddie_ui_execution_hash_mismatch_total": nil,
		"kaddie_ui_simulations_total":             {"outcome"},
		"kaddie_ui_follow_streams_active":         nil,
		"kaddie_ui_rbac_denied_total":             {"resource"},
		"kaddie_ui_build_info":                    {"version"},
	}
	families, err := m.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	got := map[string][]string{}
	for _, f := range families {
		if !strings.HasPrefix(f.GetName(), "kaddie_ui_") {
			continue
		}
		var labels []string
		for _, l := range f.GetMetric()[0].GetLabel() {
			labels = append(labels, l.GetName())
		}
		got[f.GetName()] = labels
	}
	for name, labels := range want {
		g, ok := got[name]
		if !ok {
			t.Errorf("%s is not declared", name)
			continue
		}
		if strings.Join(g, ",") != strings.Join(labels, ",") {
			t.Errorf("%s labels = %v, want %v", name, g, labels)
		}
	}
	if len(got) != len(want) {
		t.Errorf("declared %d kaddie_ui_ metrics, want %d", len(got), len(want))
	}
}

func TestProbes(t *testing.T) {
	var failing error
	s := newServer(t, server.ReadyFunc(func(context.Context) error { return failing }))
	for _, h := range []http.Handler{s.Handler(), s.MetricsHandler()} {
		if rec := get(h, http.MethodGet, "/healthz"); rec.Code != http.StatusOK {
			t.Errorf("/healthz = %d", rec.Code)
		}
		if rec := get(h, http.MethodGet, "/readyz"); rec.Code != http.StatusOK {
			t.Errorf("/readyz ready = %d", rec.Code)
		}
	}
	failing = errors.New("issuer discovery: connection refused to https://secret.internal")
	rec := get(s.Handler(), http.MethodGet, "/readyz")
	if rec.Code != http.StatusServiceUnavailable || strings.Contains(rec.Body.String(), "secret.internal") {
		t.Errorf("/readyz failing = %d %q, want 503 without the check's detail", rec.Code, rec.Body.String())
	}
	failing = nil
	s.Drain()
	if rec := get(s.MetricsHandler(), http.MethodGet, "/readyz"); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("/readyz after Drain = %d, want 503", rec.Code)
	}
}

func TestDefaultReadinessIsReady(t *testing.T) {
	if rec := get(newServer(t, nil).Handler(), http.MethodGet, "/readyz"); rec.Code != http.StatusOK {
		t.Fatalf("/readyz = %d", rec.Code)
	}
}
