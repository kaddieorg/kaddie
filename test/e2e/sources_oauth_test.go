//go:build e2e

package e2e

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/test/mocks/mcp"
)

// OAuth 2 client credentials for tool sources (kaddie-tools tab §8.5, TT20):
// an http and an mcp source against one TLS mock that is their API, their MCP
// server and their token endpoint, and that requires the sources' client
// certificate on every connection.

const (
	oauthMock   = "kaddie-mockoauth"
	oauthDNS    = oauthMock + ".kaddie-system.svc"
	oauthSecret = "tools-e2e-oauth"
	// canaryClientSecret needs form-encoding, and must never show up in a
	// log or a metric.
	canaryClientSecret = "e2e-canary client+secret %3a41"
	oauthClientID      = "e2e-oauth:client"
)

func oauthMockConfig(o mcp.OAuth) mcp.Config {
	return mcp.Config{
		ServerInfo: mcp.ServerInfo{Name: "e2e-oauth-mock", Version: "1.0.0"},
		Tools:      []mcp.Tool{{Name: "lookup", Description: "Look up one record.", Result: mcp.Result{Text: []string{"record found"}}}},
		Routes:     []mcp.Route{{Path: "/api/status", ContentType: "application/json", Body: `{"status":"ok"}`}},
		Auth:       mcp.Auth{ClientCN: clientCN},
		OAuth:      &o,
	}
}

func oauthValues() string {
	source := func(name, typ, path, tools string) string {
		return fmt.Sprintf(`    - name: %s
      type: %s
      url: https://%s:%d%s
      secret: %s
      auth:
        type: oauth2
        keys: { clientId: clientId, clientSecret: clientSecret }
        oauth2:
          tokenUrl: https://%s:%d%s
          scopes: [metrics_read, logs_read]
      tls: { caSecret: tools-e2e-oauth-ca, clientCertSecret: tools-e2e-oauth-client }
%s`, name, typ, oauthDNS, mcpTLSPort, path, oauthSecret, oauthDNS, mcpTLSPort, mcp.DefaultTokenPath, tools)
	}
	return "tools:\n  sources:\n" +
		source("oauthapi", "http", "/api", "      tools:\n"+httpTool("status", "/status")) +
		source("oauthmcp", "mcp", "/mcp", "")
}

func oauthSecretObj(clientSecret string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: oauthSecret, Namespace: systemNamespace},
		StringData: map[string]string{"clientId": oauthClientID, "clientSecret": clientSecret}}
}

func TestTT20_OAuth2ClientCredentialsSources(t *testing.T) {
	image := splitImageRef(t, mockMCPImageEnv)
	values := filepath.Join(t.TempDir(), "oauth.yaml")
	if err := os.WriteFile(values, []byte(oauthValues()), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		for _, name := range []string{oauthSecret, "tools-e2e-oauth-ca", "tools-e2e-oauth-client", oauthMock + "-tls"} {
			deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: systemNamespace}})
		}
	})
	// The token endpoint starts failing, so no source has had a token yet.
	script := mcp.OAuth{ClientID: oauthClientID, ClientSecret: canaryClientSecret, ExpiresIn: 3600}
	failing := script
	failing.Fail = 503
	s := installAgentStack(t, stackOption{
		helm:      []string{"-f", values},
		caServers: []caServer{{deploy: oauthMock, dns: oauthDNS, port: mcpTLSPort, clientSecret: "tools-e2e-oauth-client"}},
		onceSecretsExist: []func(*testing.T, *testCA){func(t *testing.T, ca *testCA) {
			upsertSecret(t, oauthSecretObj(canaryClientSecret))
			upsertSecret(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "tools-e2e-oauth-ca", Namespace: systemNamespace}, StringData: map[string]string{"ca.crt": string(ca.pem)}})
			ca.client(t, "tools-e2e-oauth-client", clientCN)
			ca.serving(t, oauthMock+"-tls", oauthDNS)
			deployMockMCP(t, image, oauthMock, oauthMockConfig(failing), oauthMock+"-tls")
			waitRolledOut(t, oauthMock)
			kubectl(t, "-n", systemNamespace, "rollout", "restart", "deploy/"+toolsService)
		}},
	})
	mock := &mcp.Client{URL: "http://" + portForward(t, "svc/"+oauthMock, mcpAdminPort)}
	tools := newToolsAPI(t, s.caPEM)

	setScript := func(o mcp.OAuth) {
		t.Helper()
		if err := mock.SetOAuth(ctx, o); err != nil {
			t.Fatal(err)
		}
	}
	revoke := func() {
		t.Helper()
		if err := mock.RevokeTokens(ctx); err != nil {
			t.Fatal(err)
		}
	}
	up := func(source string) float64 {
		return tools.metric(t, "kaddie_tools_source_up", map[string]string{"source": source})
	}
	listed := func() (statusTool, lookup bool) {
		c := tools.catalog(t)
		_, statusTool = toolByWire(c, "oauthapi__status")
		_, lookup = toolByWire(c, "oauthmcp__lookup")
		return statusTool, lookup
	}
	callBoth := func() {
		t.Helper()
		if res := tools.mustCall(t, "oauthapi__status", struct{}{}); res.Content != `{"status":"ok"}` {
			t.Fatalf("oauthapi__status = %q", res.Content)
		}
		if res := tools.mustCall(t, "oauthmcp__lookup", struct{}{}); res.Content != "record found" {
			t.Fatalf("oauthmcp__lookup = %q", res.Content)
		}
	}
	tokenRequests := func() []mcp.Request { return requestsUnder(mcpRequests(t, mock), mcp.DefaultTokenPath) }

	// Never had a token: out of the catalog, and says why.
	waitFor(t, 2*time.Minute, "both sources to be TokenRequestFailed", func() bool {
		c := tools.catalog(t)
		return unavailableReason(c, "oauthapi", "") == api.AvailTokenRequestFailed &&
			unavailableReason(c, "oauthmcp", "") == api.AvailTokenRequestFailed &&
			len(tokenRequests()) >= 2
	})
	if a, b := listed(); a || b || up("oauthapi") != 0 || up("oauthmcp") != 0 {
		t.Fatalf("tools listed %v %v, source_up %v %v with no token", a, b, up("oauthapi"), up("oauthmcp"))
	}

	// The endpoint recovers: both come up with no call and no restart. The
	// backoff is at most 5 minutes.
	setScript(script)
	waitFor(t, 6*time.Minute, "both sources to be served", func() bool {
		a, b := listed()
		return a && b && up("oauthapi") == 1 && up("oauthmcp") == 1
	})
	mcpReset(t, mock)
	callBoth()
	callBoth()
	if n := len(tokenRequests()); n != 0 {
		t.Errorf("%d token requests for calls with a cached token", n)
	}

	// Revocation: one refresh per source and one retry.
	revoke()
	callBoth()
	reqs := tokenRequests()
	if len(reqs) != 2 {
		t.Errorf("%d token requests after revocation, want one per source", len(reqs))
	}
	for _, r := range reqs {
		if r.ClientCN != clientCN {
			t.Errorf("the token endpoint saw client certificate %q", r.ClientCN)
		}
	}

	// Expiry: a token is cached until 60 s before it expires.
	short := script
	short.ExpiresIn = 65
	setScript(short)
	revoke()
	callBoth()
	mcpReset(t, mock)
	time.Sleep(6 * time.Second)
	callBoth()
	if n := len(tokenRequests()); n < 2 {
		t.Errorf("%d token requests 6 s after tokens that live 65 s, want one per source", n)
	}
	for _, r := range mcpRequests(t, mock) {
		if r.Status == 401 {
			t.Errorf("a request met an expired token: %s %s", r.Method, r.Path)
		}
	}

	// An outage after serving: the tools stay, calls say what is wrong, and
	// source_up drops.
	outage := script
	outage.Fail = 500
	setScript(outage)
	revoke()
	for wire, source := range map[string]string{"oauthapi__status": "oauthapi", "oauthmcp__lookup": "oauthmcp"} {
		_, e := tools.call(t, wire, struct{}{})
		want := "kaddie-tools could not get an access token for source " + source + " from its token endpoint, so its tools don't work until that recovers"
		if e == nil || e.Reason != api.ReasonSourceUnavailable || e.Details["reason"] != api.AvailTokenRequestFailed || e.Message != want {
			t.Fatalf("%s during the outage: %#v", wire, e)
		}
		waitFor(t, 30*time.Second, source+" source_up 0", func() bool { return up(source) == 0 })
	}
	if a, b := listed(); !a || !b {
		t.Errorf("tools left the catalog during the outage: http %v, mcp %v", a, b)
	}
	setScript(script)
	waitFor(t, 6*time.Minute, "both sources to recover", func() bool { return up("oauthapi") == 1 && up("oauthmcp") == 1 })
	callBoth()

	// A rotated client secret is used without a restart.
	rotated := script
	rotated.ClientSecret = canaryClientSecret + "-rotated"
	setScript(rotated)
	mcpReset(t, mock)
	upsertSecret(t, oauthSecretObj(rotated.ClientSecret))
	waitFor(t, 3*time.Minute, "a token request with the rotated secret", func() bool {
		revoke()
		_, e := tools.call(t, "oauthapi__status", struct{}{})
		return e == nil
	})
	callBoth()

	logs := rawLogs(t, toolsService)
	for _, secret := range []string{canaryClientSecret, "mock-token-", "do-not-repeat"} {
		if strings.Contains(logs, secret) || strings.Contains(tools.scrape(t), secret) {
			t.Errorf("%q shows up in kaddie-tools' log or metrics", secret)
		}
	}
}
