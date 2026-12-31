package config_test

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/tools/config"
)

// chartConfig is what the chart renders into config.yaml from values.yaml
// (templates/kaddie-tools/_helpers.tpl).
func chartConfig(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "charts", "kaddie", "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Proposals map[string]any `json:"proposals"`
		Tools     map[string]any `json:"tools"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"defaults":  values.Tools["defaults"],
		"sources":   values.Tools["sources"],
		"proposals": map[string]any{"expirySeconds": values.Proposals["expirySeconds"]},
	}
}

func parse(t *testing.T, doc string) (*config.Config, error) {
	t.Helper()
	return config.Parse([]byte(doc))
}

func mustParse(t *testing.T, doc string) *config.Config {
	t.Helper()
	c, err := parse(t, doc)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestParse_AcceptsWhatTheChartRenders(t *testing.T) {
	b, err := yaml.Marshal(chartConfig(t))
	if err != nil {
		t.Fatal(err)
	}
	c, err := config.Parse(b)
	if err != nil {
		t.Fatalf("the chart's default config is refused: %v", err)
	}
	want := config.Limits{Timeout: 10 * time.Second, MaxConcurrent: 4, CallsPerMinute: 60, MaxResultBytes: 65536, MaxResponseBytes: 8388608, MaxArgumentBytes: 16384}
	if c.Defaults != want || c.ClusterDomain != "cluster.local" || c.Proposals.Expiry != 0 {
		t.Fatalf("config = %+v", c)
	}
}

func TestParse_EmptyFileIsTheDefaults(t *testing.T) {
	c := mustParse(t, "")
	if c.Defaults.MaxResultBytes != 65536 || len(c.Sources) != 1 || c.Sources[0].Name != "git" {
		t.Fatalf("config = %+v", c)
	}
}

// full is the contract's shape: both source types with every field.
const full = `
clusterDomain: cluster.local
defaults: { limits: { timeout: 10s, maxConcurrent: 4, callsPerMinute: 60, maxResultBytes: 65536, maxResponseBytes: 8388608, maxArgumentBytes: 16384 } }
proposals: { expirySeconds: 3600 }
sources:
  - name: catalog
    type: http
    enabled: true
    url: https://catalog.internal/api
    secret: catalog-api
    auth: { type: none }
    headers: { X-API-Key: { secretKey: apiKey }, X-Client: { value: kaddie } }
    tls:
      caSecret: catalog-ca
      clientCertSecret: catalog-client
    limits: { timeout: 15s, maxConcurrent: 2, callsPerMinute: 30, maxResultBytes: 131072, maxResponseBytes: 1048576, maxArgumentBytes: 4096 }
    tools:
      - name: get_service_owner
        description: Find the owning team, on-call rotation and runbook URL for a service.
        inputs:
          service: { type: string, maxLength: 63, pattern: "^[a-z0-9-]+$" }
          env: { type: string, enum: [prod, staging], default: prod }
          tags: { type: array, items: { type: string }, maxItems: 5 }
        required: [service]
        request:
          path: /services/{service}
          pathParams: { service: { input: service } }
          queryParams: { view: { value: owners }, env: { input: env }, "tag[]": { input: tags } }
  - name: grafana
    type: mcp
    enabled: false
    url: http://grafana-mcp.monitoring.svc:8000/mcp
    secret: grafana
    tls: { caConfigMap: internal-ca }
    auth: { type: bearer, keys: { token: token } }
    limits: { timeout: 10s, maxConcurrent: 4, callsPerMinute: 60, maxResultBytes: 65536, maxResponseBytes: 8388608, maxArgumentBytes: 16384 }
    tools:
      - name: query_loki_logs
        inputs: { logql: { maxLength: 2000 }, limit: { maximum: 500 } }
      - name: search_dashboards
        description: Search Grafana dashboards by title.
`

func TestParse_TheContractShape(t *testing.T) {
	c := mustParse(t, full)
	if c.Proposals.Expiry != time.Hour || len(c.Sources) != 3 {
		t.Fatalf("config = %+v", c)
	}
	cat, graf := c.Sources[0], c.Sources[1]
	if cat.Type != config.TypeHTTP || !cat.Enabled || cat.URL.String() != "https://catalog.internal/api" || cat.Limits.Timeout != 15*time.Second || cat.Limits.MaxResultBytes != 131072 {
		t.Errorf("catalog = %+v", cat)
	}
	if cat.Headers["X-API-Key"].SecretKey != "apiKey" || *cat.Headers["X-Client"].Value != "kaddie" {
		t.Errorf("catalog headers = %+v", cat.Headers)
	}
	root := "/var/run/secrets/kaddie/sources/"
	if cat.SecretDir != root+"catalog" || cat.TLS != (config.TLS{CAFile: root + "catalog-ca/ca.crt", ClientCertDir: root + "catalog-client"}) {
		t.Errorf("catalog mounts = %q %+v", cat.SecretDir, cat.TLS)
	}
	if graf.SecretDir != root+"grafana" || graf.TLS != (config.TLS{CAFile: root + "grafana-ca/ca.crt"}) {
		t.Errorf("grafana mounts = %q %+v", graf.SecretDir, graf.TLS)
	}
	if len(c.Invalid) != 0 {
		t.Errorf("invalid = %+v", c.Invalid)
	}
	tool := cat.Tools[0]
	if tool.Request.PathParams["service"].Input != "service" || *tool.Request.QueryParams["view"].Value != "owners" || tool.Request.QueryParams["tag[]"].Input != "tags" {
		t.Errorf("request = %+v", tool.Request)
	}
	if graf.Type != config.TypeMCP || graf.Enabled || graf.Auth.Type != config.AuthBearer || graf.Auth.Keys["token"] != "token" || len(graf.Tools) != 2 || graf.Tools[1].Description == "" {
		t.Errorf("grafana = %+v", graf)
	}
}

func TestParse_SourceLimitsInheritTheDefaults(t *testing.T) {
	c := mustParse(t, `
defaults: { limits: { timeout: 20s, callsPerMinute: 10 } }
sources:
  - { name: a, type: mcp, url: https://a.example, limits: { maxConcurrent: 1 } }
`)
	got := c.Sources[0].Limits
	if got.Timeout != 20*time.Second || got.CallsPerMinute != 10 || got.MaxConcurrent != 1 || got.MaxResultBytes != 65536 {
		t.Fatalf("limits = %+v", got)
	}
	if !c.Sources[0].Enabled || c.Sources[0].Auth.Type != config.AuthNone || c.Sources[0].SecretDir != "" || c.Sources[0].TLS != (config.TLS{}) {
		t.Fatalf("source = %+v", c.Sources[0])
	}
}

// httpTool is a valid http source whose one tool's fields the cases replace.
func httpSource(tool string) string {
	return `
sources:
  - name: cat
    type: http
    url: https://cat.example
    tools:
      - ` + tool
}

// httpInputCase is an http source whose one tool has the input q.
func httpInputCase(input string) string {
	return httpSource(`{ name: get, description: "Returns the owner of one service by name.", inputs: { q: ` + input + ` }, request: { path: "/s", queryParams: { q: { input: q } } } }`)
}

// mcpOverlayCase is an mcp source whose one override overlays q.
func mcpOverlayCase(overlay string) string {
	return `sources: [ { name: a, type: mcp, url: "https://a.example", tools: [ { name: t, inputs: { q: ` + overlay + ` } } ] } ]`
}

const okTool = `{ name: get, description: "Returns the owner of one service by name.", inputs: { svc: { type: string } }, required: [svc], request: { path: "/s/{svc}", pathParams: { svc: { input: svc } } } }`

func TestTT5_FileErrorsNameTheKey(t *testing.T) {
	tests := []struct {
		name, doc, path, want string
	}{
		{"unknown top-level key", `surprise: true`, "surprise", "not a known key"},
		{"unknown nested key", `defaults: { limits: { timout: 5s } }`, "defaults.limits.timout", "not a known key"},
		{"wrong type", `defaults: { limits: { maxConcurrent: four } }`, "defaults.limits.maxConcurrent", "int"},
		{"duplicate key", "proposals: {expirySeconds: 1}\nproposals: {expirySeconds: 2}", "(file)", "already set"},
		{"timeout not a duration", `defaults: { limits: { timeout: ten } }`, "defaults.limits.timeout", "duration"},
		{"timeout not positive", `defaults: { limits: { timeout: 0s } }`, "defaults.limits.timeout", "positive"},
		{"no concurrency", `defaults: { limits: { maxConcurrent: 0 } }`, "defaults.limits.maxConcurrent", "at least 1"},
		{"no rate", `defaults: { limits: { callsPerMinute: 0 } }`, "defaults.limits.callsPerMinute", "at least 1"},
		{"result cap under the marker", `defaults: { limits: { maxResultBytes: 100 } }`, "defaults.limits.maxResultBytes", "at least 1024"},
		{"no response cap", `defaults: { limits: { maxResponseBytes: 0 } }`, "defaults.limits.maxResponseBytes", "at least 1"},
		{"no argument cap", `defaults: { limits: { maxArgumentBytes: 0 } }`, "defaults.limits.maxArgumentBytes", "at least 1"},
		{"negative expiry", `proposals: { expirySeconds: -1 }`, "proposals.expirySeconds", "negative"},
		{"bad cluster domain", `clusterDomain: "Cluster Local"`, "clusterDomain", "DNS name"},
		{"sources not a list", `sources: { a: { type: mcp } }`, "sources", "must be a list"},
		{"not a mapping", `[ 1, 2 ]`, "(file)", "mapping"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := parse(t, tt.doc)
			var ce *config.Error
			if !errors.As(err, &ce) {
				t.Fatalf("err = %v, want a *config.Error", err)
			}
			if ce.Path != tt.path || !strings.Contains(ce.Error(), tt.want) {
				t.Errorf("err = %q at %q, want %q naming %q", ce.Error(), ce.Path, tt.want, tt.path)
			}
		})
	}
}

// withSibling adds a valid source after the doc's sources.
func withSibling(t *testing.T, doc string) string {
	t.Helper()
	var m map[string]any
	if err := yaml.Unmarshal([]byte(doc), &m); err != nil {
		t.Fatal(err)
	}
	sources, _ := m["sources"].([]any)
	m["sources"] = append(sources, map[string]any{"name": "sibling", "type": "mcp", "url": "https://sibling.example"})
	b, err := yaml.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

// invalid parses doc and returns what it says of each invalid source, as
// "name path: problem", and the names of the valid ones. The git source, which
// every config has, isn't among them.
func invalid(t *testing.T, doc string) (bad []string, ok []string) {
	t.Helper()
	c, err := parse(t, doc)
	if err != nil {
		t.Fatalf("a source error failed the file: %v", err)
	}
	for _, inv := range c.Invalid {
		if inv.Err == nil || inv.Index < 0 {
			t.Fatalf("invalid = %+v", inv)
		}
		bad = append(bad, inv.Name+" "+inv.Err.Path+": "+inv.Err.Problem)
	}
	for _, s := range c.Sources {
		if s.Name != config.GitName {
			ok = append(ok, s.Name)
		}
	}
	return bad, ok
}

func TestTT5_ASourceErrorMakesOnlyThatSourceInvalid(t *testing.T) {
	tests := []struct {
		name, doc, path, want string
	}{
		{"unknown source key", `sources: [ { name: a, type: mcp, url: "https://a.example", secretDir: /var/run/secrets/kaddie/sources/a } ]`, "sources[0].secretDir", "not a known key"},
		{"credentialsSecret alias", `sources: [ { name: a, type: mcp, url: "https://a.example", credentialsSecret: x } ]`, "sources[0].credentialsSecret", "not a known key"},
		{"wrong type in a list", `sources: [ { name: a, type: mcp, url: "https://a.example", enabled: maybe } ]`, "sources[0].enabled", "bool"},
		{"source limit", `sources: [ { name: a, type: mcp, url: "https://a.example", limits: { timeout: -1s } } ]`, "sources[0].limits.timeout", "positive"},
		{"bad source name", `sources: [ { name: Grafana_1, type: mcp, url: "https://a.example" } ]`, "sources[0].name", "must match"},
		{"source name ending in -", `sources: [ { name: a-, type: mcp, url: "https://a.example" } ]`, "sources[0].name", "not ending in -"},
		{"source name too long", `sources: [ { name: abcdefghijklmnopqrstuvwxy, type: mcp, url: "https://a.example" } ]`, "sources[0].name", "must match"},
		{"unknown type", `sources: [ { name: a, type: ftp, url: "https://a.example" } ]`, "sources[0].type", "mcp, http or git"},
		{"prometheus withdrawn", `sources: [ { name: a, type: prometheus, url: "https://a.example" } ]`, "sources[0].type", "http source"},
		{"no url", `sources: [ { name: a, type: mcp } ]`, "sources[0].url", "required"},
		{"not a url scheme", `sources: [ { name: a, type: mcp, url: "ftp://a.example" } ]`, "sources[0].url", "https://"},
		{"no host", `sources: [ { name: a, type: mcp, url: "https:///x" } ]`, "sources[0].url", "no host"},
		{"userinfo", `sources: [ { name: a, type: mcp, url: "https://u:p@a.example" } ]`, "sources[0].url", "userinfo"},
		{"query", `sources: [ { name: a, type: mcp, url: "https://a.example/x?y=1" } ]`, "sources[0].url", "query"},
		{"fragment", `sources: [ { name: a, type: mcp, url: "https://a.example/x#y" } ]`, "sources[0].url", "fragment"},
		{"port over 65535", `sources: [ { name: a, type: mcp, url: "https://a.example:9999999/mcp" } ]`, "sources[0].url", "1 to 65535"},
		{"port 0", `sources: [ { name: a, type: mcp, url: "https://a.example:0" } ]`, "sources[0].url", "1 to 65535"},
		{"empty port", `sources: [ { name: a, type: mcp, url: "https://a.example:/mcp" } ]`, "sources[0].url", "1 to 65535"},
		{"underscore in the host", `sources: [ { name: a, type: mcp, url: "https://g_x.example.com/mcp" } ]`, "sources[0].url", "DNS name or an IP"},
		{"host ending in -", `sources: [ { name: a, type: mcp, url: "https://a-.example.com" } ]`, "sources[0].url", "DNS name or an IP"},
		{"escaped host", `sources: [ { name: a, type: mcp, url: "https://a%2eexample.com" } ]`, "sources[0].url", ""},
		{"bracketed host that isn't IPv6", `sources: [ { name: a, type: mcp, url: "https://[10.0.0.1]/" } ]`, "sources[0].url", ""},
		{"space in the path", `sources: [ { name: a, type: mcp, url: "https://a.example/m cp" } ]`, "sources[0].url", "whitespace"},
		{"tab in the path", "sources: [ { name: a, type: mcp, url: \"https://a.example/m\\tcp\" } ]", "sources[0].url", "whitespace"},
		{"no-break space in the path", "sources: [ { name: a, type: mcp, url: \"https://a.example/m\u00a0cp\" } ]", "sources[0].url", "whitespace"},
		{"TT14 http outside the cluster", `sources: [ { name: a, type: mcp, url: "http://grafana.example.com/mcp" } ]`, "sources[0].url", "outside the cluster"},
		{"http to another cluster domain", `sources: [ { name: a, type: mcp, url: "http://g.monitoring.svc.other.local/mcp" } ]`, "sources[0].url", "outside the cluster"},
		{"oauth2 without its block", oauthSource(``), "sources[0].auth.oauth2", "required"},
		{"oauth2 block on bearer", `sources: [ { name: a, type: mcp, url: "https://a.example", secret: a, auth: { type: bearer, keys: { token: t }, oauth2: { tokenUrl: "https://idp.example/t" } } } ]`, "sources[0].auth.oauth2", "only for"},
		{"oauth2 block on no auth", `sources: [ { name: a, type: mcp, url: "https://a.example", auth: { oauth2: { tokenUrl: "https://idp.example/t" } } } ]`, "sources[0].auth.oauth2", "only for"},
		{"oauth2 without tokenUrl", oauthSource(`, oauth2: {}`), "sources[0].auth.oauth2.tokenUrl", "required"},
		{"TT14 http tokenUrl", oauthSource(`, oauth2: { tokenUrl: "http://idp.example/token" }`), "sources[0].auth.oauth2.tokenUrl", "https://"},
		{"TT14 http tokenUrl in the cluster", oauthSource(`, oauth2: { tokenUrl: "http://idp.auth.svc/token" }`), "sources[0].auth.oauth2.tokenUrl", "https://"},
		{"tokenUrl with userinfo", oauthSource(`, oauth2: { tokenUrl: "https://u:p@idp.example/token" }`), "sources[0].auth.oauth2.tokenUrl", "userinfo"},
		{"tokenUrl with a fragment", oauthSource(`, oauth2: { tokenUrl: "https://idp.example/token#x" }`), "sources[0].auth.oauth2.tokenUrl", "fragment"},
		{"tokenUrl without a host", oauthSource(`, oauth2: { tokenUrl: "https:///token" }`), "sources[0].auth.oauth2.tokenUrl", "host"},
		{"two scopes in one entry", oauthSource(`, oauth2: { tokenUrl: "https://idp.example/t", scopes: [ "a b" ] }`), "sources[0].auth.oauth2.scopes[0]", "scope"},
		{"unknown clientAuth", oauthSource(`, oauth2: { tokenUrl: "https://idp.example/t", clientAuth: jwt }`), "sources[0].auth.oauth2.clientAuth", "basic or post"},
		{"unknown oauth2 key", oauthSource(`, oauth2: { tokenUrl: "https://idp.example/t", resource: x }`), "sources[0].auth.oauth2.resource", "not a known key"},
		{"oauth2 without clientSecret", `sources: [ { name: a, type: mcp, url: "https://a.example", secret: a, auth: { type: oauth2, keys: { clientId: id }, oauth2: { tokenUrl: "https://idp.example/t" } } } ]`, "sources[0].auth.keys", "clientId and clientSecret"},
		{"unknown auth", `sources: [ { name: a, type: mcp, url: "https://a.example", auth: { type: digest } } ]`, "sources[0].auth.type", "none, bearer, basic or oauth2"},
		{"bearer without token key", `sources: [ { name: a, type: mcp, url: "https://a.example", secret: a, auth: { type: bearer, keys: { password: p } } } ]`, "sources[0].auth.keys", "token"},
		{"basic missing password", `sources: [ { name: a, type: mcp, url: "https://a.example", secret: a, auth: { type: basic, keys: { username: u } } } ]`, "sources[0].auth.keys", "password and username"},
		{"none with keys", `sources: [ { name: a, type: mcp, url: "https://a.example", auth: { type: none, keys: { token: t } } } ]`, "sources[0].auth.keys", "no keys"},
		{"auth key without a secret", `sources: [ { name: a, type: mcp, url: "https://a.example", auth: { type: bearer, keys: { token: token } } } ]`, "sources[0].auth.keys.token", "no secret"},
		{"bad secret key name", `sources: [ { name: a, type: mcp, url: "https://a.example", secret: a, auth: { type: bearer, keys: { token: "a/b" } } } ]`, "sources[0].auth.keys.token", "Secret key name"},
		{"Authorization header", `sources: [ { name: a, type: mcp, url: "https://a.example", headers: { authorization: { value: x } } } ]`, "sources[0].headers.authorization", "auth"},
		{"Host header", `sources: [ { name: a, type: mcp, url: "https://a.example", headers: { Host: { value: x } } } ]`, "sources[0].headers.Host", "may not"},
		{"Content-Length header", `sources: [ { name: a, type: mcp, url: "https://a.example", headers: { Content-Length: { value: "1" } } } ]`, "sources[0].headers.Content-Length", "may not"},
		{"Transfer-Encoding header", `sources: [ { name: a, type: mcp, url: "https://a.example", headers: { Transfer-Encoding: { value: x } } } ]`, "sources[0].headers.Transfer-Encoding", "may not"},
		{"Connection header", `sources: [ { name: a, type: mcp, url: "https://a.example", headers: { Connection: { value: x } } } ]`, "sources[0].headers.Connection", "may not"},
		{"Mcp header", `sources: [ { name: a, type: mcp, url: "https://a.example", headers: { MCP-Session-Id: { value: x } } } ]`, "sources[0].headers.MCP-Session-Id", "Mcp-*"},
		{"header with both", `sources: [ { name: a, type: mcp, url: "https://a.example", secret: a, headers: { X-A: { value: x, secretKey: k } } } ]`, "sources[0].headers.X-A", "exactly one"},
		{"header with neither", `sources: [ { name: a, type: mcp, url: "https://a.example", headers: { X-A: {} } } ]`, "sources[0].headers.X-A", "exactly one"},
		{"header secret without a secret", `sources: [ { name: a, type: mcp, url: "https://a.example", headers: { X-A: { secretKey: k } } } ]`, "sources[0].headers.X-A.secretKey", "no secret"},
		{"header value with newline", `sources: [ { name: a, type: mcp, url: "https://a.example", headers: { X-A: { value: "a\nb" } } } ]`, "sources[0].headers.X-A.value", "control"},
		{"bad header name", `sources: [ { name: a, type: mcp, url: "https://a.example", headers: { "X A": { value: x } } } ]`, "sources[0].headers.X A", "header name"},
		{"mcp override with request", `sources: [ { name: a, type: mcp, url: "https://a.example", tools: [ { name: t, request: { path: /x } } ] } ]`, "sources[0].tools[0].request", "only for http tools"},
		{"mcp override with required", `sources: [ { name: a, type: mcp, url: "https://a.example", tools: [ { name: t, required: [x] } ] } ]`, "sources[0].tools[0].required", "only for http tools"},
		{"mcp override without a name", `sources: [ { name: a, type: mcp, url: "https://a.example", tools: [ { description: x } ] } ]`, "sources[0].tools[0].name", "required"},
		{"mcp overrides naming one tool twice", `sources: [ { name: a, type: mcp, url: "https://a.example", tools: [ { name: t }, { name: t } ] } ]`, "sources[0].tools[1].name", "unique"},
		{"http short description", httpSource(`{ name: get, description: "Too short.", request: { path: /x } }`), "sources[0].tools[0].description", "at least 20"},
		{"http without a request", httpSource(`{ name: get, description: "Returns the owner of one service by name." }`), "sources[0].tools[0].request", "required"},
		{"http without a name", httpSource(`{ description: "Returns the owner of one service by name.", request: { path: /x } }`), "sources[0].tools[0].name", "required"},
		{"TT5 placeholder without a pathParams entry", httpSource(`{ name: get, description: "Returns the owner of one service by name.", inputs: { svc: { type: string } }, required: [svc], request: { path: "/s/{svc}", queryParams: { s: { input: svc } } } }`), "sources[0].tools[0].request.pathParams", "{svc}"},
		{"pathParams entry not in the path", httpSource(`{ name: get, description: "Returns the owner of one service by name.", inputs: { svc: { type: string } }, required: [svc], request: { path: "/s", pathParams: { svc: { input: svc } } } }`), "sources[0].tools[0].request.pathParams.svc", "no placeholder"},
		{"path input not required", httpSource(`{ name: get, description: "Returns the owner of one service by name.", inputs: { svc: { type: string } }, request: { path: "/s/{svc}", pathParams: { svc: { input: svc } } } }`), "sources[0].tools[0].request.pathParams.svc.input", "required"},
		{"array in a path segment", httpSource(`{ name: get, description: "Returns the owner of one service by name.", inputs: { svc: { type: array, items: { type: string }, maxItems: 2 } }, required: [svc], request: { path: "/s/{svc}", pathParams: { svc: { input: svc } } } }`), "sources[0].tools[0].request.pathParams.svc.input", "array"},
		{"empty path constant", httpSource(`{ name: get, description: "Returns the owner of one service by name.", request: { path: "/s/{svc}", pathParams: { svc: { value: "" } } } }`), "sources[0].tools[0].request.pathParams.svc.value", `""`},
		{"dot path constant", httpSource(`{ name: get, description: "Returns the owner of one service by name.", request: { path: "/s/{svc}", pathParams: { svc: { value: "." } } } }`), "sources[0].tools[0].request.pathParams.svc.value", `"."`},
		{"dot-dot path constant", httpSource(`{ name: get, description: "Returns the owner of one service by name.", request: { path: "/s/{svc}", pathParams: { svc: { value: ".." } } } }`), "sources[0].tools[0].request.pathParams.svc.value", `".."`},
		{"unused input", httpSource(`{ name: get, description: "Returns the owner of one service by name.", inputs: { svc: { type: string }, extra: { type: string } }, required: [svc], request: { path: "/s/{svc}", pathParams: { svc: { input: svc } } } }`), "sources[0].tools[0].inputs.extra", "not used"},
		{"undeclared reference", httpSource(`{ name: get, description: "Returns the owner of one service by name.", request: { path: "/s", queryParams: { q: { input: nope } } } }`), "sources[0].tools[0].request.queryParams.q.input", "not one of the tool's inputs"},
		{"ref with both", httpSource(`{ name: get, description: "Returns the owner of one service by name.", request: { path: "/s", queryParams: { q: { value: x, input: why } } } }`), "sources[0].tools[0].request.queryParams.q", "exactly one"},
		{"required names no input", httpSource(`{ name: get, description: "Returns the owner of one service by name.", required: [x], request: { path: "/s" } }`), "sources[0].tools[0].required[0]", "not one of"},
		{"path without a slash", httpSource(`{ name: get, description: "Returns the owner of one service by name.", request: { path: "s" } }`), "sources[0].tools[0].request.path", "start with /"},
		{"path with a query", httpSource(`{ name: get, description: "Returns the owner of one service by name.", request: { path: "/s?x=1" } }`), "sources[0].tools[0].request.path", "queryParams"},
		{"unbalanced brace", httpSource(`{ name: get, description: "Returns the owner of one service by name.", request: { path: "/s/{x" } }`), "sources[0].tools[0].request.path", "unbalanced"},
		{"object input", httpSource(`{ name: get, description: "Returns the owner of one service by name.", inputs: { o: { type: object } }, request: { path: "/s", queryParams: { o: { input: o } } } }`), "sources[0].tools[0].inputs.o.type", "string, integer"},
		{"array of numbers", httpSource(`{ name: get, description: "Returns the owner of one service by name.", inputs: { o: { type: array, items: { type: number }, maxItems: 3 } }, request: { path: "/s", queryParams: { o: { input: o } } } }`), "sources[0].tools[0].inputs.o.items.type", "one of string, integer, got number"},
		{"array over 20", httpSource(`{ name: get, description: "Returns the owner of one service by name.", inputs: { o: { type: array, items: { type: string }, maxItems: 21 } }, request: { path: "/s", queryParams: { o: { input: o } } } }`), "sources[0].tools[0].inputs.o.maxItems", "from 0 to 20"},
		{"array without maxItems", httpSource(`{ name: get, description: "Returns the owner of one service by name.", inputs: { o: { type: array, items: { type: string } } }, request: { path: "/s", queryParams: { o: { input: o } } } }`), "sources[0].tools[0].inputs.o.maxItems", "at most 20"},
		{"misspelled input keyword", httpInputCase(`{ type: string, maxLenght: 10 }`), "sources[0].tools[0].inputs.q.maxLenght", "not a keyword allowed"},
		{"items keyword outside the items table", httpInputCase(`{ type: array, items: { type: string, maxItems: 3 }, maxItems: 3 }`), "sources[0].tools[0].inputs.q.items.maxItems", "not a keyword allowed"},
		{"negative maxLength", httpInputCase(`{ type: string, maxLength: -1 }`), "sources[0].tools[0].inputs.q.maxLength", "non-negative integer"},
		{"pattern that isn't a regular expression", httpInputCase(`{ type: string, pattern: "(" }`), "sources[0].tools[0].inputs.q.pattern", "regular expression"},
		{"zero multipleOf", httpInputCase(`{ type: number, multipleOf: 0 }`), "sources[0].tools[0].inputs.q.multipleOf", "above 0"},
		{"mcp overlay key outside the table", mcpOverlayCase(`{ type: string }`), "sources[0].tools[0].inputs.q.type", "not a keyword allowed"},
		{"mcp overlay not a mapping", mcpOverlayCase(`5`), "sources[0].tools[0].inputs.q", "mapping"},
		{"negative mcp overlay maxLength", mcpOverlayCase(`{ maxLength: -5 }`), "sources[0].tools[0].inputs.q.maxLength", "non-negative integer"},
		{"mcp overlay pattern that isn't a regular expression", mcpOverlayCase(`{ pattern: "(" }`), "sources[0].tools[0].inputs.q.pattern", "regular expression"},
		{"empty mcp overlay enum", mcpOverlayCase(`{ enum: [] }`), "sources[0].tools[0].inputs.q.enum", "non-empty list"},
		{"empty mcp description", `sources: [ { name: a, type: mcp, url: "https://a.example", tools: [ { name: t, description: "" } ] } ]`, "sources[0].tools[0].description", "empty"},
		{"TT5 wire name over 64", httpSource(`{ name: ` + strings.Repeat("x", 60) + `, description: "Returns the owner of one service by name.", request: { path: "/s" } }`), "sources[0].tools[0].name", "64"},
		{"TT5 two equal wire names", httpSource(okTool + "\n      - " + okTool), "sources[0].tools[1].name", "unique"},
		{"equal after mapping", httpSource(strings.Replace(okTool, "name: get", "name: a.b", 1) + "\n      - " + strings.Replace(okTool, "name: get", "name: a/b", 1)), "sources[0].tools[1].name", "cat__a-b"},
		{"no name", `sources: [ { type: mcp, url: "https://a.example" } ]`, "sources[0].name", "required"},
		{"name not a string", `sources: [ { name: 7, type: mcp, url: "https://a.example" } ]`, "sources[0].name", "string"},
		{"entry not a mapping", `sources: [ grafana ]`, "sources[0]", "mapping"},
		{"secret not an object name", `sources: [ { name: a, type: mcp, url: "https://a.example", secret: Grafana_Token } ]`, "sources[0].secret", "object name"},
		{"caConfigMap not an object name", `sources: [ { name: a, type: mcp, url: "https://a.example", tls: { caConfigMap: "a/b" } } ]`, "sources[0].tls.caConfigMap", "object name"},
		{"clientCertSecret over 253", `sources: [ { name: a, type: mcp, url: "https://a.example", tls: { clientCertSecret: ` + "" + strings.Repeat("a", 254) + "" + ` } } ]`, "sources[0].tls.clientCertSecret", "object name"},
		{"two CA bundles", `sources: [ { name: a, type: mcp, url: "https://a.example", tls: { caConfigMap: ca, caSecret: ca } } ]`, "sources[0].tls.caSecret", "one of them"},
		{"tls not a mapping", `sources: [ { name: a, type: mcp, url: "https://a.example", tls: on } ]`, "sources[0].tls", "rawTLS"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bad, ok := invalid(t, withSibling(t, tt.doc))
			if len(bad) != 1 || !strings.Contains(bad[0], " "+tt.path+": ") || !strings.Contains(bad[0], tt.want) {
				t.Errorf("invalid = %q, want one at %q saying %q", bad, tt.path, tt.want)
			}
			if strings.Join(ok, ",") != "sibling" {
				t.Errorf("valid = %v, want the sibling alone", ok)
			}
		})
	}
}

// An entry that YAML can't turn into JSON is only that entry's error, named
// sources[i] when its name can't be read. The same mistake outside sources
// still fails the file.
func TestTT5_AnEntryThatIsntJSONFailsOnlyItself(t *testing.T) {
	const sibling = "\n  - { name: sibling, type: mcp, url: \"https://sibling.example\" }"
	tests := []struct {
		name, entry, want string
	}{
		{"an infinite limit", `{ name: a, type: mcp, url: "https://a.example", limits: { maxConcurrent: .inf } }`, "a sources[0]: "},
		{"a key that isn't a scalar", "{ name: a, type: mcp, url: \"https://a.example\", ? [1, 2] : x }", "a sources[0]: "},
		{"a merge key that isn't a mapping", `{ name: a, type: mcp, url: "https://a.example", <<: 5 }`, "a sources[0]: "},
		{"a merge key in a nested mapping", `{ name: a, type: mcp, url: "https://a.example", tls: { <<: [1] } }`, "a sources[0]: "},
		{"no readable name", `{ name: [a], type: mcp, <<: x }`, "sources[0] sources[0]: "},
		{"an alias that names its own entry", `&x { name: a, type: mcp, url: "https://a.example", tools: [ *x ] }`, "a sources[0]: "},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bad, ok := invalid(t, "sources:\n  - "+tt.entry+sibling)
			if len(bad) != 1 || !strings.HasPrefix(bad[0], tt.want) || !strings.Contains(bad[0], "not valid YAML") {
				t.Errorf("invalid = %q, want one starting %q", bad, tt.want)
			}
			if strings.Join(ok, ",") != "sibling" {
				t.Errorf("valid = %v, want the sibling alone", ok)
			}
		})
	}
	if _, err := parse(t, "defaults: { limits: { maxConcurrent: .inf } }"+"\nsources:"+sibling); err == nil {
		t.Error("an infinite default limit parsed")
	}
	if _, err := parse(t, "proposals: {expirySeconds: 1}\nproposals: {expirySeconds: 2}\nsources:"+sibling); err == nil {
		t.Error("a duplicate top-level key parsed")
	}
}

// Anchors and aliases work across entries and between sources and the rest
// of the file, as YAML decoding of the whole file reads them.
func TestParse_AliasesCrossEntries(t *testing.T) {
	c := mustParse(t, `
sources:
  - { name: a, type: mcp, url: "https://a.example", limits: &lim { maxConcurrent: 2 }, headers: &h { X-A: { value: "on" } } }
  - { name: b, type: mcp, url: "https://b.example", headers: *h, <<: { secret: b-token } }
defaults: { limits: *lim }
`)
	if len(c.Invalid) != 0 || len(c.Sources) != 3 {
		t.Fatalf("sources = %+v, invalid = %+v", c.Sources, c.Invalid)
	}
	if c.Defaults.MaxConcurrent != 2 || *c.Sources[1].Headers["X-A"].Value != "on" || c.Sources[1].SecretDir == "" {
		t.Errorf("defaults = %+v, b = %+v", c.Defaults, c.Sources[1])
	}
}

func TestTT5_ConflictsMakeEverySourceInvolvedInvalid(t *testing.T) {
	tests := []struct {
		name, doc string
		want      []string
	}{
		{"two sources with one name", `sources: [ { name: a, type: mcp, url: "https://a.example" }, { name: a, type: http, url: "https://b.example" } ]`,
			[]string{`a sources[0].name: "a" is also the name of sources[1]`, `a sources[1].name: "a" is also the name of sources[0]`}},
		{"three sources with one name", `sources: [ { name: a, type: mcp, url: "https://a.example" }, { name: a, type: mcp, url: "https://b.example" }, { name: a, type: mcp, url: "ftp://c" } ]`,
			[]string{"sources[0].name: \"a\" is also the name of sources[1], sources[2]", "sources[1].name: \"a\" is also the name of sources[0], sources[2]", "sources[2].url"}},
		{"a CA directory that is another source's Secret directory", `sources: [ { name: foo, type: mcp, url: "https://a.example", tls: { caSecret: foo-ca } }, { name: foo-ca, type: mcp, url: "https://b.example", secret: token } ]`,
			[]string{"foo sources[0].tls.caSecret: mounts at /var/run/secrets/kaddie/sources/foo-ca, as sources[1].secret does", "foo-ca sources[1].secret: mounts at /var/run/secrets/kaddie/sources/foo-ca, as sources[0].tls.caSecret does"}},
		{"a client directory that is an invalid source's Secret directory", `sources: [ { name: a-client, type: mcp, url: "ftp://a", secret: x }, { name: a, type: mcp, url: "https://b.example", tls: { clientCertSecret: pair } } ]`,
			[]string{"a-client sources[0].url", "a sources[1].tls.clientCertSecret: mounts at /var/run/secrets/kaddie/sources/a-client, as sources[0].secret does"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			bad, ok := invalid(t, withSibling(t, tt.doc))
			if len(bad) != len(tt.want) {
				t.Fatalf("invalid = %q, want %d", bad, len(tt.want))
			}
			for i, w := range tt.want {
				if !strings.Contains(bad[i], w) {
					t.Errorf("invalid[%d] = %q, want %q", i, bad[i], w)
				}
			}
			if strings.Join(ok, ",") != "sibling" {
				t.Errorf("valid = %v, want the sibling alone", ok)
			}
		})
	}
}

func TestParse_InvalidSourcesKeepTheirNameAndPlace(t *testing.T) {
	c := mustParse(t, `sources: [ { name: ok1, type: mcp, url: "https://a.example" }, { type: mcp }, { name: `+strings.Repeat("x", 100)+` }, { name: ok2, type: mcp, url: "https://b.example" } ]`)
	if len(c.Sources) != 3 || c.Sources[0].Index != 0 || c.Sources[1].Index != 3 {
		t.Fatalf("sources = %+v", c.Sources)
	}
	if len(c.Invalid) != 2 || c.Invalid[0].Index != 1 || c.Invalid[0].Name != "sources[1]" || c.Invalid[1].Index != 2 || c.Invalid[1].Name != strings.Repeat("x", 64) {
		t.Fatalf("invalid = %+v", c.Invalid)
	}
}

// The mounts Go derives are the ones the chart guards accept, so every valid
// source has its files.
func TestMounts_FollowTheChartGuards(t *testing.T) {
	root := "/var/run/secrets/kaddie/sources/"
	tests := []struct {
		entry any
		want  string
	}{
		{map[string]any{"name": "a", "secret": "s", "tls": map[string]any{"caConfigMap": "c", "clientCertSecret": "p"}}, "[{secret " + root + "a} {tls.caConfigMap " + root + "a-ca} {tls.clientCertSecret " + root + "a-client}]"},
		{map[string]any{"name": "a", "tls": map[string]any{"caConfigMap": "Bad", "caSecret": "c"}}, "[{tls.caSecret " + root + "a-ca}]"},
		{map[string]any{"name": "Bad", "secret": "s"}, "[]"},
		{map[string]any{"name": "a-", "secret": "s"}, "[]"},
		{map[string]any{"name": 5, "secret": "s"}, "[]"},
		{map[string]any{"name": "a", "secret": 5, "tls": "x"}, "[]"},
		{"a", "[]"},
	}
	for _, tt := range tests {
		if got := fmt.Sprint(config.Mounts(tt.entry)); got != tt.want {
			t.Errorf("Mounts(%v) = %s, want %s", tt.entry, got, tt.want)
		}
	}
}

func TestParse_InClusterHTTP(t *testing.T) {
	for _, u := range []string{"http://grafana-mcp.monitoring.svc:8000/mcp", "http://grafana-mcp.monitoring.svc.cluster.local/mcp", "https://grafana.example.com",
		"https://10.0.0.7:8443/mcp", "https://[fd00::7]:65535/x", "https://A.Example.COM:1/p-q/r~s"} {
		if _, err := parse(t, `sources: [ { name: a, type: mcp, url: "`+u+`" } ]`); err != nil {
			t.Errorf("%s: %v", u, err)
		}
	}
	if _, err := parse(t, "clusterDomain: k8s.example\nsources: [ { name: a, type: mcp, url: \"http://g.ns.svc.k8s.example/mcp\" } ]"); err != nil {
		t.Errorf("a custom cluster domain: %v", err)
	}
}

func TestParse_MCPToolProblemsAreNotStructural(t *testing.T) {
	// An mcp override's wire name over 64 characters or an overlay that
	// loosens is the registry's to report at run time: both need the server.
	c := mustParse(t, `sources: [ { name: a, type: mcp, url: "https://a.example", tools: [ { name: `+strings.Repeat("x", 70)+`, inputs: { q: { maxLength: 100000 } } } ] } ]`)
	if len(c.Sources[0].Tools) != 1 {
		t.Fatalf("tools = %+v", c.Sources[0].Tools)
	}
}

func TestLoad(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(p, []byte("proposals: { expirySeconds: 60 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f, err := config.Load(p)
	if err != nil || f.Config.Proposals.Expiry != time.Minute || f.Path != p || f.Hash == [32]byte{} {
		t.Fatalf("Load = %+v, %v", f, err)
	}
	if _, err := config.Load(filepath.Join(dir, "absent.yaml")); err == nil || !strings.Contains(err.Error(), "ConfigMap kaddie-tools") {
		t.Errorf("a missing file: %v", err)
	}
	if err := os.WriteFile(p, []byte("proposals: { expirySeconds: -1 }\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	_, err = config.Load(p)
	var ce *config.Error
	if !errors.As(err, &ce) || !strings.Contains(err.Error(), p) {
		t.Errorf("a structural error: %v", err)
	}
}

// oauthSource is an oauth2 mcp source with rest added to its auth.
func oauthSource(rest string) string {
	return `sources: [ { name: a, type: mcp, url: "https://a.example", secret: a, auth: { type: oauth2, keys: { clientId: id, clientSecret: secret }` + rest + ` } } ]`
}

func TestTT20_AnOAuth2Source(t *testing.T) {
	c, err := parse(t, oauthSource(`, oauth2: { tokenUrl: "https://idp.example/oauth2/token?tenant=a", scopes: [ metrics_read, logs_read ], audience: "" }`))
	if err != nil || len(c.Invalid) != 0 {
		t.Fatalf("%v %v", err, c.Invalid)
	}
	o := c.Sources[0].Auth.OAuth2
	if o.TokenURL.String() != "https://idp.example/oauth2/token?tenant=a" || strings.Join(o.Scopes, " ") != "metrics_read logs_read" || o.Audience != "" || o.ClientAuth != config.ClientAuthBasic {
		t.Errorf("oauth2 = %+v", o)
	}
}

// gitOf is the git source of doc, which must be valid.
func gitOf(t *testing.T, doc string) config.Source {
	t.Helper()
	c := mustParse(t, doc)
	for _, s := range c.Sources {
		if s.Name == config.GitName {
			return s
		}
	}
	t.Fatalf("no git source: sources = %+v, invalid = %+v", c.Sources, c.Invalid)
	return config.Source{}
}

func TestParse_TheGitSourceNeedsNoEntry(t *testing.T) {
	s := gitOf(t, `
defaults: { limits: { timeout: 7s } }
sources: [ { name: a, type: mcp, url: "https://a.example" } ]`)
	if s.Type != config.TypeGit || !s.Enabled || s.Limits.Timeout != 7*time.Second || s.Options != (config.GitOptions{MaxFileBytes: 65536, MaxEntries: 1000}) {
		t.Errorf("git = %+v", s)
	}
	if s := gitOf(t, `defaults: { limits: { maxResultBytes: 2048 } }`); s.Options.MaxFileBytes != 2048 {
		t.Errorf("maxFileBytes = %d, want it held to maxResultBytes", s.Options.MaxFileBytes)
	}
}

func TestParse_AGitEntry(t *testing.T) {
	s := gitOf(t, `
sources:
  - name: git
    type: git
    enabled: false
    limits: { timeout: 20s }
    options: { maxFileBytes: 1000, maxEntries: 5 }
    tools: [ { name: read_repo_file, description: Reads our repositories., inputs: { path: { pattern: "^deploy/" } } } ]`)
	if s.Enabled || s.Limits.Timeout != 20*time.Second || s.Options != (config.GitOptions{MaxFileBytes: 1000, MaxEntries: 5}) || len(s.Tools) != 1 {
		t.Errorf("git = %+v", s)
	}
}

// A mistake in the git entry takes the source offline: serving it without
// the installer's limits would hide the mistake.
func TestTT5_AMistakeInTheGitEntryTakesTheSourceOffline(t *testing.T) {
	for _, tc := range []struct{ name, entry, path string }{
		{"another name", `{ name: repos, type: git }`, ".name"},
		{"no name", `{ type: git }`, ".name"},
		{"the name on another type", `{ name: git, type: mcp, url: "https://a.example" }`, ".name"},
		{"url", `{ name: git, type: git, url: "https://a.example" }`, ".url"},
		{"secret", `{ name: git, type: git, secret: s }`, ".secret"},
		{"auth", `{ name: git, type: git, auth: { type: none } }`, ".auth"},
		{"headers", `{ name: git, type: git, headers: { X-A: { value: x } } }`, ".headers"},
		{"tls", `{ name: git, type: git, tls: { caSecret: ca } }`, ".tls"},
		{"unknown option", `{ name: git, type: git, options: { depth: 1 } }`, ".options.depth"},
		{"no file bytes", `{ name: git, type: git, options: { maxFileBytes: 0 } }`, ".options.maxFileBytes"},
		{"file bytes over the result limit", `{ name: git, type: git, options: { maxFileBytes: 65537 } }`, ".options.maxFileBytes"},
		{"no entries", `{ name: git, type: git, options: { maxEntries: 0 } }`, ".options.maxEntries"},
		{"unknown tool", `{ name: git, type: git, tools: [ { name: push } ] }`, ".tools[0].name"},
		{"tool listed twice", `{ name: git, type: git, tools: [ { name: read_repo_file }, { name: read_repo_file } ] }`, ".tools[1].name"},
		{"tool with a request", `{ name: git, type: git, tools: [ { name: read_repo_file, request: { path: / } } ] }`, ".tools[0].request"},
		{"not JSON", `{ name: git, type: git, limits: { maxConcurrent: .inf } }`, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			c := mustParse(t, "sources:\n  - "+tc.entry)
			if len(c.Sources) != 0 || len(c.Invalid) != 1 || c.Invalid[0].Err.Path != "sources[0]"+tc.path {
				t.Errorf("sources = %+v, invalid = %+v, want an error at sources[0]%s", c.Sources, c.Invalid, tc.path)
			}
		})
	}
	bad, _ := invalid(t, `sources: [ { name: a, type: mcp, url: "https://a.example", options: { maxEntries: 5 } } ]`)
	if len(bad) != 1 || !strings.HasPrefix(bad[0], "a sources[0].options: ") {
		t.Errorf("options on an mcp source: invalid = %q", bad)
	}
}
