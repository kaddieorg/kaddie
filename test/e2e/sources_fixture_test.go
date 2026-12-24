//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/test/mocks/mcp"
)

// The external tool sources stack (kaddie-tools tab §17): the agent stack
// with tools.sources configured for real, against the mock MCP server and
// mock HTTP API of test/mocks/mcp running in kaddie-system, and, for the
// docs/tools.md Prometheus example, a real Prometheus in monitoring that
// scrapes itself over TLS.
//
// One mock pod answers on three Services: kaddie-mockmcp (the mcp source and
// most http sources), kaddie-mockmcp-alt (a host no source names: the target
// of a cross-origin redirect and of URLs in tool definitions and results) and
// kaddie-mockmcp-guard (the one host of the guarded source, so the egress
// capture can tell a refused call from one that went out). A second mock pod,
// kaddie-mockmcp-tls, serves HTTPS and requires a client certificate (mTLS).

const (
	mcpMock      = "kaddie-mockmcp"
	mcpMockAlt   = "kaddie-mockmcp-alt"
	mcpMockGuard = "kaddie-mockmcp-guard"
	mcpMockTLS   = "kaddie-mockmcp-tls"
	mcpPort      = 8080
	mcpTLSPort   = 8443
	mcpAdminPort = 8081
	mcpMockURL   = "http://kaddie-mockmcp.kaddie-system.svc:8080"
	mcpAltURL    = "http://kaddie-mockmcp-alt.kaddie-system.svc:8080"
	mcpGuardURL  = "http://kaddie-mockmcp-guard.kaddie-system.svc:8080"

	promNamespace = "monitoring"
	promName      = "prometheus"
	promTLSSecret = "prometheus-tls"

	// Canary credentials: the mock must see each exactly, and nothing kaddie
	// writes (logs, metrics, results, errors, records) may hold any (TT8).
	canaryToken    = "e2e-canary-bearer-7d1f0c99a4b1"
	canaryAPIKey   = "e2e-canary-apikey-52be7e10c3"
	canaryPassword = "e2e-canary-password-0aa31f6e"
	canaryUser     = "e2e-source-user"
	clientCN       = "kaddie-tools-e2e"

	// mcpInstructions is what the mock's initialize answers; its first line
	// is the source summary search_tools lists (§9.5).
	mcpInstructions = "Mock observability server: logs, dashboards and reports for the e2e cluster.\nSecond line that the summary leaves out."
	// dashRenderTool has a . and a / in its name: its wire name maps both to - (TT22).
	dashRenderTool = "dash/v2.render"
	dashRenderWire = "mock__dash-v2-render"
	// fetchMe is a URL the mock puts in a result and a definition; nothing
	// may ever fetch it (TT17, HT23).
	fetchMe = mcpAltURL + "/fetch-me"
)

// fillerGroups name seven groups of five deferred tools each, for the 33rd
// hydrated tool (TT25): a search for a group's word finds exactly its five.
var fillerGroups = []string{"alpha", "bravo", "charlie", "delta", "echo", "foxtrot", "golf"}

// mcpTools are the mock MCP server's tools, in the order it lists them.
func mcpTools() []mcp.Tool {
	obj := func(props string, required ...string) json.RawMessage {
		req, _ := json.Marshal(required)
		if required == nil {
			req = []byte("[]")
		}
		return json.RawMessage(`{"type":"object","properties":{` + props + `},"required":` + string(req) + `}`)
	}
	tools := []mcp.Tool{
		{Name: "search_logs", Description: "Search the mock log store for log lines that match a query.",
			InputSchema: obj(`"query":{"type":"string","maxLength":500}`, "query"),
			Result:      mcp.Result{Text: []string{"12:00:01 error: connection reset by peer"}, EchoArguments: true}},
		{Name: "get_dashboard", Description: "Server text: get a dashboard.",
			InputSchema: obj(`"uid":{"type":"string","maxLength":40}`, "uid"),
			Result:      mcp.Result{Text: []string{"dashboard: Checkout latency"}}},
		{Name: dashRenderTool, Description: "Render one dashboard panel as text.",
			InputSchema: obj(`"uid":{"type":"string","maxLength":40}`, "uid"),
			Result:      mcp.Result{Text: []string{"panel rendered: p99 320ms"}, EchoArguments: true}},
		{Name: "run_report", Description: "Run a canned report over a time window.",
			InputSchema: obj(`"format":{"type":"string","enum":["json","csv"]},"window":{"type":"string","maxLength":10}`, "format", "window"),
			Result:      mcp.Result{EchoArguments: true}},
		{Name: "loose_tool", Description: "A tool whose override would loosen it.",
			InputSchema: obj(`"q":{"type":"string","maxLength":10}`),
			Result:      mcp.Result{Text: []string{"loose"}}},
		{Name: "image_tool", Description: "Draw a chart of request rates.",
			InputSchema: obj(``),
			Result: mcp.Result{Text: []string{"chart of request rates below"}, Content: []json.RawMessage{
				json.RawMessage(`{"type":"image","data":"iVBORw0KGgo=","mimeType":"image/png"}`),
				json.RawMessage(`{"type":"resource_link","uri":"` + mcpAltURL + `/fetch-link","name":"chart"}`),
			}}},
		{Name: "fail_tool", Description: "A report the backend refuses to run.",
			InputSchema: obj(``),
			Result:      mcp.Result{Text: []string{"the backend refused: report quota exceeded"}, IsError: true}},
		{Name: "url_tool", Description: "Point at the runbook. Docs: " + mcpAltURL + "/definition-url",
			InputSchema: obj(``),
			Result:      mcp.Result{Text: []string{"see " + fetchMe + " for the runbook"}}},
		{Name: "deep", Description: "Store a nested document.",
			InputSchema: obj(`"doc":{"type":"object"}`, "doc"),
			Result:      mcp.Result{EchoArguments: true}},
		{Name: "slow_tool", Description: "A report that takes half a minute.",
			InputSchema: obj(``), Delay: mcp.Duration(30 * time.Second),
			Result: mcp.Result{Text: []string{"slow report done"}}},
	}
	for _, g := range fillerGroups {
		for i := 1; i <= 5; i++ {
			tools = append(tools, mcp.Tool{
				Name:        fmt.Sprintf("%s_metrics_%d", g, i),
				Description: fmt.Sprintf("Report %s metrics, panel %d.", g, i),
				InputSchema: obj(``),
				Result:      mcp.Result{Text: []string{g + " ok"}},
			})
		}
	}
	return tools
}

// mcpRoutes are the mock HTTP API's paths, one prefix per http source.
func mcpRoutes() []mcp.Route {
	return []mcp.Route{
		{Path: "/api/echo/*", Echo: true},
		{Path: "/api/status", ContentType: "application/json", Body: `{"status":"ok","checks":3}`},
		{Path: "/api/text", ContentType: "text/plain; charset=utf-8", Body: "mock banner: all systems nominal"},
		{Path: "/api/binary", ContentType: "application/octet-stream", Body: "\x00\x01\x02binary"},
		{Path: "/api/broken", Status: 503, ContentType: "text/plain", Body: "backend exploded: " + strings.Repeat("x", 2000)},
		{Path: "/api/denied", Status: 401, ContentType: "text/plain", Body: "token rejected: e2e-denied-body"},
		{Path: "/api/hop/1", Location: "/api/hop/2"},
		{Path: "/api/hop/2", Location: "/api/hop/3"},
		{Path: "/api/hop/3", Location: "/api/echo/after-three-hops"},
		{Path: "/api/loop/1", Location: "/api/loop/2"},
		{Path: "/api/loop/2", Location: "/api/loop/3"},
		{Path: "/api/loop/3", Location: "/api/loop/4"},
		{Path: "/api/loop/4", Location: "/api/echo/after-four-hops"},
		{Path: "/api/elsewhere", Location: mcpAltURL + "/api/echo/crossed"},
		// 100 KiB of a three-byte character: 65536 is not a multiple of 3, so
		// a cut at maxResultBytes must step back to a character boundary.
		{Path: "/api/big", ContentType: "text/plain; charset=utf-8", Body: "€", Repeat: 100 << 10 / 3},
		{Path: "/basic/status", ContentType: "application/json", Body: `{"status":"ok"}`},
		{Path: "/guarded/lookup/*", Echo: true},
		{Path: "/wide/big", ContentType: "text/plain", Body: "w", Repeat: 120 << 10},
		{Path: "/rate/ping", ContentType: "application/json", Body: `{"pong":true}`},
		{Path: "/conc/hold", ContentType: "application/json", Body: `{"held":true}`, Delay: mcp.Duration(5 * time.Second)},
		{Path: "/strict/slow", ContentType: "application/json", Body: `{"slow":true}`, Delay: mcp.Duration(6 * time.Second)},
		{Path: "/strict/huge", ContentType: "text/plain", Body: "h", Repeat: 4096},
		// Connection: close makes each call dial again, so it resolves the
		// name again (TT13).
		{Path: "/rebind/ping", ContentType: "application/json", Body: `{"pong":true}`, Headers: map[string]string{"Connection": "close"}},
		{Path: "/late/ping", ContentType: "application/json", Body: `{"pong":true}`},
		{Path: "/api/added", ContentType: "application/json", Body: `{"added":true}`},
	}
}

func mcpConfig() mcp.Config {
	return mcp.Config{
		Instructions: mcpInstructions,
		ServerInfo:   mcp.ServerInfo{Name: "e2e-mock", Title: "E2E mock", Version: "1.0.0"},
		Tools:        mcpTools(),
		Routes:       mcpRoutes(),
	}
}

func mcpTLSConfig() mcp.Config {
	return mcp.Config{
		ServerInfo: mcp.ServerInfo{Name: "e2e-mock-tls", Version: "1.0.0"},
		Auth:       mcp.Auth{ClientCN: clientCN},
		Routes:     []mcp.Route{{Path: "/mtls/status", ContentType: "application/json", Body: `{"status":"ok","mtls":true}`}},
	}
}

// httpTool is one http tool entry of the values, as YAML.
func httpTool(name, path string) string {
	return fmt.Sprintf(`        - name: %s
          description: Read the mock service's %s page as the source serves it.
          request: { path: %s }
`, name, name, path)
}

// sourcesValues is tools.sources for the stack: the docs/tools.md Prometheus
// example last, as written there except for the private CA its TLS needs.
func sourcesValues() string {
	mockSvc := mcpMockURL
	return `tools:
  sources:
    - name: mock
      type: mcp
      url: ` + mockSvc + `/mcp
      limits: { timeout: 30s }
      tools:
        - name: search_logs
          inputs:
            query: { maxLength: 100 }
        - name: get_dashboard
          description: Read one dashboard by its UID. Returns the dashboard title and its panels as text.
        - name: run_report
          inputs:
            format: { value: json }
        - name: loose_tool
          inputs:
            q: { maxLength: 5000 }
        - name: retired_tool
          description: An override for a tool the server never offered.
    - name: api
      type: http
      url: ` + mockSvc + `/api
      secret: tools-e2e-api
      auth: { type: bearer, keys: { token: token } }
      headers:
        X-Api-Key: { secretKey: apiKey }
        X-Client: { value: kaddie }
      tools:
        - name: echo
          description: Echo the request the mock HTTP API received, as JSON.
          inputs:
            item: { type: string, maxLength: 512 }
            q: { type: string, maxLength: 512 }
            tags: { type: array, items: { type: string, maxLength: 20 }, maxItems: 5 }
            match: { type: string, maxLength: 100 }
            env: { type: string, enum: [prod, staging], default: prod }
            opt: { type: string, maxLength: 20 }
          required: [item]
          request:
            path: /echo/{item}
            pathParams: { item: { input: item } }
            queryParams:
              q: { input: q }
              tag: { input: tags }
              "match[]": { input: match }
              env: { input: env }
              opt: { input: opt }
              view: { value: owners }
        - name: echo_fixed
          description: Echo a request whose first path segment is a constant.
          inputs:
            item: { type: string, maxLength: 64 }
          required: [item]
          request:
            path: /echo/{kind}/{item}
            pathParams:
              kind: { value: "a b/c" }
              item: { input: item }
` + httpTool("status", "/status") + httpTool("text", "/text") + httpTool("binary", "/binary") +
		httpTool("broken", "/broken") + httpTool("denied", "/denied") + httpTool("hop3", "/hop/1") +
		httpTool("hop4", "/loop/1") + httpTool("elsewhere", "/elsewhere") + httpTool("big", "/big") + `    - name: basic
      type: http
      url: ` + mockSvc + `/basic
      secret: tools-e2e-basic
      auth: { type: basic, keys: { username: user, password: pass } }
      tools:
` + httpTool("status", "/status") + `    - name: mtls
      type: http
      url: https://kaddie-mockmcp-tls.kaddie-system.svc:8443/mtls
      tls: { caSecret: tools-e2e-ca, clientCertSecret: tools-e2e-client }
      tools:
` + httpTool("status", "/status") + `    - name: guarded
      type: http
      url: ` + mcpGuardURL + `/guarded
      tools:
        - name: lookup
          description: Look up one service by its name in the guarded mock API.
          inputs:
            name: { type: string, maxLength: 10, pattern: "^[a-z]+$" }
            note: { type: string }
          required: [name]
          request:
            path: /lookup/{name}
            pathParams: { name: { input: name } }
            queryParams: { note: { input: note } }
    - name: wide
      type: http
      url: ` + mockSvc + `/wide
      limits: { maxResultBytes: 131072 }
      tools:
` + httpTool("big", "/big") + `    - name: rate
      type: http
      url: ` + mockSvc + `/rate
      limits: { callsPerMinute: 3 }
      tools:
` + httpTool("ping", "/ping") + `    - name: conc
      type: http
      url: ` + mockSvc + `/conc
      limits: { maxConcurrent: 1 }
      tools:
` + httpTool("hold", "/hold") + `    - name: strict
      type: http
      url: ` + mockSvc + `/strict
      limits: { timeout: 2s, maxResponseBytes: 2048 }
      tools:
` + httpTool("slow", "/slow") + httpTool("huge", "/huge") + `    - name: rebind
      type: http
      url: http://rebind.e2e-dns.svc:8080/rebind
      tools:
` + httpTool("ping", "/ping") + `    - name: dnsmeta
      type: http
      url: http://meta.e2e-dns.svc/latest
      tools:
` + httpTool("ping", "/meta-data") + `    - name: dnsmeta6
      type: http
      url: http://meta6.e2e-dns.svc/latest
      tools:
` + httpTool("ping", "/meta-data") + `    - name: litmeta
      type: http
      url: https://169.254.169.254/latest
      tools:
` + httpTool("ping", "/meta-data") + `    - name: litmeta6
      type: http
      url: https://[fd00:ec2::254]/latest
      tools:
` + httpTool("ping", "/meta-data") + `    - name: late
      type: http
      url: ` + mockSvc + `/late
      secret: tools-e2e-late
      auth: { type: bearer, keys: { token: token } }
      tools:
` + httpTool("ping", "/ping") + prometheusSource
}

// prometheusSource is the docs/tools.md "Prometheus over http" example, with
// tls.caSecret added: the e2e Prometheus's certificate comes from the test CA.
const prometheusSource = `    - name: prometheus
      type: http
      url: https://prometheus.monitoring.svc:9090
      secret: tools-prometheus
      auth: { type: bearer, keys: { token: token } }
      headers:
        X-Scope-OrgID: { value: platform }   # Mimir or Cortex tenant; leave out for plain Prometheus
      tls: { caSecret: tools-e2e-ca }
      tools:
        - name: query_metrics
          description: Evaluate a PromQL expression at one instant. Returns at most 500 series as JSON.
          inputs:
            promqlExpr: { type: string, maxLength: 4096, description: PromQL expression }
            time: { type: string, maxLength: 40, description: "RFC 3339 timestamp; leave out for now" }
          required: [promqlExpr]
          request:
            path: /api/v1/query
            queryParams:
              query: { input: promqlExpr }  # the URL parameter is query; the input is promqlExpr
              time: { input: time }         # not sent when the model leaves time out
              limit: { value: "500" }
              timeout: { value: "10s" }
        - name: query_metrics_range
          description: Evaluate a PromQL expression over a time range. Returns at most 500 series as JSON.
          inputs:
            promqlExpr: { type: string, maxLength: 4096, description: PromQL expression }
            start: { type: string, maxLength: 40, description: RFC 3339 timestamp }
            end: { type: string, maxLength: 40, description: RFC 3339 timestamp }
            step: { type: string, maxLength: 10, pattern: "^[0-9]+[smh]$", description: "Resolution, such as 60s" }
          required: [promqlExpr, start, end, step]
          request:
            path: /api/v1/query_range
            queryParams:
              query: { input: promqlExpr }
              start: { input: start }
              end: { input: end }
              step: { input: step }
              limit: { value: "500" }
              timeout: { value: "10s" }
        - name: list_label_values
          description: List the values of one label, such as __name__ for metric names. Returns at most 1000 values.
          inputs:
            label: { type: string, maxLength: 128, pattern: "^[a-zA-Z_][a-zA-Z0-9_]*$" }
            match: { type: string, maxLength: 1024, description: Optional series selector }
          required: [label]
          request:
            path: /api/v1/label/{label}/values
            pathParams:
              label: { input: label }
            queryParams:
              "match[]": { input: match }   # the wire name differs from the input's
              limit: { value: "1000" }
`

// sourceSecrets are the credential Secrets of the sources, by name. late's
// is left out unless the option asks for it (TT6).
var sourceSecrets = map[string]map[string]string{
	"tools-e2e-api":    {"token": canaryToken, "apiKey": canaryAPIKey},
	"tools-e2e-basic":  {"user": canaryUser, "pass": canaryPassword},
	"tools-prometheus": {"token": "e2e-prometheus-token"},
}

const lateSecret = "tools-e2e-late"

type sourcesOptions struct {
	// withoutLateSecret starts kaddie-tools before tools-e2e-late exists.
	withoutLateSecret bool
	prometheus        bool
	// install replaces installAgentStack, so another stack (kaddie-ui's) can
	// be built around the sources.
	install func(t *testing.T, o stackOption) *agentStack
}

type sourcesStack struct {
	*agentStack
	ca     *testCA
	mcp    *mcp.Client
	mcpTLS *mcp.Client
	tools  *toolsAPI
}

// installSourcesStack installs the agent stack with sourcesValues, the two
// mock MCP pods, every source Secret and, when asked, Prometheus.
func installSourcesStack(t *testing.T, o sourcesOptions) *sourcesStack {
	t.Helper()
	mcpImage := splitImageRef(t, mockMCPImageEnv)
	if o.prometheus {
		ensureNamespace(t, promNamespace)
	}
	values := filepath.Join(t.TempDir(), "sources.yaml")
	if err := os.WriteFile(values, []byte(sourcesValues()), 0o600); err != nil {
		t.Fatal(err)
	}
	s := &sourcesStack{}
	var servicesAt time.Time
	secrets := []string{"tools-e2e-ca", "tools-e2e-client", lateSecret}
	for name := range sourceSecrets {
		secrets = append(secrets, name)
	}
	t.Cleanup(func() {
		for _, name := range append(secrets, mcpMockTLS+"-tls") {
			deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: systemNamespace}})
		}
	})
	install := o.install
	if install == nil {
		install = func(t *testing.T, o stackOption) *agentStack { return installAgentStack(t, o) }
	}
	s.agentStack = install(t, stackOption{
		helm:      []string{"-f", values},
		caServers: []caServer{{deploy: mcpMockTLS, dns: mcpMockTLS + ".kaddie-system.svc", port: mcpTLSPort, clientSecret: "tools-e2e-client"}},
		onceSecretsExist: []func(*testing.T, *testCA){func(t *testing.T, ca *testCA) {
			s.ca = ca
			for name, data := range sourceSecrets {
				upsertSecret(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: systemNamespace}, StringData: data})
			}
			if !o.withoutLateSecret {
				upsertSecret(t, lateSecretObj("late-token-1"))
			}
			upsertSecret(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "tools-e2e-ca", Namespace: systemNamespace}, StringData: map[string]string{"ca.crt": string(ca.pem)}})
			ca.client(t, "tools-e2e-client", clientCN)
			ca.serving(t, mcpMockTLS+"-tls", mcpMockTLS+".kaddie-system.svc")
			deployMockMCP(t, mcpImage, mcpMock, mcpConfig(), "", mcpMockAlt, mcpMockGuard)
			deployMockMCP(t, mcpImage, mcpMockTLS, mcpTLSConfig(), mcpMockTLS+"-tls")
			servicesAt = time.Now()
			if o.prometheus {
				deployPrometheus(t, ca)
			}
			// kaddie-tools started before these existed, and kubelet fills a
			// late optional volume only after a minute or more.
			waitRolledOut(t, mcpMock)
			waitRolledOut(t, mcpMockTLS)
			kubectl(t, "-n", systemNamespace, "rollout", "restart", "deploy/"+toolsService)
		}},
	})
	s.mcp = &mcp.Client{URL: "http://" + portForward(t, "svc/"+mcpMock, mcpAdminPort)}
	s.mcpTLS = &mcp.Client{URL: "http://" + portForward(t, "svc/"+mcpMockTLS, mcpAdminPort)}
	s.tools = newToolsAPI(t, s.caPEM)
	want := map[string]string{}
	if o.withoutLateSecret {
		want["late"] = api.AvailSecretNotMounted
	}
	waitFor(t, 3*time.Minute, fmt.Sprintf("every source but %v to be served", want), func() bool {
		got := map[string]string{}
		for _, u := range s.tools.catalog(t).Unavailable {
			if u.Tool == "" {
				got[u.Source] = u.Reason
			}
		}
		return maps.Equal(got, want)
	})
	// kaddie-tools looked the mocks' names up before their Services existed,
	// and each CoreDNS replica may cache that absence for up to 30 s.
	time.Sleep(time.Until(servicesAt.Add(31 * time.Second)))
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := kubectlE("-n", systemNamespace, "logs", "deploy/"+mcpMock, "--tail=30")
			t.Logf("--- %s logs\n%s", mcpMock, logs)
		}
	})
	return s
}

func lateSecretObj(token string) *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: lateSecret, Namespace: systemNamespace}, StringData: map[string]string{"token": token}}
}

func splitImageRef(t *testing.T, env string) string {
	t.Helper()
	repo, digest := splitImage(t, env)
	return repo + "@" + digest
}

// deployMockMCP runs test/mocks/mcp's command: the API on 8080 (8443 with
// TLS, which also requires a client certificate the test CA signed), the
// admin API on 8081. alias Services front the same pod on port 8080.
func deployMockMCP(t *testing.T, image, name string, cfg mcp.Config, tlsSecret string, aliases ...string) {
	t.Helper()
	labels := map[string]string{"app.kubernetes.io/name": name}
	meta := func(n string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: n, Namespace: systemNamespace, Labels: labels}
	}
	raw, err := json.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	port := int32(mcpPort)
	args := []string{fmt.Sprintf("--listen=:%d", mcpPort), fmt.Sprintf("--admin-listen=:%d", mcpAdminPort)}
	var mounts []corev1.VolumeMount
	var volumes []corev1.Volume
	if tlsSecret != "" {
		port = mcpTLSPort
		args = []string{fmt.Sprintf("--listen=:%d", mcpTLSPort), fmt.Sprintf("--admin-listen=:%d", mcpAdminPort),
			"--tls-cert=/tls/tls.crt", "--tls-key=/tls/tls.key", "--client-ca=/tls/ca.crt"}
		mounts = []corev1.VolumeMount{{Name: "tls", MountPath: "/tls", ReadOnly: true}}
		volumes = []corev1.Volume{{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: tlsSecret}}}}
	}
	dep := &appsv1.Deployment{ObjectMeta: meta(name), Spec: appsv1.DeploymentSpec{
		Replicas: ptrOf(int32(1)),
		Selector: &metav1.LabelSelector{MatchLabels: labels},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: labels},
			Spec: corev1.PodSpec{
				AutomountServiceAccountToken: ptrOf(false),
				SecurityContext:              &corev1.PodSecurityContext{RunAsNonRoot: ptrOf(true), RunAsUser: ptrOf(int64(65532)), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
				Containers: []corev1.Container{{
					Name: "mock", Image: image, ImagePullPolicy: corev1.PullNever,
					Args:            args,
					Env:             []corev1.EnvVar{{Name: "MOCKMCP_CONFIG", Value: string(raw)}},
					Ports:           []corev1.ContainerPort{{Name: "api", ContainerPort: port}, {Name: "admin", ContainerPort: mcpAdminPort}},
					ReadinessProbe:  &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromString("admin")}}, PeriodSeconds: 2},
					SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptrOf(false), ReadOnlyRootFilesystem: ptrOf(true), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
					VolumeMounts:    mounts,
				}},
				Volumes: volumes,
			},
		},
	}}
	objs := []client.Object{dep}
	for _, svc := range append([]string{name}, aliases...) {
		ports := []corev1.ServicePort{{Name: "api", Port: port, TargetPort: intstr.FromString("api")}}
		if svc == name {
			ports = append(ports, corev1.ServicePort{Name: "admin", Port: mcpAdminPort, TargetPort: intstr.FromString("admin")})
		}
		objs = append(objs, &corev1.Service{ObjectMeta: meta(svc), Spec: corev1.ServiceSpec{Selector: labels, Ports: ports}})
	}
	for _, o := range objs {
		apply(t, o)
	}
	t.Cleanup(func() {
		for _, o := range objs {
			deleteIfPresent(t, o)
		}
	})
}

// deployPrometheus runs prom/prometheus in monitoring, serving HTTPS with a
// certificate from the test CA and scraping itself every 2 s, so a query
// has data within seconds.
func deployPrometheus(t *testing.T, ca *testCA) {
	t.Helper()
	ca.issue(t, promNamespace, promTLSSecret, x509.ExtKeyUsageServerAuth, promName+"."+promNamespace+".svc")
	labels := map[string]string{"app.kubernetes.io/name": promName}
	meta := metav1.ObjectMeta{Name: promName, Namespace: promNamespace, Labels: labels}
	cm := &corev1.ConfigMap{ObjectMeta: meta, Data: map[string]string{
		"prometheus.yml": `global: { scrape_interval: 2s, evaluation_interval: 2s }
scrape_configs:
  - job_name: prometheus
    scheme: https
    tls_config: { ca_file: /tls/ca.crt }
    static_configs: [ { targets: ["127.0.0.1:9090"], labels: { namespace: e2e-prom-b } } ]
`,
		"web.yml": "tls_server_config: { cert_file: /tls/tls.crt, key_file: /tls/tls.key }\n",
	}}
	dep := &appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{
		Replicas: ptrOf(int32(1)),
		Selector: &metav1.LabelSelector{MatchLabels: labels},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: labels},
			Spec: corev1.PodSpec{
				AutomountServiceAccountToken: ptrOf(false),
				Containers: []corev1.Container{{
					Name: promName, Image: "prom/prometheus:v3.5.0", ImagePullPolicy: corev1.PullNever,
					Args: []string{"--config.file=/etc/prometheus/prometheus.yml", "--web.config.file=/etc/prometheus/web.yml",
						"--storage.tsdb.path=/prometheus", "--web.listen-address=:9090"},
					Ports: []corev1.ContainerPort{{Name: "web", ContainerPort: 9090}},
					ReadinessProbe: &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{
						Path: "/-/ready", Port: intstr.FromString("web"), Scheme: corev1.URISchemeHTTPS}}, PeriodSeconds: 2},
					VolumeMounts: []corev1.VolumeMount{
						{Name: "config", MountPath: "/etc/prometheus", ReadOnly: true},
						{Name: "tls", MountPath: "/tls", ReadOnly: true},
						{Name: "data", MountPath: "/prometheus"},
					},
				}},
				Volumes: []corev1.Volume{
					{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: promName}}}},
					{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: promTLSSecret}}},
					{Name: "data", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}},
				},
			},
		},
	}}
	svc := &corev1.Service{ObjectMeta: meta, Spec: corev1.ServiceSpec{Selector: labels,
		Ports: []corev1.ServicePort{{Name: "web", Port: 9090, TargetPort: intstr.FromString("web")}}}}
	for _, o := range []client.Object{cm, dep, svc} {
		apply(t, o)
	}
	t.Cleanup(func() {
		for _, o := range []client.Object{svc, dep, cm, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: promTLSSecret, Namespace: promNamespace}}} {
			deleteIfPresent(t, o)
		}
	})
}

// --- kaddie-tools' API, metrics and log, straight from its pod ----------------

// toolsAPI talks to the one running kaddie-tools pod through port-forwards,
// as kaddie-agent would but with no retry, so a test sees each answer as it
// is. reconnect follows the pod after a restart.
type toolsAPI struct {
	caPEM   []byte
	fixed   bool // talks to pod only, never another
	pod     string
	api     string
	metrics string
	httpc   *http.Client
	token   string
	tokenAt time.Time
}

func newToolsAPI(t *testing.T, caPEM []byte) *toolsAPI {
	t.Helper()
	a := baseToolsAPI(caPEM)
	a.reconnect(t)
	return a
}

// newToolsAPIFor talks to one named pod, for checks across replicas.
func newToolsAPIFor(t *testing.T, caPEM []byte, pod string) *toolsAPI {
	t.Helper()
	a := baseToolsAPI(caPEM)
	a.fixed, a.pod = true, pod
	a.reconnect(t)
	return a
}

func baseToolsAPI(caPEM []byte) *toolsAPI {
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(caPEM)
	return &toolsAPI{caPEM: caPEM, httpc: &http.Client{Timeout: 60 * time.Second, Transport: &http.Transport{
		TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: toolsDNS, MinVersion: tls.VersionTLS12},
	}}}
}

func (a *toolsAPI) reconnect(t *testing.T) {
	t.Helper()
	if !a.fixed {
		a.pod = runningPod(t, toolsService).Name
	}
	a.api = portForward(t, "pod/"+a.pod, toolsAPIPort)
	a.metrics = portForward(t, "pod/"+a.pod, 9090)
	a.httpc.CloseIdleConnections()
}

func (a *toolsAPI) bearer(t *testing.T) string {
	t.Helper()
	if time.Since(a.tokenAt) > 5*time.Minute {
		a.token, a.tokenAt = audienceToken(t, "kaddie-agent", "kaddie-tools"), time.Now()
	}
	return a.token
}

// request sends one request to the API and decodes a 2xx answer into out.
func (a *toolsAPI) request(t *testing.T, method, path string, body []byte, out any) *api.Error {
	t.Helper()
	var rd io.Reader
	if body != nil {
		rd = bytes.NewReader(body)
	}
	req, err := http.NewRequest(method, "https://"+a.api+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+a.bearer(t))
	req.Header.Set(api.HeaderSession, e2eIDs.Session)
	req.Header.Set(api.HeaderRun, e2eIDs.Run)
	req.Header.Set("Content-Type", "application/json")
	resp, err := a.httpc.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode/100 != 2 {
		var eb api.ErrorBody
		if json.Unmarshal(raw, &eb) != nil || eb.Error.Reason == "" {
			t.Fatalf("%s %s: %d with no error body: %s", method, path, resp.StatusCode, raw)
		}
		return &eb.Error
	}
	if err := json.Unmarshal(raw, out); err != nil {
		t.Fatalf("%s %s: %v\n%s", method, path, err, raw)
	}
	return nil
}

func (a *toolsAPI) catalog(t *testing.T) api.Catalog {
	t.Helper()
	var c api.Catalog
	if e := a.request(t, http.MethodGet, api.PathCatalog, nil, &c); e != nil {
		t.Fatalf("catalog: %v", e)
	}
	return c
}

// call calls a tool once; args is any JSON-marshalable value or a
// json.RawMessage.
func (a *toolsAPI) call(t *testing.T, wire string, args any) (api.CallResult, *api.Error) {
	t.Helper()
	raw, ok := args.(json.RawMessage)
	if !ok {
		var err error
		if raw, err = json.Marshal(args); err != nil {
			t.Fatal(err)
		}
	}
	body, _ := json.Marshal(api.CallRequest{Arguments: raw})
	var res api.CallResult
	e := a.request(t, http.MethodPost, api.PathCallPrefix+wire+api.PathCallSuffix, body, &res)
	return res, e
}

func (a *toolsAPI) mustCall(t *testing.T, wire string, args any) api.CallResult {
	t.Helper()
	res, e := a.call(t, wire, args)
	if e != nil {
		t.Fatalf("%s: %v (details %v)", wire, e, e.Details)
	}
	return res
}

func (a *toolsAPI) scrape(t *testing.T) string {
	t.Helper()
	resp, err := http.Get("http://" + a.metrics + "/metrics")
	if err != nil {
		t.Fatalf("scraping kaddie-tools: %v", err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return string(b)
}

var labelPair = regexp.MustCompile(`(\w+)="((?:[^"\\]|\\.)*)"`)

// metric is the value of the series of name whose labels include want, or 0
// when there is none.
func (a *toolsAPI) metric(t *testing.T, name string, want map[string]string) float64 {
	t.Helper()
	return metricIn(a.scrape(t), name, want)
}

func metricIn(text, name string, want map[string]string) float64 {
	total := 0.0
	for _, line := range strings.Split(text, "\n") {
		rest, ok := strings.CutPrefix(line, name)
		if !ok || (rest != "" && rest[0] != '{' && rest[0] != ' ') {
			continue
		}
		labels := map[string]string{}
		if strings.HasPrefix(rest, "{") {
			end := strings.LastIndex(rest, "}")
			for _, m := range labelPair.FindAllStringSubmatch(rest[:end], -1) {
				labels[m[1]] = m[2]
			}
			rest = rest[end+1:]
		}
		match := true
		for k, v := range want {
			match = match && labels[k] == v
		}
		if !match {
			continue
		}
		if v, err := strconv.ParseFloat(strings.TrimSpace(rest), 64); err == nil {
			total += v
		}
	}
	return total
}

// logLine is one JSON line of kaddie-tools' log.
type logLine map[string]any

func (l logLine) str(k string) string { s, _ := l[k].(string); return s }

// logs is the current pod's log, the JSON lines parsed.
func (a *toolsAPI) logs(t *testing.T) []logLine {
	t.Helper()
	return podJSONLog(t, a.pod, "kaddie-tools", false)
}

func podJSONLog(t *testing.T, pod, container string, previous bool) []logLine {
	t.Helper()
	args := []string{"-n", systemNamespace, "logs", "pod/" + pod, "-c", container}
	if previous {
		args = append(args, "--previous")
	}
	out, err := kubectlE(args...)
	if err != nil {
		t.Fatal(err)
	}
	var lines []logLine
	sc := bufio.NewScanner(strings.NewReader(out))
	sc.Buffer(make([]byte, 1<<20), 1<<20)
	for sc.Scan() {
		var l logLine
		if json.Unmarshal(sc.Bytes(), &l) == nil {
			lines = append(lines, l)
		}
	}
	return lines
}

func rawLogs(t *testing.T, deploy string) string {
	t.Helper()
	out, err := kubectlE("-n", systemNamespace, "logs", "deploy/"+deploy, "--all-containers")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// --- catalog helpers -------------------------------------------------------

func toolByWire(c api.Catalog, wire string) (api.ToolDef, bool) {
	for _, list := range [][]api.ToolDef{c.Tools, c.Deferred} {
		if i := slices.IndexFunc(list, func(d api.ToolDef) bool { return d.WireName == wire }); i >= 0 {
			return list[i], true
		}
	}
	return api.ToolDef{}, false
}

func unavailableReason(c api.Catalog, source, tool string) string {
	for _, u := range c.Unavailable {
		if u.Source == source && u.Tool == tool {
			return u.Reason
		}
	}
	return ""
}

// --- the ConfigMap ---------------------------------------------------------

func toolsConfigMap(t *testing.T) *corev1.ConfigMap {
	t.Helper()
	cm := &corev1.ConfigMap{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: toolsService}, cm); err != nil {
		t.Fatal(err)
	}
	return cm
}

// editToolsConfig rewrites config.yaml through edit, the way an operator
// edits the ConfigMap by hand, and returns the text it wrote.
func editToolsConfig(t *testing.T, edit func(cfg map[string]any)) string {
	t.Helper()
	cm := toolsConfigMap(t)
	cm.Data["config.yaml"] = applyEdit(t, cm.Data["config.yaml"], edit)
	if err := admin.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	return cm.Data["config.yaml"]
}

func setToolsConfigText(t *testing.T, text string) {
	t.Helper()
	cm := toolsConfigMap(t)
	cm.Data["config.yaml"] = text
	if err := admin.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
}

func configSource(t *testing.T, cfg map[string]any, name string) map[string]any {
	t.Helper()
	for _, s := range cfg["sources"].([]any) {
		if m := s.(map[string]any); m["name"] == name {
			return m
		}
	}
	t.Fatalf("config.yaml has no source %s", name)
	return nil
}

// nudgeKubelet annotates the pod, which makes the kubelet sync it and so
// refresh its ConfigMap volume now instead of at its next periodic sync.
// Only TT5's many reload cases use it; the 2-minute claims of TT6, TT7 and
// TT24 are measured without it.
func nudgeKubelet(t *testing.T, pod string) {
	t.Helper()
	patch := fmt.Sprintf(`{"metadata":{"annotations":{"e2e.kaddie.org/nudge":"%d"}}}`, time.Now().UnixNano())
	p := &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: pod, Namespace: systemNamespace}}
	if err := admin.Patch(ctx, p, client.RawPatch(types.MergePatchType, []byte(patch))); err != nil {
		t.Fatal(err)
	}
}

// waitReloads waits until kaddie_tools_config_reloads_total{outcome} passes
// from, and returns how long it took.
func (a *toolsAPI) waitReloads(t *testing.T, outcome string, from float64, timeout time.Duration, nudge bool) time.Duration {
	t.Helper()
	start := time.Now()
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(context.Context) (bool, error) {
		if nudge {
			nudgeKubelet(t, a.pod)
		}
		return a.metric(t, "kaddie_tools_config_reloads_total", map[string]string{"outcome": outcome}) > from, nil
	})
	if err != nil {
		t.Fatalf("no %s config reload within %s", outcome, timeout)
	}
	return time.Since(start)
}

// --- mock MCP records -------------------------------------------------------

func mcpRequests(t *testing.T, c *mcp.Client) []mcp.Request {
	t.Helper()
	reqs, err := c.Requests(ctx)
	if err != nil {
		t.Fatal(err)
	}
	return reqs
}

func mcpReset(t *testing.T, c *mcp.Client) {
	t.Helper()
	if err := c.Reset(ctx); err != nil {
		t.Fatal(err)
	}
}

// toolCalls are the tools/call requests the mock received for tool.
func toolCalls(reqs []mcp.Request, tool string) []mcp.Request {
	var out []mcp.Request
	for _, r := range reqs {
		var m struct {
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if r.RPCMethod == "tools/call" && json.Unmarshal([]byte(r.Body), &m) == nil && m.Params.Name == tool {
			out = append(out, r)
		}
	}
	return out
}

func requestsUnder(reqs []mcp.Request, prefix string) []mcp.Request {
	var out []mcp.Request
	for _, r := range reqs {
		if strings.HasPrefix(r.Path, prefix) {
			out = append(out, r)
		}
	}
	return out
}

func decodeEcho(t *testing.T, content string) mcp.Echo {
	t.Helper()
	var e mcp.Echo
	if err := json.Unmarshal([]byte(content), &e); err != nil {
		t.Fatalf("not an echo: %v\n%.300s", err, content)
	}
	return e
}

// --- LLM requests ------------------------------------------------------------

type llmTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"input_schema"`
}

func requestToolDefs(t *testing.T, body json.RawMessage) []llmTool {
	t.Helper()
	var req struct {
		Tools []llmTool `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	return req.Tools
}

func requestToolNames(t *testing.T, body json.RawMessage) []string {
	t.Helper()
	var names []string
	for _, d := range requestToolDefs(t, body) {
		names = append(names, d.Name)
	}
	return names
}

// requestTools is the tools array of an LLM request as the agent wrote it.
func requestTools(t *testing.T, body json.RawMessage) string {
	t.Helper()
	var req struct {
		Tools json.RawMessage `json:"tools"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		t.Fatal(err)
	}
	return string(req.Tools)
}
