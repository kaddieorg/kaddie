package app_test

import (
	"bytes"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"testing/fstest"

	"github.com/kaddieorg/kaddie/pkg/ui/app"
)

const validConfig = `
oidc:
  issuer: https://issuer.example.com
  clientID: kaddie-ui
sessionsURL: https://kaddie-sessions.kaddie-system.svc:8443
toolsURL: https://kaddie-tools.kaddie-system.svc:8443
`

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestConfigDefaultsAndRefusals(t *testing.T) {
	cfg, err := app.LoadConfig(writeConfig(t, validConfig))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Listen != ":8443" || cfg.MetricsListen != ":9090" || cfg.MaxConcurrentPreviews != 8 || cfg.InboxRefreshSeconds != 30 {
		t.Errorf("defaults = %+v", cfg)
	}

	tests := []struct{ name, config, want string }{
		{"missing issuer", "oidc:\n  clientID: x\nsessionsURL: https://s\n", "oidc.issuer"},
		{"issuer not a URL", "oidc:\n  issuer: issuer.example.com\n  clientID: x\nsessionsURL: https://s\n", "oidc.issuer"},
		{"missing client ID", "oidc:\n  issuer: https://i\nsessionsURL: https://s\n", "oidc.clientID"},
		{"missing sessions URL", "oidc:\n  issuer: https://i\n  clientID: x\n", "sessionsURL"},
		{"missing tools URL", "oidc:\n  issuer: https://i\n  clientID: x\nsessionsURL: https://s\n", "toolsURL"},
		{"half a TLS pair", validConfig + "tls:\n  keyFile: \"\"\n", "tls"},
		{"no previews", validConfig + "maxConcurrentPreviews: 0\n", "maxConcurrentPreviews"},
		{"same listeners", validConfig + "listen: :9090\n", "metricsListen"},
		{"unknown key", validConfig + "surprise: true\n", "surprise"},
		{"token storage", "oidc:\n  issuer: https://i\n  clientID: x\n  tokenStorage: memory\nsessionsURL: https://s\n", "tokenStorage"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := app.LoadConfig(writeConfig(t, tt.config))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want one naming %q", err, tt.want)
			}
		})
	}
	if _, err := app.LoadConfig(writeConfig(t, validConfig+"tls:\n  certFile: \"\"\n  keyFile: \"\"\n")); err != nil {
		t.Errorf("an empty TLS pair, for an ingress that terminates TLS, is refused: %v", err)
	}
	if _, err := app.LoadConfig(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Fatal("a missing file is accepted")
	}
}

func build(t *testing.T, logs io.Writer) http.Handler {
	t.Helper()
	cfg, err := app.LoadConfig(writeConfig(t, validConfig))
	if err != nil {
		t.Fatal(err)
	}
	web := fstest.MapFS{"index.html": {Data: []byte("<!doctype html>spa")}}
	srv, err := app.Build(cfg, app.Flags{KubeAPIServer: "https://kube.example.com", KubeCAFile: "/ca"}, web, slog.New(slog.NewJSONHandler(logs, nil)))
	if err != nil {
		t.Fatal(err)
	}
	return srv.Handler()
}

func TestHeadersOnSPAAndAPI(t *testing.T) {
	h := build(t, io.Discard)
	for _, target := range []string{"/", "/sessions/x", "/api/config", "/api/whoami", "/api/nope"} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, target, nil))
		csp := rec.Header().Get("Content-Security-Policy")
		if !strings.Contains(csp, "form-action 'self' https://issuer.example.com;") || strings.Contains(csp, "unsafe-") {
			t.Errorf("%s: CSP = %q", target, csp)
		}
		if rec.Header().Get("Referrer-Policy") != "no-referrer" || rec.Header().Get("X-Content-Type-Options") != "nosniff" {
			t.Errorf("%s: missing Referrer-Policy or X-Content-Type-Options", target)
		}
	}
}

func TestConfigEndpointEchoesConfigWithoutSecrets(t *testing.T) {
	rec := httptest.NewRecorder()
	build(t, io.Discard).ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/api/config", nil))
	var got map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got["issuer"] != "https://issuer.example.com" || got["clientID"] != "kaddie-ui" || got["maxConcurrentPreviews"] != float64(8) {
		t.Errorf("/api/config = %v", got)
	}
	if _, ok := got["tokenStorage"]; ok {
		t.Error("/api/config still carries tokenStorage")
	}
	for k := range got {
		if strings.Contains(strings.ToLower(k), "secret") {
			t.Errorf("/api/config carries %q", k)
		}
	}
}

func TestLogsNeverHoldCredentialsBodiesOrCodes(t *testing.T) {
	var logs bytes.Buffer
	h := build(t, &logs)
	const (
		bearer    = "Bearer eyJ-secret-kube-token"
		assertion = "assertion-secret-payload"
		body      = `{"code":"body-secret-code","refreshToken":"body-secret-refresh"}`
		query     = "code=query-secret-code&state=query-secret-state"
	)
	for _, rt := range []struct{ method, target string }{
		{"POST", "/api/auth/callback"},
		{"GET", "/api/sessions"},
		{"GET", "/api/nope?" + query},
		{"GET", "/auth/callback?" + query},
		{"GET", "/api/k8s/api/v1/namespaces?" + query},
	} {
		req := httptest.NewRequest(rt.method, rt.target, strings.NewReader(body))
		req.Header.Set("Authorization", bearer)
		req.Header.Set("Kaddie-Assertion", assertion)
		h.ServeHTTP(httptest.NewRecorder(), req)
	}
	out := logs.String()
	if !strings.Contains(out, `"route"`) || !strings.Contains(out, `"status"`) {
		t.Fatalf("no request line was logged:\n%s", out)
	}
	for _, secret := range []string{"eyJ-secret", "Bearer", "assertion-secret", "Kaddie-Assertion", "Authorization", "body-secret", "query-secret", "code=", "refreshToken"} {
		if strings.Contains(out, secret) {
			t.Errorf("log holds %q:\n%s", secret, out)
		}
	}
}
