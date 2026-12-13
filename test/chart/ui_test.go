package chart

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/ui/app"
	"github.com/kaddieorg/kaddie/pkg/ui/startup"
)

var uiArgs = []string{
	"--set", "ui.enabled=true",
	"--set", "ui.oidc.issuer=https://idp.example.com/realms/platform",
	"--set", "ui.oidc.clientID=kaddie-ui",
}

func withUI(extra ...string) []string { return append(append([]string{}, uiArgs...), extra...) }

// withPodTLS renders kaddie-ui serving HTTPS itself, as the samples show.
// The default, ui.tls.terminateAt: ingress, serves plain HTTP.
func withPodTLS(extra ...string) []string {
	return withUI(append([]string{"--set", "ui.tls.terminateAt=pod"}, extra...)...)
}

func uiDeployment(t *testing.T, args ...string) *unstructured.Unstructured {
	t.Helper()
	d := find(render(t, chartDir, args...), "Deployment", "kaddie-ui")
	if d == nil {
		t.Fatal("no kaddie-ui Deployment rendered")
	}
	return d
}

func uiConfigText(t *testing.T, args ...string) string {
	t.Helper()
	cm := find(render(t, chartDir, args...), "ConfigMap", "kaddie-ui")
	if cm == nil {
		t.Fatal("no kaddie-ui ConfigMap rendered")
	}
	return cm.Object["data"].(map[string]any)["config.yaml"].(string)
}

func TestUI_DefaultRenderHasNoUIObjects(t *testing.T) {
	for _, o := range render(t, chartDir) {
		if strings.Contains(o.GetName(), "kaddie-ui") && o.GetKind() != "ServiceAccount" {
			t.Errorf("%s/%s rendered with ui.enabled=false", o.GetKind(), o.GetName())
		}
	}
}

func TestUI_DeploymentMatchesTheSample(t *testing.T) {
	gitopsModes(t, func(t *testing.T, _ bool, args []string) {
		d := uiDeployment(t, withPodTLS(args...)...)
		if r := nestedInt(d.Object, "spec", "replicas"); r != 2 {
			t.Errorf("replicas = %d, want 2", r)
		}
		spec := podSpec(t, d)
		if spec["serviceAccountName"] != "kaddie-ui" {
			t.Errorf("serviceAccountName = %v", spec["serviceAccountName"])
		}
		if spec["automountServiceAccountToken"] != false {
			t.Errorf("automountServiceAccountToken = %v, want false", spec["automountServiceAccountToken"])
		}
		psc := spec["securityContext"].(map[string]any)
		seccomp, _ := psc["seccompProfile"].(map[string]any)
		if psc["runAsNonRoot"] != true || seccomp["type"] != "RuntimeDefault" {
			t.Errorf("pod securityContext = %v", psc)
		}
		c := containerNamed(t, spec, "kaddie-ui")
		if img, _ := c["image"].(string); !strings.Contains(img, "@sha256:") {
			t.Errorf("image %q is not pinned by digest", img)
		}
		if got, want := c["args"], []any{"--config=/etc/kaddie-ui/config.yaml"}; !reflect.DeepEqual(got, want) {
			t.Errorf("args = %v, want %v", got, want)
		}
		sc := c["securityContext"].(map[string]any)
		if sc["allowPrivilegeEscalation"] != false || sc["readOnlyRootFilesystem"] != true {
			t.Errorf("container securityContext = %v", sc)
		}
		ready := c["readinessProbe"].(map[string]any)["httpGet"].(map[string]any)
		if ready["path"] != "/readyz" || ready["port"] != "https" || ready["scheme"] != "HTTPS" {
			t.Errorf("readinessProbe = %v", ready)
		}
		ports := map[string]int64{}
		for _, p := range c["ports"].([]any) {
			m := p.(map[string]any)
			ports[m["name"].(string)] = toInt64(m["containerPort"])
		}
		if !reflect.DeepEqual(ports, map[string]int64{"https": 8443, "metrics": 9090}) {
			t.Errorf("ports = %v", ports)
		}
		wantMounts := map[string]string{
			"config":         "/etc/kaddie-ui",
			"oidc":           "/var/run/secrets/kaddie/oidc",
			"sessions-token": "/var/run/secrets/kaddie/tokens",
			"kaddie-ca":      "/var/run/secrets/kaddie/ca",
			"kube-ca":        "/var/run/secrets/kaddie/kube-ca",
			"tls":            "/var/run/secrets/kaddie/tls",
		}
		for v, path := range wantMounts {
			if got := mountPath(t, c, v); got != path {
				t.Errorf("volume %s mounted at %s, want %s", v, got, path)
			}
			if volumeNamed(spec, v) == nil {
				t.Errorf("volume %s isn't declared", v)
			}
		}
		if len(mountedVolumes(c)) != len(wantMounts) {
			t.Errorf("mounts = %v, want only %d", mountedVolumes(c), len(wantMounts))
		}
	})
}

func TestUI_ReadinessProbeOutlastsAStartupCheck(t *testing.T) {
	gitopsModes(t, func(t *testing.T, _ bool, args []string) {
		c := containerNamed(t, podSpec(t, uiDeployment(t, withUI(args...)...)), "kaddie-ui")
		probe, _ := c["readinessProbe"].(map[string]any)
		timeout := time.Duration(toInt64(probe["timeoutSeconds"])) * time.Second
		if timeout <= startup.CheckTimeout {
			t.Errorf("readiness timeoutSeconds = %v, want more than the startup check timeout %v", timeout, startup.CheckTimeout)
		}
	})
}

func TestUT1_UIMountsOnlyItsSessionsTokenAndCAs(t *testing.T) {
	spec := podSpec(t, uiDeployment(t, uiArgs...))

	var projected int
	for _, v := range spec["volumes"].([]any) {
		m := v.(map[string]any)
		p, ok := m["projected"].(map[string]any)
		if !ok {
			continue
		}
		projected++
		sources := p["sources"].([]any)
		if len(sources) != 1 {
			t.Fatalf("projected volume %v has %d sources, want 1", m["name"], len(sources))
		}
		tok, ok := sources[0].(map[string]any)["serviceAccountToken"].(map[string]any)
		if !ok {
			t.Fatalf("projected volume %v isn't a service account token", m["name"])
		}
		if tok["audience"] != "kaddie-sessions" || tok["path"] != "kaddie-sessions" || toInt64(tok["expirationSeconds"]) != 3600 {
			t.Errorf("projected token = %v, want audience and path kaddie-sessions for 3600s", tok)
		}
	}
	if projected != 1 {
		t.Errorf("%d projected volumes, want exactly the sessions token", projected)
	}

	ca := volumeNamed(spec, "kaddie-ca")["secret"].(map[string]any)
	if ca["secretName"] != "kaddie-ca" {
		t.Errorf("kaddie-ca volume mounts %v", ca["secretName"])
	}
	if got, want := ca["items"], []any{map[string]any{"key": "ca.crt", "path": "ca.crt"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("kaddie-ca items = %v, want only ca.crt", got)
	}

	kube := volumeNamed(spec, "kube-ca")["configMap"].(map[string]any)
	if kube["name"] != "kube-root-ca.crt" {
		t.Errorf("kube-ca volume mounts %v", kube["name"])
	}
	if got, want := kube["items"], []any{map[string]any{"key": "ca.crt", "path": "ca.crt"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("kube-ca items = %v, want only ca.crt", got)
	}

	for vol, name := range secretVolumes(spec) {
		switch vol {
		case "oidc", "kaddie-ca", "tls":
		default:
			t.Errorf("secret volume %s mounts %s", vol, name)
		}
	}
}

func TestUI_OIDCSecretVolumeIsOptionalAndConfigurable(t *testing.T) {
	spec := podSpec(t, uiDeployment(t, uiArgs...))
	oidc := volumeNamed(spec, "oidc")["secret"].(map[string]any)
	if oidc["secretName"] != "kaddie-ui-oidc" || oidc["optional"] != true {
		t.Errorf("oidc volume = %v, want the optional Secret kaddie-ui-oidc (decision 14)", oidc)
	}
	if got, want := oidc["items"], []any{map[string]any{"key": "clientSecret", "path": "clientSecret"}}; !reflect.DeepEqual(got, want) {
		t.Errorf("oidc items = %v", got)
	}

	spec = podSpec(t, uiDeployment(t, withUI("--set", "ui.oidc.clientSecretName=my-oidc")...))
	if got := secretVolumes(spec)["oidc"]; got != "my-oidc" {
		t.Errorf("oidc volume Secret = %q, want my-oidc", got)
	}

	args := withUI("--set", "ui.oidc.clientSecretName=")
	spec = podSpec(t, uiDeployment(t, args...))
	if volumeNamed(spec, "oidc") != nil {
		t.Error("oidc volume declared for a public client")
	}
	if contains(mountedVolumes(containerNamed(t, spec, "kaddie-ui")), "oidc") {
		t.Error("oidc volume mounted for a public client")
	}
	if text := uiConfigText(t, args...); strings.Contains(text, "clientSecret") {
		t.Errorf("a public client's config mentions a client secret:\n%s", text)
	}
}

func TestUI_OIDCCASecretIsMountedWhenNamed(t *testing.T) {
	if volumeNamed(podSpec(t, uiDeployment(t, uiArgs...)), "oidc-ca") != nil {
		t.Error("oidc-ca declared without ui.oidc.caSecretName")
	}
	args := withUI("--set", "ui.oidc.caSecretName=idp-ca")
	spec := podSpec(t, uiDeployment(t, args...))
	if got := secretVolumes(spec)["oidc-ca"]; got != "idp-ca" {
		t.Errorf("oidc-ca Secret = %q, want idp-ca", got)
	}
	cfg := loadUIConfig(t, args...)
	if want := mountPath(t, containerNamed(t, spec, "kaddie-ui"), "oidc-ca") + "/ca.crt"; cfg.OIDC.CAFile != want {
		t.Errorf("oidc.caFile = %q, want %q", cfg.OIDC.CAFile, want)
	}
}

func loadUIConfig(t *testing.T, args ...string) *app.Config {
	t.Helper()
	cfgPath := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(cfgPath, []byte(uiConfigText(t, args...)), 0o600); err != nil {
		t.Fatal(err)
	}
	cfg, err := app.LoadConfig(cfgPath)
	if err != nil {
		t.Fatalf("kaddie-ui refuses the rendered config: %v", err)
	}
	return cfg
}

func TestUI_ConfigMapMatchesTheSample(t *testing.T) {
	// yaml-samples-ui.md: clientSecretRef maps to oidc.clientSecretFile.
	const want = `
oidc:
  issuer: https://idp.example.com/realms/platform
  clientID: kaddie-ui
  scopes: [openid, email, groups]
  clientSecretFile: /var/run/secrets/kaddie/oidc/clientSecret
  clientSecretName: kaddie-ui-oidc
sessionsURL: https://kaddie-sessions.kaddie-system.svc:8443
inboxRefreshSeconds: 30
recurrenceThreshold: 2
maxConcurrentPreviews: 8
clientErrorReporting: false
agentRead: { ownership: cluster }
proposals: { expirySeconds: 0 }
tls:
  certFile: /var/run/secrets/kaddie/tls/tls.crt
  keyFile: /var/run/secrets/kaddie/tls/tls.key
`
	var got, wantMap map[string]any
	if err := yaml.Unmarshal([]byte(uiConfigText(t, withPodTLS()...)), &got); err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal([]byte(want), &wantMap); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, wantMap) {
		t.Errorf("config.yaml = %v\nwant %v", got, wantMap)
	}
}

func TestUI_ConfigPathsAreTheMountedOnes(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
	}{
		{"pod", withPodTLS()},
		{"ingress", uiArgs},
		{"existing", withPodTLS("--set", "tls.mode=existing")},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := loadUIConfig(t, tc.args...)
			c := containerNamed(t, podSpec(t, uiDeployment(t, tc.args...)), "kaddie-ui")
			mounts := map[string]string{}
			for _, m := range c["volumeMounts"].([]any) {
				mm := m.(map[string]any)
				mounts[mm["mountPath"].(string)] = mm["name"].(string)
			}
			files := map[string]string{
				cfg.CAFile:                "kaddie-ca",
				cfg.SessionsTokenFile:     "sessions-token",
				cfg.OIDC.ClientSecretFile: "oidc",
			}
			if tc.name != "ingress" {
				files[cfg.TLS.CertFile] = "tls"
				files[cfg.TLS.KeyFile] = "tls"
			} else if cfg.TLS.CertFile != "" || cfg.TLS.KeyFile != "" {
				t.Errorf("TLS files %q %q set though the ingress terminates TLS", cfg.TLS.CertFile, cfg.TLS.KeyFile)
			}
			for file, vol := range files {
				if mounts[path.Dir(file)] != vol {
					t.Errorf("%s isn't in the %s volume (mounts: %v)", file, vol, mounts)
				}
			}
		})
	}
}

func TestUI_KubeCAMountMatchesTheBinary(t *testing.T) {
	c := containerNamed(t, podSpec(t, uiDeployment(t, uiArgs...)), "kaddie-ui")
	if got := mountPath(t, c, "kube-ca"); got != path.Dir(app.DefaultKubeCAFile) {
		t.Errorf("kube-ca mounted at %s, but the binary reads %s", got, app.DefaultKubeCAFile)
	}
}

func TestUI_ConfigValuesFlowThrough(t *testing.T) {
	cfg := loadUIConfig(t, withUI(
		"--set", "ui.inboxRefreshSeconds=45",
		"--set", "ui.recurrenceThreshold=3",
		"--set", "ui.maxConcurrentPreviews=4",
		"--set", "ui.clientErrorReporting=true",
		"--set", "ui.oidc.scopes={openid,email}",
		"--set", "proposals.expirySeconds=86400",
	)...)
	if cfg.InboxRefreshSeconds != 45 || cfg.RecurrenceThreshold != 3 || cfg.MaxConcurrentPreviews != 4 || !cfg.ClientErrorReporting {
		t.Errorf("config = %+v", cfg)
	}
	if !reflect.DeepEqual(cfg.OIDC.Scopes, []string{"openid", "email"}) {
		t.Errorf("scopes = %v", cfg.OIDC.Scopes)
	}
	if cfg.AgentRead.Ownership != "cluster" || cfg.Proposals.ExpirySeconds != 86400 {
		t.Errorf("agentRead/proposals = %+v %+v", cfg.AgentRead, cfg.Proposals)
	}
}

func TestUI_ServiceMatchesTheSample(t *testing.T) {
	svc := find(render(t, chartDir, withPodTLS()...), "Service", "kaddie-ui")
	if svc == nil {
		t.Fatal("no kaddie-ui Service")
	}
	spec := svc.Object["spec"].(map[string]any)
	if spec["type"] != "ClusterIP" {
		t.Errorf("type = %v", spec["type"])
	}
	want := []any{map[string]any{"name": "https", "port": 8443, "targetPort": "https"}}
	if !sameJSON(spec["ports"], want) {
		t.Errorf("ports = %v, want %v", spec["ports"], want)
	}
	if !reflect.DeepEqual(spec["selector"], map[string]any{"app.kubernetes.io/name": "kaddie-ui"}) {
		t.Errorf("selector = %v", spec["selector"])
	}
}

func TestUI_ByDefaultTheIngressTerminatesTLSAndThePodServesPlainHTTP(t *testing.T) {
	args := withUI("--set", "ui.ingress.enabled=true", "--set", "ui.ingress.host=kaddie.example.com")
	objs := render(t, chartDir, args...)

	svc := find(objs, "Service", "kaddie-ui")
	ports := svc.Object["spec"].(map[string]any)["ports"].([]any)
	if p := ports[0].(map[string]any); p["name"] != "http" || p["targetPort"] != "http" {
		t.Errorf("service port = %v, want http", p)
	}
	rules, _, _ := unstructured.NestedSlice(find(objs, "Ingress", "kaddie-ui").Object, "spec", "rules")
	paths, _, _ := unstructured.NestedSlice(rules[0].(map[string]any), "http", "paths")
	if port, _, _ := unstructured.NestedString(paths[0].(map[string]any), "backend", "service", "port", "name"); port != "http" {
		t.Errorf("ingress backend port = %v, want http", port)
	}
	spec := podSpec(t, find(objs, "Deployment", "kaddie-ui"))
	c := containerNamed(t, spec, "kaddie-ui")
	ready := c["readinessProbe"].(map[string]any)["httpGet"].(map[string]any)
	if ready["scheme"] != "HTTP" || ready["port"] != "http" {
		t.Errorf("readinessProbe = %v", ready)
	}
	if volumeNamed(spec, "tls") != nil || contains(mountedVolumes(c), "tls") {
		t.Error("tls volume present though the ingress terminates TLS")
	}
	if find(objs, "Certificate", "kaddie-ui-tls") != nil {
		t.Error("kaddie-ui-tls Certificate rendered though the ingress terminates TLS")
	}
}

func TestUITLS_UIServingCertificate(t *testing.T) {
	cert := find(render(t, chartDir, withPodTLS()...), "Certificate", "kaddie-ui-tls")
	if cert == nil {
		t.Fatal("no kaddie-ui-tls Certificate rendered")
	}
	want := map[string]any{
		"secretName":  "kaddie-ui-tls",
		"duration":    "2160h",
		"renewBefore": "720h",
		"privateKey":  map[string]any{"algorithm": "ECDSA", "size": 256, "rotationPolicy": "Always"},
		"usages":      []any{"digital signature", "key encipherment", "server auth"},
		"dnsNames":    []any{"kaddie-ui.kaddie-system.svc", "kaddie-ui.kaddie-system.svc.cluster.local"},
		"issuerRef":   map[string]any{"name": "kaddie-ca", "kind": "Issuer", "group": "cert-manager.io"},
	}
	if got := cert.Object["spec"]; !sameJSON(got, want) {
		t.Errorf("spec = %v\nwant %v", got, want)
	}

	for name, args := range map[string][]string{
		"disabled":       {},
		"existing":       withPodTLS("--set", "tls.mode=existing"),
		"at the ingress": uiArgs,
	} {
		if find(render(t, chartDir, args...), "Certificate", "kaddie-ui-tls") != nil {
			t.Errorf("%s: kaddie-ui-tls Certificate rendered", name)
		}
	}

	spec := podSpec(t, uiDeployment(t, withPodTLS("--set", "tls.mode=existing")...))
	if got := secretVolumes(spec)["tls"]; got != "kaddie-ui-tls" {
		t.Errorf("tls volume Secret = %q, want the deployer's kaddie-ui-tls", got)
	}
}

func TestUI_IngressMatchesTheSample(t *testing.T) {
	if find(render(t, chartDir, uiArgs...), "Ingress", "kaddie-ui") != nil {
		t.Error("an Ingress is rendered without ui.ingress.enabled")
	}
	args := withPodTLS(
		"--set", "ui.ingress.enabled=true",
		"--set", "ui.ingress.className=nginx",
		"--set", "ui.ingress.host=sre.example.com",
		"--set", "ui.ingress.tlsSecretName=kaddie-ui-ingress-tls",
		"--set", `ui.ingress.annotations.nginx\.ingress\.kubernetes\.io/backend-protocol=HTTPS`,
	)
	ing := find(render(t, chartDir, args...), "Ingress", "kaddie-ui")
	if ing == nil {
		t.Fatal("no Ingress rendered")
	}
	if ann := ing.GetAnnotations(); ann["nginx.ingress.kubernetes.io/backend-protocol"] != "HTTPS" {
		t.Errorf("annotations = %v", ann)
	}
	const want = `
ingressClassName: nginx
tls:
  - { hosts: [sre.example.com], secretName: kaddie-ui-ingress-tls }
rules:
  - host: sre.example.com
    http:
      paths:
        - path: /
          pathType: Prefix
          backend: { service: { name: kaddie-ui, port: { name: https } } }
`
	var wantSpec map[string]any
	if err := yaml.Unmarshal([]byte(want), &wantSpec); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(ing.Object["spec"], wantSpec) {
		t.Errorf("spec = %v\nwant %v", ing.Object["spec"], wantSpec)
	}

	ing = find(render(t, chartDir, withUI("--set", "ui.ingress.enabled=true", "--set", "ui.ingress.host=h.example.com")...), "Ingress", "kaddie-ui")
	spec := ing.Object["spec"].(map[string]any)
	if _, ok := spec["tls"]; ok {
		t.Errorf("tls block rendered without ui.ingress.tlsSecretName: %v", spec["tls"])
	}
	if _, ok := spec["ingressClassName"]; ok {
		t.Errorf("ingressClassName rendered without ui.ingress.className: %v", spec["ingressClassName"])
	}
}

func TestUI_ServiceAccountHasNoBindings(t *testing.T) {
	for _, o := range ofKind(render(t, chartDir, uiArgs...), "RoleBinding", "ClusterRoleBinding") {
		subjects, _, _ := unstructured.NestedSlice(o.Object, "subjects")
		for _, s := range subjects {
			if s.(map[string]any)["name"] == "kaddie-ui" {
				t.Errorf("%s/%s binds the kaddie-ui ServiceAccount", o.GetKind(), o.GetName())
			}
		}
	}
}

func TestUI_ConfigChangeRollsThePods(t *testing.T) {
	sum := func(args ...string) any {
		d := uiDeployment(t, args...)
		ann, _, _ := unstructured.NestedMap(d.Object, "spec", "template", "metadata", "annotations")
		return ann["checksum/config"]
	}
	a, b := sum(uiArgs...), sum(withUI("--set", "ui.inboxRefreshSeconds=60")...)
	if a == nil || a == b {
		t.Errorf("checksum/config = %v then %v, want it to change with the config", a, b)
	}
}

func TestUI_RenderIsDeterministic(t *testing.T) {
	args := withUI("--set", "ui.ingress.enabled=true", "--set", "ui.ingress.host=sre.example.com")
	first, err := helmTemplate(chartDir, args...)
	if err != nil {
		t.Fatal(err)
	}
	second, err := helmTemplate(chartDir, args...)
	if err != nil {
		t.Fatal(err)
	}
	if string(first) != string(second) {
		t.Error("two renders of the same values differ")
	}
}

func TestUI_ChartRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"no issuer", []string{"--set", "ui.enabled=true", "--set", "ui.oidc.clientID=x"}, "ui.oidc.issuer"},
		{"cleartext issuer", []string{"--set", "ui.enabled=true", "--set", "ui.oidc.clientID=x", "--set", "ui.oidc.issuer=http://idp.example.com"}, "https"},
		{"no client ID", []string{"--set", "ui.enabled=true", "--set", "ui.oidc.issuer=https://idp.example.com"}, "ui.oidc.clientID"},
		{"no openid scope", withUI("--set", "ui.oidc.scopes={email}"), "openid"},
		{"ingress without a host", withUI("--set", "ui.ingress.enabled=true"), "ui.ingress.host"},
		{"unknown value", withUI("--set", "ui.nope=1"), "nope"},
		{"unknown TLS placement", withUI("--set", "ui.tls.terminateAt=somewhere"), "terminateAt"},
		{"fractional replicas", withUI("--set", "ui.replicas=1.5"), "replicas"},
		{"tag instead of digest", withUI("--set", "ui.image.digest=latest"), "sha256"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := helmTemplate(chartDir, tc.args...)
			if err == nil {
				t.Fatal("rendered, want a refusal")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("refusal %q doesn't contain %q", err, tc.want)
			}
		})
	}
}

func sameJSON(a, b any) bool {
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}
