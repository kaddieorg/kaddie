package chart

import (
	"fmt"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func toolsDeployment(t *testing.T, args ...string) *unstructured.Unstructured {
	t.Helper()
	d := find(render(t, chartDir, args...), "Deployment", "kaddie-tools")
	if d == nil {
		t.Fatal("no kaddie-tools Deployment rendered")
	}
	return d
}

func TestToolsDeploymentShape(t *testing.T) {
	d := toolsDeployment(t)
	if r := nestedInt(d.Object, "spec", "replicas"); r != 2 {
		t.Errorf("replicas = %d, want 2", r)
	}
	strategy, _, _ := unstructured.NestedMap(d.Object, "spec", "strategy")
	if fmt.Sprint(strategy) != "map[rollingUpdate:map[maxSurge:1 maxUnavailable:0] type:RollingUpdate]" {
		t.Errorf("strategy = %v, want a rolling update that never drops below the replica count", strategy)
	}
	spec := podSpec(t, d)
	if spec["serviceAccountName"] != "kaddie-tools" {
		t.Errorf("serviceAccountName = %v", spec["serviceAccountName"])
	}
	tsc, _ := spec["topologySpreadConstraints"].([]any)
	if len(tsc) != 1 {
		t.Fatalf("topologySpreadConstraints = %v, want one", tsc)
	}
	c := tsc[0].(map[string]any)
	if c["topologyKey"] != "kubernetes.io/hostname" || c["whenUnsatisfiable"] != "ScheduleAnyway" {
		t.Errorf("topology spread = %v, want hostname with ScheduleAnyway", c)
	}
}

func TestToolsMountsAndSecrets(t *testing.T) {
	spec := podSpec(t, toolsDeployment(t))
	c := containerNamed(t, spec, "kaddie-tools")
	for volume, path := range map[string]string{
		"config":        "/etc/kaddie-tools",
		"redaction-key": "/var/run/secrets/kaddie/redaction",
		"tls":           "/var/run/secrets/kaddie/tls",
		"tmp":           "/tmp",
	} {
		if got := mountPath(t, c, volume); got != path {
			t.Errorf("%s mounted at %s, want %s", volume, got, path)
		}
	}
	tls, _, _ := unstructured.NestedString(volumeNamed(spec, "tls"), "secret", "secretName")
	if tls != "kaddie-tools-tls" {
		t.Errorf("tls Secret = %q, want kaddie-tools-tls", tls)
	}
	key := volumeNamed(spec, "redaction-key")["secret"].(map[string]any)
	if key["secretName"] != "kaddie-redaction-key" || key["optional"] != true {
		t.Errorf("redaction key volume = %v, want kaddie-redaction-key, optional so the binary can name it", key)
	}
	tmp := volumeNamed(spec, "tmp")["emptyDir"].(map[string]any)
	if tmp["sizeLimit"] != "64Mi" {
		t.Errorf("tmp = %v, want 64Mi", tmp)
	}
}

func TestToolsRedactionKeySecretNameIsConfigurable(t *testing.T) {
	spec := podSpec(t, toolsDeployment(t, "--set", "tools.redactionKeySecretName=my-key"))
	if name, _, _ := unstructured.NestedString(volumeNamed(spec, "redaction-key"), "secret", "secretName"); name != "my-key" {
		t.Errorf("redaction key Secret = %q, want my-key", name)
	}
}

func TestToolsGitVolumes(t *testing.T) {
	for _, tc := range []struct {
		name, size string
		sizeFlag   bool
		args       []string
	}{
		{name: "default", size: "1Gi"},
		{"larger cache", "5Gi", true, []string{"--set", "tools.gitCache.sizeLimit=5Gi"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			spec := podSpec(t, toolsDeployment(t, tc.args...))
			creds := volumeNamed(spec, "git-credentials")["secret"].(map[string]any)
			if creds["secretName"] != "kaddie-git-credentials" || creds["optional"] != true || creds["items"] != nil {
				t.Errorf("credentials volume = %v, want every key of kaddie-git-credentials, optional", creds)
			}
			cache := volumeNamed(spec, "git-cache")["emptyDir"].(map[string]any)
			if cache["sizeLimit"] != tc.size {
				t.Errorf("cache volume = %v, want %s", cache, tc.size)
			}
			if got := mountsOf(spec, "git-credentials"); !slices.Equal(got, []string{"kaddie-tools:/var/run/secrets/kaddie/git"}) {
				t.Errorf("credentials mounts = %v, want one, read-only", got)
			}
			if got := mountsOf(spec, "git-cache"); !slices.Equal(got, []string{"kaddie-tools:/var/cache/kaddie-tools/git", "writable"}) {
				t.Errorf("cache mounts = %v, want one, writable", got)
			}
			c := containerNamed(t, spec, "kaddie-tools")
			for _, m := range asSlice(c["volumeMounts"]) {
				if m := m.(map[string]any); m["name"] == "git-credentials" && m["subPath"] != nil {
					t.Errorf("credentials mount = %v: the kubelet never updates a subPath mount", m)
				}
			}
			if got := slices.Contains(asSlice(c["args"]), any("--git-cache-size="+tc.size)); got != tc.sizeFlag {
				t.Errorf("args = %v, --git-cache-size set = %v, want %v", c["args"], got, tc.sizeFlag)
			}
		})
	}
}

func TestToolsGitValuesAreChecked(t *testing.T) {
	for _, value := range []string{"git.credentialsSecretName=other", "tools.gitCache.sizeLimit=", "tools.gitCache.sizeLimit=0Gi", "tools.gitCache.sizeLimit=big"} {
		if _, err := helmTemplate(chartDir, "--set", value); err == nil {
			t.Errorf("%s rendered", value)
		}
	}
}

func TestToolsPortsProbesAndLimits(t *testing.T) {
	c := containerNamed(t, podSpec(t, toolsDeployment(t)), "kaddie-tools")
	var ports []string
	for _, p := range c["ports"].([]any) {
		m := p.(map[string]any)
		ports = append(ports, fmt.Sprintf("%v=%d", m["name"], toInt64(m["containerPort"])))
	}
	if got := fmt.Sprint(ports); got != "[api=8443 metrics=9090 health=8081]" {
		t.Errorf("ports = %s", got)
	}
	for probe, path := range map[string]string{"startupProbe": "/healthz", "livenessProbe": "/healthz", "readinessProbe": "/readyz"} {
		hg := c[probe].(map[string]any)["httpGet"].(map[string]any)
		if hg["path"] != path || hg["port"] != "health" {
			t.Errorf("%s = %v, want %s on the health port", probe, hg, path)
		}
	}
	env := c["env"].([]any)[0].(map[string]any)
	if env["name"] != "GOMEMLIMIT" || env["value"] != "921MiB" {
		t.Errorf("env = %v, want GOMEMLIMIT=921MiB", env)
	}
	res := c["resources"].(map[string]any)
	if fmt.Sprint(res) != "map[limits:map[memory:1Gi] requests:map[cpu:100m memory:256Mi]]" {
		t.Errorf("resources = %v", res)
	}
	sc := c["securityContext"].(map[string]any)
	if sc["readOnlyRootFilesystem"] != true || sc["allowPrivilegeEscalation"] != false || sc["runAsNonRoot"] != true {
		t.Errorf("securityContext = %v, want the restricted profile", sc)
	}
}

func TestToolsPodDoesNotRollOnConfigChange(t *testing.T) {
	d := toolsDeployment(t)
	if ann, _, _ := unstructured.NestedMap(d.Object, "spec", "template", "metadata", "annotations"); len(ann) != 0 {
		t.Errorf("pod annotations = %v: a config checksum would roll every replica on a config change that kaddie-tools reloads in place (D11)", ann)
	}
}

func TestToolsPodDisruptionBudget(t *testing.T) {
	pdb := find(render(t, chartDir), "PodDisruptionBudget", "kaddie-tools")
	if pdb == nil {
		t.Fatal("no PodDisruptionBudget at the default two replicas")
	}
	if got := nestedInt(pdb.Object, "spec", "minAvailable"); got != 1 {
		t.Errorf("minAvailable = %d, want 1", got)
	}
	if find(render(t, chartDir, "--set", "tools.replicas=1"), "PodDisruptionBudget", "kaddie-tools") != nil {
		t.Error("a PodDisruptionBudget at one replica would block every node drain")
	}
}

func TestToolsServiceAndCertificate(t *testing.T) {
	objs := render(t, chartDir)
	svc := find(objs, "Service", "kaddie-tools")
	if svc == nil {
		t.Fatal("no kaddie-tools Service")
	}
	ports, _, _ := unstructured.NestedSlice(svc.Object, "spec", "ports")
	if len(ports) != 1 || toInt64(ports[0].(map[string]any)["port"]) != 8443 || ports[0].(map[string]any)["targetPort"] != "api" {
		t.Errorf("service ports = %v, want 8443 to api", ports)
	}
	cert := find(objs, "Certificate", "kaddie-tools-tls")
	if cert == nil {
		t.Fatal("no kaddie-tools-tls Certificate")
	}
	names, _, _ := unstructured.NestedStringSlice(cert.Object, "spec", "dnsNames")
	for _, want := range []string{"kaddie-tools.kaddie-system.svc", "kaddie-tools.kaddie-system.svc.cluster.local"} {
		if !slices.Contains(names, want) {
			t.Errorf("Certificate dnsNames %v lack %s", names, want)
		}
	}
	if secret, _, _ := unstructured.NestedString(cert.Object, "spec", "secretName"); secret != "kaddie-tools-tls" {
		t.Errorf("Certificate writes Secret %q", secret)
	}
	if find(render(t, chartDir, "--set", "tls.mode=existing"), "Certificate", "kaddie-tools-tls") != nil {
		t.Error("tls.mode=existing still renders a Certificate")
	}
}

func TestToolsConfigMap(t *testing.T) {
	cm := find(render(t, chartDir, "--set", "proposals.expirySeconds=3600"), "ConfigMap", "kaddie-tools")
	if cm == nil {
		t.Fatal("no kaddie-tools ConfigMap")
	}
	raw, _, _ := unstructured.NestedString(cm.Object, "data", "config.yaml")
	var cfg map[string]any
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if fmt.Sprint(cfg["sources"]) != "[]" || cfg["clusterDomain"] != "cluster.local" || fmt.Sprint(cfg["proposals"]) != "map[expirySeconds:3600]" {
		t.Errorf("config = %v", cfg)
	}
	limits := cfg["defaults"].(map[string]any)["limits"].(map[string]any)
	if limits["timeout"] != "10s" || toInt64(limits["maxResultBytes"]) != 65536 || toInt64(limits["maxArgumentBytes"]) != 16384 {
		t.Errorf("limits = %v", limits)
	}
}

func TestToolsRefusesAnEmptyRedactionKeySecretName(t *testing.T) {
	if _, err := helmTemplate(chartDir, "--set", "tools.redactionKeySecretName="); err == nil {
		t.Error("an empty redaction key Secret name rendered")
	}
}

func TestToolsImageNeedsADigest(t *testing.T) {
	_, err := helmTemplate(chartDir, "--set", "tools.image.digest=")
	if err == nil || !strings.Contains(err.Error(), "tools.image") {
		t.Fatalf("a tools image without a digest: %v", err)
	}
	d := toolsDeployment(t, "--set", "tools.image.repository=registry.example.com/kt", "--set", "tools.image.digest="+zeroDigest)
	c := containerNamed(t, podSpec(t, d), "kaddie-tools")
	if c["image"] != "registry.example.com/kt@"+zeroDigest {
		t.Errorf("image = %v", c["image"])
	}
}

func TestToolsEnabledGatesOnlyTheWorkload(t *testing.T) {
	workload := []struct{ kind, name string }{
		{"Deployment", "kaddie-tools"},
		{"Service", "kaddie-tools"},
		{"ConfigMap", "kaddie-tools"},
		{"PodDisruptionBudget", "kaddie-tools"},
		{"NetworkPolicy", "kaddie-tools"},
		{"Certificate", "kaddie-tools-tls"},
	}
	on := render(t, chartDir)
	off := render(t, chartDir, "--set", "tools.enabled=false")
	for _, w := range workload {
		if find(on, w.kind, w.name) == nil {
			t.Errorf("default render has no %s/%s", w.kind, w.name)
		}
		if find(off, w.kind, w.name) != nil {
			t.Errorf("tools.enabled=false still renders %s/%s", w.kind, w.name)
		}
	}
	if len(off) != len(on)-len(workload) {
		t.Errorf("tools.enabled=false renders %d objects, want %d", len(off), len(on)-len(workload))
	}
	if find(off, "ServiceAccount", "kaddie-tools") == nil || find(off, "ClusterRole", "kaddie-tools") == nil {
		t.Error("tools.enabled=false dropped the kaddie-tools identity, which the RBAC tests need")
	}
}
