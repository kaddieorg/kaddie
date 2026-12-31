package chart

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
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
	if len(out) != 5 {
		t.Fatalf("docs/tools.md has %d values examples, want the grafana, catalog, prometheus, OAuth and git ones", len(out))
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
				if mm["name"] != volume {
					continue
				}
				out = append(out, cm["name"].(string)+":"+mm["mountPath"].(string))
				if mm["readOnly"] != true {
					out = append(out, "writable")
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
// kaddie-tools derives the same paths from config.yaml. The policy stays
// ingress-only (D5).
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
			parsed := map[string]config.Source{}
			for _, s := range parsedConfig(t, objs).Sources {
				parsed[s.Name] = s
			}
			uniqueMounts(t, spec)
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
					t.Errorf("source %s: kaddie-tools reads %q, but %s is mounted at %s", src, cfgPath, ref, dir)
				}
			}
			for _, s := range v.Tools.Sources {
				dir := "/var/run/secrets/kaddie/sources/" + s.Name
				p, ok := parsed[s.Name]
				if !ok {
					t.Errorf("kaddie-tools doesn't serve source %s", s.Name)
					continue
				}
				if s.Secret != "" {
					check(s.Name, "Secret/"+s.Secret, dir, nil, p.SecretDir)
				} else if p.SecretDir != "" {
					t.Errorf("source %s has no secret but kaddie-tools reads %s", s.Name, p.SecretDir)
				}
				switch {
				case s.TLS.CAConfigMap != "":
					check(s.Name, "ConfigMap/"+s.TLS.CAConfigMap, dir+"-ca", []string{"ca.crt"}, p.TLS.CAFile)
				case s.TLS.CASecret != "":
					check(s.Name, "Secret/"+s.TLS.CASecret, dir+"-ca", []string{"ca.crt"}, p.TLS.CAFile)
				}
				if s.TLS.ClientCertSecret != "" {
					check(s.Name, "Secret/"+s.TLS.ClientCertSecret, dir+"-client", []string{"tls.crt", "tls.key"}, p.TLS.ClientCertDir)
				} else if p.TLS.ClientCertDir != "" {
					t.Errorf("source %s has no client certificate but kaddie-tools reads %s", s.Name, p.TLS.ClientCertDir)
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

// TestToolsConfigMapCarriesTheConfigContract: config.yaml holds tools.sources
// exactly as written in values, and kaddie-tools derives the rest: the mount
// paths from each name, auth defaulting to none, enabled defaulting to true
// and every limit merged over the defaults.
func TestToolsConfigMapCarriesTheConfigContract(t *testing.T) {
	const sourcesYAML = `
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
`
	objs := render(t, chartDir, valuesFile(t, `
tools:
  clusterDomain: k8s.example.org
  defaults:
    limits: { callsPerMinute: 30 }
  sources:`+sourcesYAML)...)
	cfg := toolsConfigOf(t, objs)
	if cfg["clusterDomain"] != "k8s.example.org" {
		t.Errorf("clusterDomain = %v", cfg["clusterDomain"])
	}
	var written any
	if err := yaml.Unmarshal([]byte(sourcesYAML), &written); err != nil {
		t.Fatal(err)
	}
	if !sameJSON(cfg["sources"], written) {
		got, _ := yaml.Marshal(cfg["sources"])
		t.Errorf("config.yaml sources aren't the values as written:\n%s", got)
	}
	defaults := config.Limits{Timeout: 10 * time.Second, MaxConcurrent: 4, CallsPerMinute: 30, MaxResultBytes: 65536, MaxResponseBytes: 8388608, MaxArgumentBytes: 16384}
	if !sameJSON(cfg["defaults"], map[string]any{"limits": map[string]any{
		"timeout": "10s", "maxConcurrent": 4, "callsPerMinute": 30, "maxResultBytes": 65536, "maxResponseBytes": 8388608, "maxArgumentBytes": 16384,
	}}) {
		t.Errorf("defaults = %v", cfg["defaults"])
	}
	c := parsedConfig(t, objs)
	if len(c.Sources) != 3 || c.Sources[2].Name != config.GitName || len(c.Invalid) != 0 {
		t.Fatalf("parsed = %+v", c)
	}
	inv, docs := c.Sources[0], c.Sources[1]
	root := "/var/run/secrets/kaddie/sources/"
	invLimits := defaults
	invLimits.Timeout, invLimits.MaxResultBytes = 3*time.Second, 131072
	if inv.SecretDir != root+"inventory" || inv.TLS != (config.TLS{CAFile: root + "inventory-ca/ca.crt", ClientCertDir: root + "inventory-client"}) || !inv.Enabled || inv.Limits != invLimits || inv.Auth.Type != config.AuthBasic {
		t.Errorf("inventory = %+v", inv)
	}
	if docs.SecretDir != "" || docs.TLS != (config.TLS{}) || docs.Enabled || docs.Limits != defaults || docs.Auth.Type != config.AuthNone {
		t.Errorf("docs = %+v", docs)
	}
}

// TestTT20_TheChartMountsAndListsAnOAuth2SourcesKeys: an oauth2 source needs
// no template of its own. Its Secret is mounted and the install notes name
// both keys.
func TestTT20_TheChartMountsAndListsAnOAuth2SourcesKeys(t *testing.T) {
	probe := t.TempDir()
	copyDir(t, chartDir, probe)
	if err := os.WriteFile(filepath.Join(probe, "templates", "zz-notes-probe.yaml"), []byte(notesProbe), 0o600); err != nil {
		t.Fatal(err)
	}
	objs := render(t, probe, sources(`[{"name":"datadog","type":"http","url":"https://api.example-saas.com","secret":"tools-datadog",
		"auth":{"type":"oauth2","keys":{"clientId":"clientId","clientSecret":"clientSecret"},
		"oauth2":{"tokenUrl":"https://api.example-saas.com/oauth2/token","scopes":["metrics_read","logs_read"],"audience":"","clientAuth":"basic"}}}]`)...)
	if c := parsedConfig(t, objs); len(c.Invalid) != 0 || c.Sources[0].Auth.OAuth2 == nil {
		t.Fatalf("kaddie-tools parsed %+v", c)
	}
	if got := refsTo(objs)["Secret/tools-datadog"]; len(got) != 1 || got[0].workload != "kaddie-tools" {
		t.Errorf("tools-datadog is read by %v", got)
	}
	notes, _, _ := unstructured.NestedString(find(objs, "ConfigMap", "notes-probe").Object, "data", "secrets")
	for _, want := range []string{"Secret tools-datadog, keys clientId, clientSecret.", "--from-literal=clientId=<clientId> --from-literal=clientSecret=<clientSecret>"} {
		if !strings.Contains(notes, want) {
			t.Errorf("the notes don't say %q:\n%s", want, notes)
		}
	}
}

// parsedConfig is the rendered config.yaml as kaddie-tools parses it.
func parsedConfig(t *testing.T, objs []*unstructured.Unstructured) *config.Config {
	t.Helper()
	raw, _, _ := unstructured.NestedString(find(objs, "ConfigMap", "kaddie-tools").Object, "data", "config.yaml")
	c, err := config.Parse([]byte(raw))
	if err != nil {
		t.Fatalf("kaddie-tools refuses the rendered config.yaml: %v\n%s", err, raw)
	}
	return c
}

// uniqueMounts fails on a volume name that isn't a DNS-1123 label, two
// volumes with one name or two mounts at one path, which the API server
// would refuse.
func uniqueMounts(t *testing.T, spec map[string]any) {
	t.Helper()
	seen := map[string]bool{}
	for _, v := range asSlice(spec["volumes"]) {
		vol := v.(map[string]any)["name"].(string)
		if errs := validation.IsDNS1123Label(vol); len(errs) != 0 {
			t.Errorf("volume name %q: %s", vol, strings.Join(errs, "; "))
		}
		name := "volume " + vol
		if seen[name] {
			t.Errorf("two volumes are named %s", name)
		}
		seen[name] = true
	}
	for _, c := range asSlice(spec["containers"]) {
		for _, m := range asSlice(c.(map[string]any)["volumeMounts"]) {
			mm := m.(map[string]any)
			path := "path " + mm["mountPath"].(string)
			if seen[path] {
				t.Errorf("two mounts are at %s", path)
			}
			seen[path] = true
			if !seen["volume "+mm["name"].(string)] {
				t.Errorf("mount %v names no volume", mm)
			}
		}
	}
}

// offline renders sources and returns what kaddie-tools says of each invalid
// one, as "name path: problem", and the names it serves besides git, which
// every config has. The render must
// succeed and its pod must be one the API server accepts.
func offline(t *testing.T, args []string) (bad, ok []string) {
	t.Helper()
	objs := render(t, chartDir, args...)
	uniqueMounts(t, podSpec(t, find(objs, "Deployment", "kaddie-tools")))
	c := parsedConfig(t, objs)
	for _, inv := range c.Invalid {
		bad = append(bad, inv.Name+" "+inv.Err.Path+": "+inv.Err.Problem)
	}
	for _, s := range c.Sources {
		if s.Name != config.GitName {
			ok = append(ok, s.Name)
		}
	}
	return bad, ok
}

func sources(json string) []string { return []string{"--set-json", "tools.sources=" + json} }

const okDesc = `"description":"Return one record as JSON, nothing else."`

// wentOffline renders sources and checks that kaddie-tools takes each of
// them offline with ConfigInvalid, its error starting "<name> <key>:" as each
// of want says, and serves none.
func wentOffline(t *testing.T, args []string, want ...string) {
	t.Helper()
	bad, ok := offline(t, args)
	if len(bad) != len(want) || len(ok) != 0 {
		t.Fatalf("invalid = %q, valid = %v; want %q invalid and none valid", bad, ok, want)
	}
	for i, w := range want {
		if !strings.HasPrefix(bad[i], w) {
			t.Errorf("invalid[%d] = %q, want it to start %q", i, bad[i], w)
		}
	}
}

// TestTT5_HelmTemplateRendersAMistakeInASource covers the chart half of TT5:
// helm template never fails for a mistake inside tools.sources. It renders a
// pod the API server accepts, and kaddie-tools takes the source offline with
// ConfigInvalid, naming the key.
func TestTT5_HelmTemplateRendersAMistakeInASource(t *testing.T) {
	long := strings.Repeat("a", 62)
	for _, tc := range []struct {
		name, sources string
		want          []string
	}{
		{"bad source name", `[{"name":"Grafana_1","type":"mcp","url":"https://g.example.com"}]`,
			[]string{"Grafana_1 sources[0].name:"}},
		{"source name over 24 characters", `[{"name":"a234567890123456789012345","type":"mcp","url":"https://g.example.com"}]`,
			[]string{"a234567890123456789012345 sources[0].name:"}},
		{"two equal wire names", `[{"name":"g","type":"http","url":"https://g.example.com","tools":[
			{"name":"a.b",` + okDesc + `,"request":{"path":"/a"}},{"name":"a/b",` + okDesc + `,"request":{"path":"/b"}}]}]`,
			[]string{"g sources[0].tools[1].name:"}},
		{"wire name over 64 characters", `[{"name":"g","type":"http","url":"https://g.example.com","tools":[
			{"name":"` + long + `",` + okDesc + `,"request":{"path":"/a"}}]}]`,
			[]string{"g sources[0].tools[0].name:"}},
		{"http:// to a host outside the cluster", `[{"name":"g","type":"mcp","url":"http://grafana.example.com/mcp"}]`,
			[]string{"g sources[0].url:"}},
		{"placeholder with no parameter", `[{"name":"g","type":"http","url":"https://g.example.com","tools":[
			{"name":"a",` + okDesc + `,"request":{"path":"/x/{id}"}}]}]`,
			[]string{"g sources[0].tools[0].request.pathParams:"}},
		{"two sources with one name and one Secret", `[{"name":"g","type":"mcp","url":"https://m.example.com/mcp","secret":"s"},
			{"name":"g","type":"mcp","url":"https://m.example.com/mcp","secret":"s"}]`,
			[]string{"g sources[0].name:", "g sources[1].name:"}},
	} {
		t.Run(tc.name, func(t *testing.T) { wentOffline(t, sources(tc.sources), tc.want...) })
	}
	t.Run("a wire name of exactly 64 characters renders", func(t *testing.T) {
		render(t, chartDir, sources(`[{"name":"g","type":"http","url":"https://g.example.com","tools":[
			{"name":"`+long[:61]+`",`+okDesc+`,"request":{"path":"/a"}}]}]`)...)
	})
}

// TestToolsSourceRefusals: every other mistake in a source renders, and
// kaddie-tools takes the source offline naming the key.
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
		{"git source under another name", `[{"name":"g","type":"git"}]`,
			[]string{"g sources[0].name:"}},
		{"unknown type", `[{"name":"g","type":"prometheus","url":"https://p.example.com"}]`,
			[]string{"g sources[0].type:"}},
		{"oauth2 without its block", `[{"name":"g",` + mcp + `,"secret":"s","auth":{"type":"oauth2","keys":{"clientId":"id","clientSecret":"s"}}}]`,
			[]string{"g sources[0].auth.oauth2:"}},
		{"no credentialsSecret alias (D28)", `[{"name":"g",` + mcp + `,"credentialsSecret":"s"}]`,
			[]string{"g sources[0].credentialsSecret:"}},
		{"a typo in a field", `[{"name":"g",` + mcp + `,"limit":{"timeout":"5s"}}]`,
			[]string{"g sources[0].limit:"}},
		{"no url", `[{"name":"g","type":"mcp"}]`, []string{"g sources[0].url:"}},
		{"url with userinfo", `[{"name":"g","type":"mcp","url":"https://u:p@m.example.com"}]`, []string{"g sources[0].url:"}},
		{"url with a query", `[{"name":"g","type":"mcp","url":"https://m.example.com/mcp?x=1"}]`, []string{"g sources[0].url:"}},
		{"url with a fragment", `[{"name":"g","type":"mcp","url":"https://m.example.com/mcp#x"}]`, []string{"g sources[0].url:"}},
		{"url with another scheme", `[{"name":"g","type":"mcp","url":"ftp://m.example.com"}]`, []string{"g sources[0].url:"}},
		{"http:// to a .svc host of another cluster domain", `[{"name":"g","type":"mcp","url":"http://m.ns.svc.other.local/mcp"}]`,
			[]string{"g sources[0].url:"}},
		{"bad duration", `[{"name":"g",` + mcp + `,"limits":{"timeout":"ten seconds"}}]`, []string{"g sources[0].limits.timeout:"}},
		{"zero timeout", `[{"name":"g",` + mcp + `,"limits":{"timeout":"0s"}}]`, []string{"g sources[0].limits.timeout:"}},
		{"zero timeout in another unit", `[{"name":"g",` + mcp + `,"limits":{"timeout":"0.0m0ms"}}]`, []string{"g sources[0].limits.timeout:"}},
		{"header value with a control character", `[{"name":"g",` + mcp + `,"headers":{"X-A":{"value":"a\nb"}}}]`,
			[]string{"g sources[0].headers.X-A.value:"}},
		{"mcp overrides equal once mapped", `[{"name":"g",` + mcp + `,"tools":[{"name":"a.b"},{"name":"a-b"}]}]`,
			[]string{"g sources[0].tools[1].name:"}},
		{"http description under 20 characters once trimmed", `[{"name":"h",` + http + `,"tools":[{"name":"t","description":"  short desc         ","request":{"path":"/"}}]}]`,
			[]string{"h sources[0].tools[0].description:"}},
		{"array input in a path segment", tool(`"inputs":{"ids":{"type":"array","items":{"type":"string"},"maxItems":3}},"required":["ids"],"request":{"path":"/items/{ids}","pathParams":{"ids":{"input":"ids"}}}`),
			[]string{"h sources[0].tools[0].request.pathParams.ids.input:"}},
		{"empty path constant", tool(`"request":{"path":"/s/{v}","pathParams":{"v":{"value":""}}}`),
			[]string{"h sources[0].tools[0].request.pathParams.v.value:"}},
		{"dot path constant", tool(`"request":{"path":"/s/{v}","pathParams":{"v":{"value":"."}}}`),
			[]string{"h sources[0].tools[0].request.pathParams.v.value:"}},
		{"dot-dot path constant", tool(`"request":{"path":"/s/{v}","pathParams":{"v":{"value":".."}}}`),
			[]string{"h sources[0].tools[0].request.pathParams.v.value:"}},
		{"result cap under 1 KiB", `[{"name":"g",` + mcp + `,"limits":{"maxResultBytes":100}}]`, []string{"g sources[0].limits.maxResultBytes:"}},
		{"Authorization header", `[{"name":"g",` + mcp + `,"headers":{"Authorization":{"value":"x"}}}]`,
			[]string{"g sources[0].headers.Authorization:"}},
		{"forbidden header in another case", `[{"name":"g",` + mcp + `,"headers":{"transfer-ENCODING":{"value":"x"}}}]`,
			[]string{"g sources[0].headers.transfer-ENCODING:"}},
		{"Mcp- header", `[{"name":"g",` + mcp + `,"headers":{"Mcp-Session-Id":{"value":"x"}}}]`,
			[]string{"g sources[0].headers.Mcp-Session-Id:"}},
		{"Host header", `[{"name":"g",` + mcp + `,"headers":{"host":{"value":"x"}}}]`, []string{"g sources[0].headers.host:"}},
		{"header with value and secretKey", `[{"name":"g",` + mcp + `,"secret":"s","headers":{"X-K":{"value":"x","secretKey":"k"}}}]`,
			[]string{"g sources[0].headers.X-K:"}},
		{"header with neither", `[{"name":"g",` + mcp + `,"headers":{"X-K":{}}}]`, []string{"g sources[0].headers.X-K:"}},
		{"secretKey header without a secret", `[{"name":"g",` + mcp + `,"headers":{"X-K":{"secretKey":"k"}}}]`,
			[]string{"g sources[0].headers.X-K.secretKey:"}},
		{"bearer without a secret", `[{"name":"g",` + mcp + `,"auth":{"type":"bearer","keys":{"token":"t"}}}]`,
			[]string{"g sources[0].auth.keys.token:"}},
		{"bearer without keys", `[{"name":"g",` + mcp + `,"secret":"s","auth":{"type":"bearer"}}]`,
			[]string{"g sources[0].auth.keys:"}},
		{"basic without password", `[{"name":"g",` + mcp + `,"secret":"s","auth":{"type":"basic","keys":{"username":"u"}}}]`,
			[]string{"g sources[0].auth.keys:"}},
		{"bearer with an extra key", `[{"name":"g",` + mcp + `,"secret":"s","auth":{"type":"bearer","keys":{"token":"t","user":"u"}}}]`,
			[]string{"g sources[0].auth.keys:"}},
		{"none with keys", `[{"name":"g",` + mcp + `,"auth":{"type":"none","keys":{"token":"t"}}}]`,
			[]string{"g sources[0].auth.keys:"}},
		{"both CA sources", `[{"name":"g",` + mcp + `,"tls":{"caConfigMap":"a","caSecret":"b"}}]`,
			[]string{"g sources[0].tls.caSecret:"}},
		{"insecureSkipVerify", `[{"name":"g",` + mcp + `,"tls":{"insecureSkipVerify":true}}]`,
			[]string{"g sources[0].tls.insecureSkipVerify:"}},
		{"mcp tool with request and required", `[{"name":"g",` + mcp + `,"tools":[{"name":"q","required":["x"],"request":{"path":"/"}}]}]`,
			[]string{"g sources[0].tools[0].request:"}},
		{"mcp tool listed twice", `[{"name":"g",` + mcp + `,"tools":[{"name":"q"},{"name":"q"}]}]`,
			[]string{"g sources[0].tools[1].name:"}},
		{"http tool without a description", `[{"name":"h",` + http + `,"tools":[{"name":"t","request":{"path":"/"}}]}]`,
			[]string{"h sources[0].tools[0].description:"}},
		{"http description under 20 characters", `[{"name":"h",` + http + `,"tools":[{"name":"t","description":"Get a host.","request":{"path":"/"}}]}]`,
			[]string{"h sources[0].tools[0].description:"}},
		{"http tool without a request", `[{"name":"h",` + http + `,"tools":[{"name":"t",` + okDesc + `}]}]`,
			[]string{"h sources[0].tools[0].request:"}},
		{"path without a leading slash", tool(`"request":{"path":"hosts"}`), []string{"h sources[0].tools[0].request.path:"}},
		{"path with a query", tool(`"request":{"path":"/hosts?x=1"}`), []string{"h sources[0].tools[0].request.path:"}},
		{"unmatched brace", tool(`"request":{"path":"/hosts/{id"}`), []string{"h sources[0].tools[0].request.path:"}},
		{"pathParams entry not in the path", tool(`"inputs":{"id":{"type":"string"}},"required":["id"],"request":{"path":"/hosts","pathParams":{"id":{"input":"id"}}}`),
			[]string{"h sources[0].tools[0].request.pathParams.id:"}},
		{"path input not required", tool(`"inputs":{"id":{"type":"string"}},"request":{"path":"/hosts/{id}","pathParams":{"id":{"input":"id"}}}`),
			[]string{"h sources[0].tools[0].request.pathParams.id.input:"}},
		{"reference to an undeclared input", tool(`"request":{"path":"/hosts","queryParams":{"q":{"input":"query"}}}`),
			[]string{"h sources[0].tools[0].request.queryParams.q.input:"}},
		{"unused input", tool(`"inputs":{"id":{"type":"string"}},"request":{"path":"/hosts"}`),
			[]string{"h sources[0].tools[0].inputs.id:"}},
		{"required names no input", tool(`"required":["id"],"request":{"path":"/hosts"}`),
			[]string{"h sources[0].tools[0].required[0]:"}},
		{"value reference with input and value", tool(`"inputs":{"q":{"type":"string"}},"request":{"path":"/","queryParams":{"q":{"input":"q","value":"x"}}}`),
			[]string{"h sources[0].tools[0].request.queryParams.q:"}},
		{"numeric constant", tool(`"request":{"path":"/","queryParams":{"limit":{"value":500}}}`),
			[]string{"h sources[0].tools[0].request.queryParams.limit.value:"}},
		{"object input type", tool(`"inputs":{"q":{"type":"object"}},"request":{"path":"/","queryParams":{"q":{"input":"q"}}}`),
			[]string{"h sources[0].tools[0].inputs.q.type:"}},
		{"array without maxItems", tool(`"inputs":{"q":{"type":"array","items":{"type":"string"}}},"request":{"path":"/","queryParams":{"q":{"input":"q"}}}`),
			[]string{"h sources[0].tools[0].inputs.q.maxItems:"}},
		{"array over 20 items", tool(`"inputs":{"q":{"type":"array","items":{"type":"string"},"maxItems":21}},"request":{"path":"/","queryParams":{"q":{"input":"q"}}}`),
			[]string{"h sources[0].tools[0].inputs.q.maxItems:"}},
		{"array of numbers", tool(`"inputs":{"q":{"type":"array","items":{"type":"number"},"maxItems":5}},"request":{"path":"/","queryParams":{"q":{"input":"q"}}}`),
			[]string{"h sources[0].tools[0].inputs.q.items.type:"}},
		{"misspelled input keyword", tool(`"inputs":{"q":{"type":"string","maxLenght":10}},"request":{"path":"/","queryParams":{"q":{"input":"q"}}}`),
			[]string{"h sources[0].tools[0].inputs.q.maxLenght:"}},
		{"negative input maxLength", tool(`"inputs":{"q":{"type":"string","maxLength":-1}},"request":{"path":"/","queryParams":{"q":{"input":"q"}}}`),
			[]string{"h sources[0].tools[0].inputs.q.maxLength:"}},
		{"mcp overlay key outside the overlay table", `[{"name":"g",` + mcp + `,"tools":[{"name":"q","inputs":{"x":{"type":"string"}}}]}]`,
			[]string{"g sources[0].tools[0].inputs.x.type:"}},
		{"mcp overlay pattern that isn't a regular expression", `[{"name":"g",` + mcp + `,"tools":[{"name":"q","inputs":{"x":{"pattern":"("}}}]}]`,
			[]string{"g sources[0].tools[0].inputs.x.pattern:"}},
		{"two sources mounting at one path", `[{"name":"g",` + mcp + `,"tls":{"caSecret":"c"}},{"name":"g-ca",` + mcp + `,"secret":"s"}]`,
			[]string{"g sources[0].tls.caSecret:", "g-ca sources[1].secret:"}},
	} {
		t.Run(tc.name, func(t *testing.T) { wentOffline(t, sources(tc.sources), tc.want...) })
	}
	t.Run("zero default timeout", func(t *testing.T) {
		if _, err := helmTemplate(chartDir, "--set", "tools.defaults.limits.timeout=0ms"); err == nil || !strings.Contains(err.Error(), "/tools/defaults/limits/timeout") {
			t.Errorf("err = %v, want a refusal naming /tools/defaults/limits/timeout", err)
		}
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
		"mcp overlay that may loosen, checked per tool against the server's schema": sources(`[{"name":"g","type":"mcp","url":"https://m.example.com/mcp","tools":[{"name":"q","inputs":{"x":{"maxLength":100000,"pattern":"^a$"}}}]}]`),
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

// parses hands the rendered config.yaml to the parser kaddie-tools runs,
// which must find every source valid.
func parses(t *testing.T, objs []*unstructured.Unstructured) {
	t.Helper()
	if c := parsedConfig(t, objs); len(c.Invalid) != 0 {
		t.Errorf("kaddie-tools finds sources invalid: %+v", c.Invalid)
	}
}

// oddSources is a tools.sources with every kind of bad entry, and one good.
const oddSources = `[
	"grafana",
	7,
	null,
	{"name":5,"secret":"s"},
	{"name":"a","type":"mcp","url":"https://a.example","secret":7,"tls":"on","auth":"bearer","headers":["X-A"]},
	{"name":"b","type":"mcp","url":"https://b.example","tls":{"caConfigMap":["x"],"caSecret":{"n":1},"clientCertSecret":true}},
	{"name":"c","type":"mcp","url":"https://c.example","secret":"Not_A_Name","tls":{"caSecret":"` + "x." + `","clientCertSecret":"-x"}},
	{"name":"Dd","type":"mcp","url":"https://d.example","secret":"d"},
	{"name":"a-","type":"mcp","url":"https://a2.example","secret":"a-token","tls":{"caSecret":"a-ca","clientCertSecret":"a-pair"}},
	{"name":"twin","type":"mcp","url":"https://t1.example","secret":"t1","tls":{"caSecret":"t1-ca"}},
	{"name":"twin","type":"mcp","url":"https://t2.example","secret":"t2","tls":{"caSecret":"t2-ca"}},
	{"name":"foo","type":"mcp","url":"https://foo.example","tls":{"caSecret":"foo-ca","clientCertSecret":"foo-pair"}},
	{"name":"foo-ca","type":"mcp","url":"https://fooca.example","secret":"foo-token"},
	{"name":"foo-client","type":"mcp","url":"https://fooclient.example","secret":"other"},
	{"name":"ok","type":"mcp","url":"https://ok.example","secret":"ok-token","auth":{"type":"bearer","keys":{"token":"token"}}}
	]`

// TestToolsOddSourceShapesRender: no shape of tools.sources fails the
// render or yields a pod the API server would refuse. config.yaml carries the
// entries as written, and kaddie-tools takes each bad one offline.
func TestToolsOddSourceShapesRender(t *testing.T) {
	args := sources(oddSources)
	bad, ok := offline(t, args)
	if strings.Join(ok, ",") != "ok" || len(bad) != 14 {
		t.Errorf("valid = %v, invalid = %q; want ok alone valid and 14 invalid", ok, bad)
	}
	objs := render(t, chartDir, args...)
	var written any
	if err := yaml.Unmarshal([]byte(oddSources), &written); err != nil {
		t.Fatal(err)
	}
	if got := toolsConfigOf(t, objs)["sources"]; !sameJSON(got, written) {
		t.Errorf("config.yaml sources = %v, want them as written", got)
	}
	refs := refsTo(objs)
	if got := refs["Secret/ok-token"]; len(got) != 1 {
		t.Errorf("ok's Secret is read by %v, want one volume", got)
	}
	for _, unmounted := range []string{"Secret/s", "Secret/Not_A_Name", "Secret/d", "Secret/a-token", "Secret/a-ca", "Secret/a-pair", "Secret/x.", "Secret/-x"} {
		if got := refs[unmounted]; len(got) != 0 {
			t.Errorf("%s is mounted by %v: its entry or name is bad", unmounted, got)
		}
	}
}

func TestToolsSourcesThatArentAListFailOnlyTheSchema(t *testing.T) {
	_, err := helmTemplate(chartDir, "--set-json", `tools.sources={"grafana":{"type":"mcp"}}`)
	if err == nil || !strings.Contains(err.Error(), "/tools/sources") {
		t.Errorf("err = %v, want the schema to refuse a tools.sources that isn't a list", err)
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
		"git": {"{}", []string{
			"The Secret is optional",
			"kubectl -n kaddie-system create secret generic kaddie-git-credentials --from-literal=<git host>=<token>",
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
