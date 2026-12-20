package chart

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

// valuesFile writes values YAML to a file and returns the helm arguments
// that read it.
func valuesFile(t *testing.T, values string) []string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "values.yaml")
	if err := os.WriteFile(p, []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	return []string{"-f", p}
}

var yamlBlock = regexp.MustCompile("(?s)```yaml\n(tools:\n.*?)```")

// docsExamples are the values examples in docs/tools.md: every yaml block
// that starts with tools:. Keyed by the first source's name.
func docsExamples(t *testing.T) map[string]string {
	t.Helper()
	raw, err := os.ReadFile(testutil.Path("docs", "tools.md"))
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]string{}
	for _, m := range yamlBlock.FindAllStringSubmatch(string(raw), -1) {
		var v struct {
			Tools struct{ Sources []struct{ Name string } }
		}
		if err := yaml.Unmarshal([]byte(m[1]), &v); err != nil || len(v.Tools.Sources) == 0 {
			t.Fatalf("docs/tools.md example doesn't parse as values with a source: %v\n%s", err, m[1])
		}
		out[v.Tools.Sources[0].Name] = m[1]
	}
	if len(out) != 3 {
		t.Fatalf("docs/tools.md has %d values examples, want the grafana, catalog and prometheus ones", len(out))
	}
	return out
}

func toolsConfigOf(t *testing.T, objs []*unstructured.Unstructured) map[string]any {
	t.Helper()
	cm := find(objs, "ConfigMap", "kaddie-tools")
	if cm == nil {
		t.Fatal("no kaddie-tools ConfigMap")
	}
	raw, _, _ := unstructured.NestedString(cm.Object, "data", "config.yaml")
	var cfg map[string]any
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

type sourceRefs struct {
	Name   string
	Secret string
	TLS    struct {
		CAConfigMap      string `json:"caConfigMap"`
		CASecret         string `json:"caSecret"`
		ClientCertSecret string `json:"clientCertSecret"`
	}
}

// volumeRef is one volume of one workload that reads a Secret or ConfigMap.
type volumeRef struct{ workload, volume string }

// refsTo maps "Secret/<name>" and "ConfigMap/<name>" to every workload
// volume that reads it.
func refsTo(objs []*unstructured.Unstructured) map[string][]volumeRef {
	out := map[string][]volumeRef{}
	for _, o := range ofKind(objs, "Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob") {
		spec, _, _ := unstructured.NestedMap(o.Object, "spec", "template", "spec")
		for _, v := range asSlice(spec["volumes"]) {
			vm := v.(map[string]any)
			ref := volumeRef{o.GetName(), vm["name"].(string)}
			if s, ok := vm["secret"].(map[string]any); ok {
				out["Secret/"+s["secretName"].(string)] = append(out["Secret/"+s["secretName"].(string)], ref)
			}
			if c, ok := vm["configMap"].(map[string]any); ok {
				out["ConfigMap/"+c["name"].(string)] = append(out["ConfigMap/"+c["name"].(string)], ref)
			}
			proj, _ := vm["projected"].(map[string]any)
			for _, src := range asSlice(proj["sources"]) {
				if s, ok := src.(map[string]any)["secret"].(map[string]any); ok {
					out["Secret/"+s["name"].(string)] = append(out["Secret/"+s["name"].(string)], ref)
				}
			}
		}
	}
	return out
}

// mountsOf lists "<container>:<path>" for every mount of a volume in a pod.
func mountsOf(spec map[string]any, volume string) []string {
	var out []string
	for _, key := range []string{"containers", "initContainers"} {
		for _, c := range asSlice(spec[key]) {
			cm := c.(map[string]any)
			for _, m := range asSlice(cm["volumeMounts"]) {
				mm := m.(map[string]any)
				if mm["name"] == volume {
					out = append(out, cm["name"].(string)+":"+mm["mountPath"].(string))
					if mm["readOnly"] != true {
						out = append(out, "writable")
					}
				}
			}
		}
	}
	return out
}

const tlsSources = `
tools:
  sources:
    - name: mtls
      type: mcp
      url: https://mcp.example.com/mcp
      secret: mtls-token
      auth: { type: bearer, keys: { token: token } }
      tls: { caSecret: mtls-ca, clientCertSecret: mtls-client }
    - name: privateca
      type: mcp
      url: https://other.example.com/mcp
      tls: { caConfigMap: corp-ca, clientCertSecret: "" }
`

// TestTT3_SourceSecretsMountAtTheirPathsAndNowhereElse renders every example
// in docs/tools.md, and one with every TLS form (kaddie-tools tab §4.2): each
// source's Secret, CA and client certificate is one optional volume of
// kaddie-tools, mounted read-only at its path in that container only, and
// config.yaml names the same paths. The policy stays ingress-only (D5).
func TestTT3_SourceSecretsMountAtTheirPathsAndNowhereElse(t *testing.T) {
	cases := docsExamples(t)
	cases["tls"] = tlsSources
	for name, values := range cases {
		t.Run(name, func(t *testing.T) {
			var v struct {
				Tools struct{ Sources []sourceRefs }
			}
			if err := yaml.Unmarshal([]byte(values), &v); err != nil {
				t.Fatal(err)
			}
			objs := render(t, chartDir, valuesFile(t, values)...)
			spec := podSpec(t, find(objs, "Deployment", "kaddie-tools"))
			refs := refsTo(objs)
			cfg := toolsConfigOf(t, objs)
			rendered := map[string]map[string]any{}
			for _, s := range asSlice(cfg["sources"]) {
				rendered[s.(map[string]any)["name"].(string)] = s.(map[string]any)
			}
			want := 0
			check := func(src, ref, dir string, items []string, cfgPath string) {
				t.Helper()
				want++
				got := refs[ref]
				if len(got) != 1 || got[0].workload != "kaddie-tools" {
					t.Errorf("source %s: %s is read by %v, want one kaddie-tools volume", src, ref, got)
					return
				}
				vol := volumeNamed(spec, got[0].volume)
				body, _ := vol["secret"].(map[string]any)
				if body == nil {
					body, _ = vol["configMap"].(map[string]any)
				}
				if body["optional"] != true {
					t.Errorf("source %s: volume %v is not optional (D14)", src, vol)
				}
				var keys []string
				for _, it := range asSlice(body["items"]) {
					keys = append(keys, it.(map[string]any)["key"].(string))
				}
				if !slices.Equal(keys, items) {
					t.Errorf("source %s: %s projects keys %v, want %v", src, ref, keys, items)
				}
				if m := mountsOf(spec, got[0].volume); !slices.Equal(m, []string{"kaddie-tools:" + dir}) {
					t.Errorf("source %s: %s is mounted at %v, want kaddie-tools:%s read-only", src, ref, m, dir)
				}
				if cfgPath != dir && !strings.HasPrefix(cfgPath, dir+"/") {
					t.Errorf("source %s: config.yaml names %q, but %s is mounted at %s", src, cfgPath, ref, dir)
				}
			}
			for _, s := range v.Tools.Sources {
				dir := "/var/run/secrets/kaddie/sources/" + s.Name
				r := rendered[s.Name]
				tlsCfg, _ := r["tls"].(map[string]any)
				if s.Secret != "" {
					check(s.Name, "Secret/"+s.Secret, dir, nil, str(r["secretDir"]))
				} else if r["secretDir"] != nil {
					t.Errorf("source %s has no secret but config.yaml sets secretDir %v", s.Name, r["secretDir"])
				}
				switch {
				case s.TLS.CAConfigMap != "":
					check(s.Name, "ConfigMap/"+s.TLS.CAConfigMap, dir+"-ca", []string{"ca.crt"}, str(tlsCfg["caFile"]))
				case s.TLS.CASecret != "":
					check(s.Name, "Secret/"+s.TLS.CASecret, dir+"-ca", []string{"ca.crt"}, str(tlsCfg["caFile"]))
				}
				if s.TLS.ClientCertSecret != "" {
					check(s.Name, "Secret/"+s.TLS.ClientCertSecret, dir+"-client", []string{"tls.crt", "tls.key"}, str(tlsCfg["clientCertDir"]))
				} else if tlsCfg["clientCertDir"] != nil {
					t.Errorf("source %s has no client certificate but config.yaml sets clientCertDir", s.Name)
				}
			}
			n := 0
			for _, vol := range asSlice(spec["volumes"]) {
				if strings.HasPrefix(vol.(map[string]any)["name"].(string), "source-") {
					n++
				}
			}
			if n != want {
				t.Errorf("kaddie-tools has %d source volumes, want %d", n, want)
			}
			np := find(objs, "NetworkPolicy", "kaddie-tools")
			if types, _, _ := unstructured.NestedStringSlice(np.Object, "spec", "policyTypes"); !slices.Equal(types, []string{"Ingress"}) {
				t.Errorf("with sources, the kaddie-tools policyTypes = %v, want [Ingress] (D5)", types)
			}
		})
	}
}

func str(v any) string {
	s, _ := v.(string)
	return s
}

// TestToolsConfigMapCarriesTheConfigContract: config.yaml holds each source
// with resolved paths, auth defaulting to none, enabled defaulting to true and
// every limit written out, so kaddie-tools needs no defaults logic.
func TestToolsConfigMapCarriesTheConfigContract(t *testing.T) {
	objs := render(t, chartDir, valuesFile(t, `
tools:
  clusterDomain: k8s.example.org
  defaults:
    limits: { callsPerMinute: 30 }
  sources:
    - name: inventory
      type: http
      url: http://inventory.platform.svc.k8s.example.org:8080/api
      secret: tools-inventory
      auth: { type: basic, keys: { username: user, password: pass } }
      headers:
        X-Tenant: { value: sre }
        X-Key: { secretKey: apiKey }
      tls: { caSecret: inventory-ca, clientCertSecret: inventory-client }
      limits: { timeout: 3s, maxResultBytes: 131072 }
      tools:
        - name: get_host
          description: Return the inventory record of one host as JSON.
          inputs:
            host: { type: string, maxLength: 253 }
          required: [host]
          request:
            path: /hosts/{host}
            pathParams: { host: { input: host } }
    - name: docs
      type: mcp
      enabled: false
      url: https://docs-mcp.example.com/mcp
`)...)
	cfg := toolsConfigOf(t, objs)
	if cfg["clusterDomain"] != "k8s.example.org" {
		t.Errorf("clusterDomain = %v", cfg["clusterDomain"])
	}
	limits := func(timeout string, result int) map[string]any {
		return map[string]any{
			"timeout": timeout, "maxConcurrent": 4, "callsPerMinute": 30,
			"maxResultBytes": result, "maxResponseBytes": 8388608, "maxArgumentBytes": 16384,
		}
	}
	want := []any{
		map[string]any{
			"name": "inventory", "type": "http", "enabled": true,
			"url":       "http://inventory.platform.svc.k8s.example.org:8080/api",
			"secretDir": "/var/run/secrets/kaddie/sources/inventory",
			"auth":      map[string]any{"type": "basic", "keys": map[string]any{"username": "user", "password": "pass"}},
			"headers":   map[string]any{"X-Tenant": map[string]any{"value": "sre"}, "X-Key": map[string]any{"secretKey": "apiKey"}},
			"tls": map[string]any{
				"caFile":        "/var/run/secrets/kaddie/sources/inventory-ca/ca.crt",
				"clientCertDir": "/var/run/secrets/kaddie/sources/inventory-client",
			},
			"limits": limits("3s", 131072),
			"tools": []any{map[string]any{
				"name": "get_host", "description": "Return the inventory record of one host as JSON.",
				"inputs":   map[string]any{"host": map[string]any{"type": "string", "maxLength": 253}},
				"required": []any{"host"},
				"request":  map[string]any{"path": "/hosts/{host}", "pathParams": map[string]any{"host": map[string]any{"input": "host"}}},
			}},
		},
		map[string]any{
			"name": "docs", "type": "mcp", "enabled": false, "url": "https://docs-mcp.example.com/mcp",
			"auth": map[string]any{"type": "none"}, "limits": limits("10s", 65536),
		},
	}
	if !sameJSON(cfg["sources"], want) {
		got, _ := yaml.Marshal(cfg["sources"])
		t.Errorf("config.yaml sources =\n%s", got)
	}
	if !sameJSON(cfg["defaults"], map[string]any{"limits": limits("10s", 65536)}) {
		t.Errorf("defaults = %v", cfg["defaults"])
	}
}

func refused(t *testing.T, args []string, want ...string) {
	t.Helper()
	_, err := helmTemplate(chartDir, args...)
	if err == nil {
		t.Fatalf("rendered, want a refusal naming %q", want)
	}
	for _, w := range want {
		if !strings.Contains(err.Error(), w) {
			t.Errorf("refusal doesn't name %q:\n%v", w, err)
		}
	}
}

func sources(json string) []string { return []string{"--set-json", "tools.sources=" + json} }

const okDesc = `"description":"Return one record as JSON, nothing else."`

// TestTT5_HelmTemplateFailsNamingTheField covers the chart half of TT5: each
// mistake fails helm template with the path of the field.
func TestTT5_HelmTemplateFailsNamingTheField(t *testing.T) {
	long := strings.Repeat("a", 62)
	for _, tc := range []struct {
		name, sources string
		want          []string
	}{
		{"bad source name", `[{"name":"Grafana_1","type":"mcp","url":"https://g.example.com"}]`,
			[]string{"/tools/sources/0/name", "^[a-z][a-z0-9-]{0,23}$"}},
		{"source name over 24 characters", `[{"name":"a234567890123456789012345","type":"mcp","url":"https://g.example.com"}]`,
			[]string{"/tools/sources/0/name"}},
		{"two equal wire names", `[{"name":"g","type":"http","url":"https://g.example.com","tools":[
			{"name":"a.b",` + okDesc + `,"request":{"path":"/a"}},{"name":"a/b",` + okDesc + `,"request":{"path":"/b"}}]}]`,
			[]string{"tools.sources[0] (g).tools[1] (a/b)", "tools[0]", "g__a-b"}},
		{"wire name over 64 characters", `[{"name":"g","type":"http","url":"https://g.example.com","tools":[
			{"name":"` + long + `",` + okDesc + `,"request":{"path":"/a"}}]}]`,
			[]string{"tools.sources[0] (g).tools[0]", "g__" + long, "65 characters"}},
		{"http:// to a host outside the cluster", `[{"name":"g","type":"mcp","url":"http://grafana.example.com/mcp"}]`,
			[]string{"tools.sources[0] (g).url", "grafana.example.com", "https://"}},
		{"placeholder with no parameter", `[{"name":"g","type":"http","url":"https://g.example.com","tools":[
			{"name":"a",` + okDesc + `,"request":{"path":"/x/{id}"}}]}]`,
			[]string{"tools.sources[0] (g).tools[0] (a).request.path", "{id}", "pathParams"}},
	} {
		t.Run(tc.name, func(t *testing.T) { refused(t, sources(tc.sources), tc.want...) })
	}
	t.Run("a wire name of exactly 64 characters renders", func(t *testing.T) {
		render(t, chartDir, sources(`[{"name":"g","type":"http","url":"https://g.example.com","tools":[
			{"name":"`+long[:61]+`",`+okDesc+`,"request":{"path":"/a"}}]}]`)...)
	})
}

// TestToolsSourceRefusals: everything else values.schema.json and the
// templates refuse, each naming the field.
func TestToolsSourceRefusals(t *testing.T) {
	const mcp = `"type":"mcp","url":"https://m.example.com/mcp"`
	const http = `"type":"http","url":"https://h.example.com"`
	tool := func(body string) string {
		return `[{"name":"h",` + http + `,"tools":[{"name":"t",` + okDesc + `,` + body + `}]}]`
	}
	for _, tc := range []struct {
		name, sources string
		want          []string
	}{
		{"duplicate source names", `[{"name":"g",` + mcp + `},{"name":"g",` + mcp + `}]`,
			[]string{"tools.sources[1] (g)", "tools.sources[0]", "unique"}},
		{"git arrives with v2", `[{"name":"g","type":"git","url":"https://git.example.com"}]`,
			[]string{"/tools/sources/0/type", "git sources arrive with v2"}},
		{"unknown type", `[{"name":"g","type":"prometheus","url":"https://p.example.com"}]`,
			[]string{"/tools/sources/0/type"}},
		{"oauth2 arrives with v1.2", `[{"name":"g",` + mcp + `,"secret":"s","auth":{"type":"oauth2"}}]`,
			[]string{"/tools/sources/0/auth/type", "oauth2 client credentials arrive with v1.2"}},
		{"no credentialsSecret alias (D28)", `[{"name":"g",` + mcp + `,"credentialsSecret":"s"}]`,
			[]string{"/tools/sources/0", "credentialsSecret"}},
		{"a typo in a field", `[{"name":"g",` + mcp + `,"limit":{"timeout":"5s"}}]`,
			[]string{"/tools/sources/0", "limit"}},
		{"no url", `[{"name":"g","type":"mcp"}]`, []string{"/tools/sources/0", "url"}},
		{"url with userinfo", `[{"name":"g","type":"mcp","url":"https://u:p@m.example.com"}]`, []string{"/tools/sources/0/url"}},
		{"url with a query", `[{"name":"g","type":"mcp","url":"https://m.example.com/mcp?x=1"}]`, []string{"/tools/sources/0/url"}},
		{"url with a fragment", `[{"name":"g","type":"mcp","url":"https://m.example.com/mcp#x"}]`, []string{"/tools/sources/0/url"}},
		{"url with another scheme", `[{"name":"g","type":"mcp","url":"ftp://m.example.com"}]`, []string{"/tools/sources/0/url"}},
		{"http:// to a .svc host of another cluster domain", `[{"name":"g","type":"mcp","url":"http://m.ns.svc.other.local/mcp"}]`,
			[]string{"tools.sources[0] (g).url", ".svc.cluster.local"}},
		{"bad duration", `[{"name":"g",` + mcp + `,"limits":{"timeout":"ten seconds"}}]`, []string{"/tools/sources/0/limits/timeout"}},
		{"zero timeout", `[{"name":"g",` + mcp + `,"limits":{"timeout":"0s"}}]`, []string{"/tools/sources/0/limits/timeout"}},
		{"zero timeout in another unit", `[{"name":"g",` + mcp + `,"limits":{"timeout":"0.0m0ms"}}]`, []string{"/tools/sources/0/limits/timeout"}},
		{"header value with a control character", `[{"name":"g",` + mcp + `,"headers":{"X-A":{"value":"a\nb"}}}]`,
			[]string{"/tools/sources/0/headers/X-A/value"}},
		{"mcp overrides equal once mapped", `[{"name":"g",` + mcp + `,"tools":[{"name":"a.b"},{"name":"a-b"}]}]`,
			[]string{"tools.sources[0] (g).tools[1]", "tools[0]", "g__a-b"}},
		{"http description under 20 characters once trimmed", `[{"name":"h",` + http + `,"tools":[{"name":"t","description":"  short desc         ","request":{"path":"/"}}]}]`,
			[]string{"tools.sources[0] (h).tools[0] (t).description", "20"}},
		{"array input in a path segment", tool(`"inputs":{"ids":{"type":"array","items":{"type":"string"},"maxItems":3}},"required":["ids"],"request":{"path":"/items/{ids}","pathParams":{"ids":{"input":"ids"}}}`),
			[]string{"tools.sources[0] (h).tools[0] (t).request.pathParams.ids", "array"}},
		{"empty path constant", tool(`"request":{"path":"/s/{v}","pathParams":{"v":{"value":""}}}`),
			[]string{"tools.sources[0] (h).tools[0] (t).request.pathParams.v", `""`}},
		{"dot path constant", tool(`"request":{"path":"/s/{v}","pathParams":{"v":{"value":"."}}}`),
			[]string{"tools.sources[0] (h).tools[0] (t).request.pathParams.v", `"."`}},
		{"dot-dot path constant", tool(`"request":{"path":"/s/{v}","pathParams":{"v":{"value":".."}}}`),
			[]string{"tools.sources[0] (h).tools[0] (t).request.pathParams.v", `".."`}},
		{"result cap under 1 KiB", `[{"name":"g",` + mcp + `,"limits":{"maxResultBytes":100}}]`, []string{"/tools/sources/0/limits/maxResultBytes"}},
		{"Authorization header", `[{"name":"g",` + mcp + `,"headers":{"Authorization":{"value":"x"}}}]`,
			[]string{"/tools/sources/0/headers/Authorization", "put a credential in auth"}},
		{"forbidden header in another case", `[{"name":"g",` + mcp + `,"headers":{"transfer-ENCODING":{"value":"x"}}}]`,
			[]string{"/tools/sources/0/headers/transfer-ENCODING"}},
		{"Mcp- header", `[{"name":"g",` + mcp + `,"headers":{"Mcp-Session-Id":{"value":"x"}}}]`,
			[]string{"/tools/sources/0/headers/Mcp-Session-Id"}},
		{"Host header", `[{"name":"g",` + mcp + `,"headers":{"host":{"value":"x"}}}]`, []string{"/tools/sources/0/headers/host"}},
		{"header with value and secretKey", `[{"name":"g",` + mcp + `,"secret":"s","headers":{"X-K":{"value":"x","secretKey":"k"}}}]`,
			[]string{"/tools/sources/0/headers/X-K", "oneOf"}},
		{"header with neither", `[{"name":"g",` + mcp + `,"headers":{"X-K":{}}}]`, []string{"/tools/sources/0/headers/X-K"}},
		{"secretKey header without a secret", `[{"name":"g",` + mcp + `,"headers":{"X-K":{"secretKey":"k"}}}]`,
			[]string{"tools.sources[0] (g).headers.X-K", "sets no secret"}},
		{"bearer without a secret", `[{"name":"g",` + mcp + `,"auth":{"type":"bearer","keys":{"token":"t"}}}]`,
			[]string{"/tools/sources/0", "secret"}},
		{"bearer without keys", `[{"name":"g",` + mcp + `,"secret":"s","auth":{"type":"bearer"}}]`,
			[]string{"/tools/sources/0/auth", "keys"}},
		{"basic without password", `[{"name":"g",` + mcp + `,"secret":"s","auth":{"type":"basic","keys":{"username":"u"}}}]`,
			[]string{"/tools/sources/0/auth/keys", "password"}},
		{"bearer with an extra key", `[{"name":"g",` + mcp + `,"secret":"s","auth":{"type":"bearer","keys":{"token":"t","user":"u"}}}]`,
			[]string{"/tools/sources/0/auth/keys", "user"}},
		{"none with keys", `[{"name":"g",` + mcp + `,"auth":{"type":"none","keys":{"token":"t"}}}]`,
			[]string{"/tools/sources/0/auth/keys"}},
		{"both CA sources", `[{"name":"g",` + mcp + `,"tls":{"caConfigMap":"a","caSecret":"b"}}]`,
			[]string{"/tools/sources/0/tls/caSecret", "give the CA bundle in one of them"}},
		{"insecureSkipVerify", `[{"name":"g",` + mcp + `,"tls":{"insecureSkipVerify":true}}]`,
			[]string{"/tools/sources/0/tls", "insecureSkipVerify"}},
		{"mcp tool with request and required", `[{"name":"g",` + mcp + `,"tools":[{"name":"q","required":["x"],"request":{"path":"/"}}]}]`,
			[]string{"/tools/sources/0/tools/0", "request", "required"}},
		{"mcp overlay that isn't a tightening field", `[{"name":"g",` + mcp + `,"tools":[{"name":"q","inputs":{"x":{"type":"string"}}}]}]`,
			[]string{"/tools/sources/0/tools/0/inputs/x", "type"}},
		{"mcp tool listed twice", `[{"name":"g",` + mcp + `,"tools":[{"name":"q"},{"name":"q"}]}]`,
			[]string{"tools.sources[0] (g).tools[1]", "q"}},
		{"http tool without a description", `[{"name":"h",` + http + `,"tools":[{"name":"t","request":{"path":"/"}}]}]`,
			[]string{"/tools/sources/0/tools/0", "description"}},
		{"http description under 20 characters", `[{"name":"h",` + http + `,"tools":[{"name":"t","description":"Get a host.","request":{"path":"/"}}]}]`,
			[]string{"/tools/sources/0/tools/0/description", "20"}},
		{"http tool without a request", `[{"name":"h",` + http + `,"tools":[{"name":"t",` + okDesc + `}]}]`,
			[]string{"/tools/sources/0/tools/0", "request"}},
		{"path without a leading slash", tool(`"request":{"path":"hosts"}`), []string{"/tools/sources/0/tools/0/request/path"}},
		{"path with a query", tool(`"request":{"path":"/hosts?x=1"}`), []string{"/tools/sources/0/tools/0/request/path"}},
		{"unmatched brace", tool(`"request":{"path":"/hosts/{id"}`), []string{"tools.sources[0] (h).tools[0] (t).request.path", "unmatched"}},
		{"pathParams entry not in the path", tool(`"inputs":{"id":{"type":"string"}},"required":["id"],"request":{"path":"/hosts","pathParams":{"id":{"input":"id"}}}`),
			[]string{"tools.sources[0] (h).tools[0] (t).request.pathParams.id", "no {id} placeholder"}},
		{"path input not required", tool(`"inputs":{"id":{"type":"string"}},"request":{"path":"/hosts/{id}","pathParams":{"id":{"input":"id"}}}`),
			[]string{"tools.sources[0] (h).tools[0] (t).request.pathParams.id", "required"}},
		{"reference to an undeclared input", tool(`"request":{"path":"/hosts","queryParams":{"q":{"input":"query"}}}`),
			[]string{"tools.sources[0] (h).tools[0] (t).request.queryParams.q", "query"}},
		{"unused input", tool(`"inputs":{"id":{"type":"string"}},"request":{"path":"/hosts"}`),
			[]string{"tools.sources[0] (h).tools[0] (t).inputs.id", "never sent"}},
		{"required names no input", tool(`"required":["id"],"request":{"path":"/hosts"}`),
			[]string{"tools.sources[0] (h).tools[0] (t).required", "id"}},
		{"value reference with input and value", tool(`"inputs":{"q":{"type":"string"}},"request":{"path":"/","queryParams":{"q":{"input":"q","value":"x"}}}`),
			[]string{"/tools/sources/0/tools/0/request/queryParams/q"}},
		{"numeric constant", tool(`"request":{"path":"/","queryParams":{"limit":{"value":500}}}`),
			[]string{"/tools/sources/0/tools/0/request/queryParams/limit/value"}},
		{"object input type", tool(`"inputs":{"q":{"type":"object"}},"request":{"path":"/","queryParams":{"q":{"input":"q"}}}`),
			[]string{"/tools/sources/0/tools/0/inputs/q/type"}},
		{"array without maxItems", tool(`"inputs":{"q":{"type":"array","items":{"type":"string"}}},"request":{"path":"/","queryParams":{"q":{"input":"q"}}}`),
			[]string{"/tools/sources/0/tools/0/inputs/q", "maxItems"}},
		{"array over 20 items", tool(`"inputs":{"q":{"type":"array","items":{"type":"string"},"maxItems":21}},"request":{"path":"/","queryParams":{"q":{"input":"q"}}}`),
			[]string{"/tools/sources/0/tools/0/inputs/q/maxItems"}},
		{"array of numbers", tool(`"inputs":{"q":{"type":"array","items":{"type":"number"},"maxItems":5}},"request":{"path":"/","queryParams":{"q":{"input":"q"}}}`),
			[]string{"/tools/sources/0/tools/0/inputs/q/items/type"}},
		{"two sources mounting at one path", `[{"name":"g",` + mcp + `,"tls":{"caSecret":"c"}},{"name":"g-ca",` + mcp + `,"secret":"s"}]`,
			[]string{"tools.sources", "/var/run/secrets/kaddie/sources/g-ca/", "g and g-ca"}},
	} {
		t.Run(tc.name, func(t *testing.T) { refused(t, sources(tc.sources), tc.want...) })
	}
	t.Run("zero default timeout", func(t *testing.T) {
		refused(t, []string{"--set", "tools.defaults.limits.timeout=0ms"}, "/tools/defaults/limits/timeout")
	})
}

// TestToolsSourcesThatRender: values at the edges of the rules render, and
// kaddie-tools parses the config.yaml they render.
func TestToolsSourcesThatRender(t *testing.T) {
	for name, args := range map[string][]string{
		"http:// to .svc": sources(`[{"name":"a","type":"mcp","url":"http://a.ns.svc:8000/mcp"}]`),
		"http:// to .svc.cluster.local, upper case": sources(`[{"name":"a","type":"mcp","url":"http://A.NS.SVC.Cluster.Local"}]`),
		"http:// to .svc of a custom cluster domain": append(sources(`[{"name":"a","type":"mcp","url":"http://a.ns.svc.k8s.example.org/mcp"}]`),
			"--set", "tools.clusterDomain=k8s.example.org"),
		"https:// with a port and an IP host": sources(`[{"name":"a","type":"mcp","url":"https://10.0.0.7:8443/mcp"}]`),
		"mcp with overrides and a fixed value": sources(`[{"name":"a","type":"mcp","url":"https://m.example.com","tools":[
			{"name":"q.v2/x","description":"x","inputs":{"uid":{"value":"abc"},"n":{"maximum":5,"enum":[1,2]}}}]}]`),
		"http tool with no inputs": sources(`[{"name":"a","type":"http","url":"https://h.example.com","tools":[
			{"name":"health",` + okDesc + `,"request":{"path":"/healthz"}}]}]`),
		"http array input and constants": sources(`[{"name":"a","type":"http","url":"https://h.example.com/base","tools":[
			{"name":"t",` + okDesc + `,"inputs":{"ids":{"type":"array","items":{"type":"integer"},"maxItems":20},"id":{"type":"string"}},
			 "required":["id"],"request":{"path":"/x/{id}/{fixed}","pathParams":{"id":{"input":"id"},"fixed":{"value":"v1"}},
			 "queryParams":{"id[]":{"input":"ids"}}}}]}]`),
		"secret without auth, empty clientCertSecret": sources(`[{"name":"a","type":"mcp","url":"https://m.example.com","secret":"s",
			"headers":{"X-K":{"secretKey":"k"}},"tls":{"clientCertSecret":"","caSecret":""}}]`),
		"durations that aren't zero": sources(`[{"name":"a","type":"mcp","url":"https://m.example.com","limits":{"timeout":"0.5s"}},
			{"name":"b","type":"mcp","url":"https://n.example.com","limits":{"timeout":"1m0s"}}]`),
		"a header value with a tab and non-ASCII": sources(`[{"name":"a","type":"mcp","url":"https://m.example.com","headers":{"X-A":{"value":"a\tb é"}}}]`),
		"an http description of 20 characters once trimmed": sources(`[{"name":"a","type":"http","url":"https://h.example.com","tools":[
			{"name":"t","description":"  Get one host record. ","request":{"path":"/"}}]}]`),
		"path constants that are segments": sources(`[{"name":"a","type":"http","url":"https://h.example.com","tools":[
			{"name":"t",` + okDesc + `,"request":{"path":"/{a}/{b}","pathParams":{"a":{"value":"..."},"b":{"value":"a/b"}}}}]}]`),
		"tools.enabled=false ignores sources": append(sources(`[{"name":"a","type":"mcp","url":"http://outside.example.com"}]`),
			"--set", "tools.enabled=false"),
	} {
		t.Run(name, func(t *testing.T) {
			if name == "tools.enabled=false ignores sources" {
				if _, err := helmTemplate(chartDir, args...); err != nil {
					t.Fatalf("a render without kaddie-tools checked its sources: %v", err)
				}
				return
			}
			parses(t, render(t, chartDir, args...))
		})
	}
}

// parses hands the rendered config.yaml to the parser kaddie-tools runs.
func parses(t *testing.T, objs []*unstructured.Unstructured) {
	t.Helper()
	raw, _, _ := unstructured.NestedString(find(objs, "ConfigMap", "kaddie-tools").Object, "data", "config.yaml")
	if _, err := config.Parse([]byte(raw)); err != nil {
		t.Errorf("kaddie-tools refuses the rendered config.yaml: %v\n%s", err, raw)
	}
}

// TestToolsConfigOnlyChangesDoNotRollThePods: kaddie-tools reloads its
// ConfigMap in place (D11), so a change that touches only config.yaml leaves
// the pod template as it is. A new Secret volume changes it (§5.4).
func TestToolsConfigOnlyChangesDoNotRollThePods(t *testing.T) {
	podTemplate := func(t *testing.T, values string) any {
		t.Helper()
		d := toolsDeployment(t, valuesFile(t, values)...)
		tmpl, _, _ := unstructured.NestedMap(d.Object, "spec", "template")
		return tmpl
	}
	const base = `
tools:
  sources:
    - name: grafana
      type: mcp
      url: http://grafana-mcp.monitoring.svc:8000/mcp
      secret: tools-grafana
      auth: { type: bearer, keys: { token: token } }
`
	before := podTemplate(t, base)
	for name, values := range map[string]string{
		"limits and a new tool": base + `      limits: { timeout: 30s }
      tools: [{ name: query_loki_logs, inputs: { limit: { maximum: 100 } } }]
`,
		"disabled": base + "      enabled: false\n",
		"defaults": base + "  defaults: { limits: { callsPerMinute: 10 } }\n",
		"a new source without a Secret": base + `    - name: catalog
      type: http
      url: https://catalog.example.com
`,
	} {
		t.Run(name, func(t *testing.T) {
			if after := podTemplate(t, values); !sameJSON(before, after) {
				t.Errorf("a config-only change altered the pod template, which rolls every replica")
			}
		})
	}
	t.Run("a new Secret changes the pod template", func(t *testing.T) {
		if sameJSON(before, podTemplate(t, base+"      tls: { caSecret: grafana-ca }\n")) {
			t.Error("a new CA Secret volume left the pod template unchanged")
		}
	})
}

// TestInstallNotes_ToolSourceSecretsNameTheirKeys: the notes give each
// source's Secret with the keys auth.keys and headers name, and the command
// that creates it.
func TestInstallNotes_ToolSourceSecretsNameTheirKeys(t *testing.T) {
	probe := t.TempDir()
	copyDir(t, chartDir, probe)
	if err := os.WriteFile(filepath.Join(probe, "templates", "zz-notes-probe.yaml"), []byte(notesProbe), 0o600); err != nil {
		t.Fatal(err)
	}
	examples := docsExamples(t)
	for name, tc := range map[string]struct {
		values string
		want   []string
	}{
		"catalog": {examples["catalog"], []string{
			"Tool source catalog reads its credential from the Secret tools-catalog, key apiKey.",
			"kubectl -n kaddie-system create secret generic tools-catalog --from-literal=apiKey=<apiKey>\n",
			"kubectl -n kaddie-system create configmap internal-ca --from-file=ca.crt=<CA bundle>\n",
		}},
		"grafana": {examples["grafana"], []string{
			"Tool source grafana reads its credential from the Secret tools-grafana, key token.",
			"kubectl -n kaddie-system create secret generic tools-grafana --from-literal=token=<token>\n",
			"give each source a credential that can only read",
		}},
		"tls": {tlsSources, []string{
			"Tool source mtls trusts the CA bundle in the Secret mtls-ca, key ca.crt.",
			"kubectl -n kaddie-system create secret generic mtls-ca --from-file=ca.crt=<CA bundle>\n",
			"kubectl -n kaddie-system create secret tls mtls-client --cert=<client certificate> --key=<its key>\n",
		}},
		"shared Secret": {`
tools:
  sources:
    - { name: a, type: mcp, url: "https://a.example.com", secret: shared, auth: { type: basic, keys: { username: user, password: pass } } }
    - { name: b, type: mcp, url: "https://b.example.com", secret: shared, headers: { X-Key: { secretKey: apiKey } } }
`, []string{
			"Tool source a reads its credential from the Secret shared, keys pass, user.\nTool source b reads its credential from the Secret shared, key apiKey.",
			"create secret generic shared --from-literal=pass=<pass> --from-literal=user=<user> --from-literal=apiKey=<apiKey>\n",
		}},
	} {
		t.Run(name, func(t *testing.T) {
			cm := find(render(t, probe, valuesFile(t, tc.values)...), "ConfigMap", "notes-probe")
			text, _, _ := unstructured.NestedString(cm.Object, "data", "secrets")
			for _, w := range tc.want {
				if !strings.Contains(text, w) {
					t.Errorf("the notes lack %q:\n%s", w, text)
				}
			}
		})
	}
}
