package chart

import (
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func gitAdapterDeployment(t *testing.T, args ...string) *unstructured.Unstructured {
	t.Helper()
	d := find(render(t, chartDir, args...), "Deployment", "kaddie-git-adapter")
	if d == nil {
		t.Fatal("no kaddie-git-adapter Deployment rendered")
	}
	return d
}

// Both components that mount the git credentials take the Secret's name from
// one value, and are told it when it isn't the one they know.
func TestGitCredentialsSecretNameReachesBothComponents(t *testing.T) {
	for _, tc := range []struct {
		name, secret string
		flag         bool
		args         []string
	}{
		{name: "default", secret: "kaddie-git-credentials"},
		{"another name", "my-git", true, []string{"--set", "gitCredentialsSecretName=my-git"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			objs := render(t, chartDir, tc.args...)
			for deployment, container := range map[string]string{"kaddie-tools": "kaddie-tools", "kaddie-git-adapter": "controller"} {
				spec := podSpec(t, find(objs, "Deployment", deployment))
				volume := volumeNamed(spec, "git-credentials")["secret"].(map[string]any)
				if volume["secretName"] != tc.secret || volume["optional"] != true {
					t.Errorf("%s mounts %v, want the optional Secret %s", deployment, volume, tc.secret)
				}
				args := asSlice(containerNamed(t, spec, container)["args"])
				if got := slices.Contains(args, any("--git-credentials-secret="+tc.secret)); got != tc.flag {
					t.Errorf("%s args = %v, the Secret's name among them = %v, want %v", deployment, args, got, tc.flag)
				}
			}
		})
	}
}

func TestGitAdapterSandboxMemoryFollowsTheLimit(t *testing.T) {
	objs := render(t, chartDir, "--set", "gitAdapter.limits.memory=1Gi", "--set", "gitAdapter.limits.timeout=5s", "--set", "proposals.expirySeconds=60")
	limit, _, _ := unstructured.NestedString(containerNamed(t, podSpec(t, find(objs, "Deployment", "kaddie-git-adapter")), "render-sandbox"), "resources", "limits", "memory")
	if limit != "1Gi" {
		t.Errorf("the render-sandbox memory limit is %q, want 1Gi", limit)
	}
	raw, _, _ := unstructured.NestedString(find(objs, "ConfigMap", "kaddie-git-adapter").Object, "data", "config.yaml")
	var cfg struct {
		Limits    struct{ Memory, Timeout string }
		Proposals struct{ ExpirySeconds int }
	}
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if cfg.Limits.Memory != "1Gi" || cfg.Limits.Timeout != "5s" || cfg.Proposals.ExpirySeconds != 60 {
		t.Errorf("config.yaml = %s", raw)
	}
}

func TestGitAdapterHostKinds(t *testing.T) {
	for _, tc := range []struct {
		args []string
		want map[string]string
	}{
		{nil, map[string]string{}},
		{[]string{"--set-json", `gitAdapter.hostKinds={"git.example.com":"gitea"}`}, map[string]string{"git.example.com": "gitea"}},
	} {
		cm := find(render(t, chartDir, tc.args...), "ConfigMap", "kaddie-git-adapter")
		raw, _, _ := unstructured.NestedString(cm.Object, "data", "config.yaml")
		var cfg struct{ HostKinds map[string]string }
		if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
			t.Fatal(err)
		}
		if !maps.Equal(cfg.HostKinds, tc.want) || cfg.HostKinds == nil {
			t.Errorf("%v: hostKinds = %v in:\n%s", tc.args, cfg.HostKinds, raw)
		}
	}
}

func TestGitAdapterValuesAreChecked(t *testing.T) {
	for _, value := range []string{
		"gitAdapter.image.digest=", "gitAdapter.maxRequests=201", "gitAdapter.maxRenderBytes=524289",
		"gitAdapter.recheckIntervalMinutes=0", "gitAdapter.recheckIntervalMinutes=61", "gitAdapter.limits.memory=big",
		// An empty list in a NetworkPolicy rule admits every address or port.
		"gitAdapter.networkPolicy.gitHosts.cidrs=null", "gitAdapter.networkPolicy.kubeAPIServer.ports=null",
	} {
		if _, err := helmTemplate(chartDir, "--set", value); err == nil {
			t.Errorf("%s rendered", value)
		}
	}
	for _, list := range []string{"gitHosts.cidrs", "gitHosts.ports", "kubeAPIServer.cidrs", "kubeAPIServer.ports"} {
		if _, err := helmTemplate(chartDir, "--set-json", "gitAdapter.networkPolicy."+list+"=[]"); err == nil {
			t.Errorf("an empty %s rendered", list)
		}
	}
}

func TestGitAdapterRollsOnConfigChange(t *testing.T) {
	sum := func(args ...string) string {
		s, _, _ := unstructured.NestedString(gitAdapterDeployment(t, args...).Object, "spec", "template", "metadata", "annotations", "checksum/config")
		return s
	}
	if a, b := sum(), sum("--set", "gitAdapter.maxRequests=10"); a == "" || a == b {
		t.Errorf("checksum/config is %q before a config change and %q after", a, b)
	}
}

func TestGitAdapterEnabledGatesOnlyTheWorkload(t *testing.T) {
	on := render(t, chartDir)
	off := render(t, chartDir, "--set", "gitAdapter.enabled=false")
	for _, kind := range []string{"Deployment", "ConfigMap", "NetworkPolicy"} {
		if find(on, kind, "kaddie-git-adapter") == nil {
			t.Errorf("default render has no %s", kind)
		}
	}
	if len(off) != len(on)-3 {
		t.Errorf("gitAdapter.enabled=false renders %d objects, want %d", len(off), len(on)-3)
	}
	if find(off, "ServiceAccount", "kaddie-git-adapter") == nil || find(off, "ClusterRole", "kaddie-git-adapter") == nil {
		t.Error("gitAdapter.enabled=false dropped the kaddie-git-adapter identity")
	}
}

func TestInstallNotes_NameTheConfiguredGitSecret(t *testing.T) {
	probe := t.TempDir()
	copyDir(t, chartDir, probe)
	if err := os.WriteFile(filepath.Join(probe, "templates", "zz-notes-probe.yaml"), []byte(notesProbe), 0o600); err != nil {
		t.Fatal(err)
	}
	cm := find(render(t, probe, "--set", "gitCredentialsSecretName=my-git"), "ConfigMap", "notes-probe")
	text, _, _ := unstructured.NestedString(cm.Object, "data", "secrets")
	if !strings.Contains(text, "Secret my-git with one key per git host") || strings.Contains(text, "kaddie-git-credentials") {
		t.Errorf("the notes name another Secret:\n%s", text)
	}
}
