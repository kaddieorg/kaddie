package main

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/gitadapter/renderstep"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
)

func write(t *testing.T, content string) string {
	t.Helper()
	file := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
	return file
}

func TestConfig_TheSampleIsTheDefault(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "test", "fixtures", "yaml-samples", "configmaps", "configmap-kaddie-git-adapter.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var sample corev1.ConfigMap
	if err := yaml.UnmarshalStrict(raw, &sample); err != nil {
		t.Fatal(err)
	}
	builtIn, err := githost.NewKinds(nil)
	if err != nil {
		t.Fatal(err)
	}
	want := settings{
		HostKinds:     builtIn,
		SandboxSocket: "/run/render/sock", RecheckInterval: 15 * time.Minute,
		Render: renderstep.Settings{
			Limits:    sandbox.Limits{Timeout: time.Minute, MemoryBytes: 512 << 20, OutputBytes: 10 << 20, Objects: 5000},
			RepoBytes: 256 << 20, RepoFiles: 50000,
			Status:                 preview.Limits{Requests: 200, Bytes: 512 << 10},
			RerenderOnConfigChange: true,
		},
	}
	for name, content := range map[string]string{"the sample": sample.Data["config.yaml"], "an empty file": ""} {
		if got, err := loadSettings(write(t, content)); err != nil || !reflect.DeepEqual(*got, want) {
			t.Errorf("%s: %+v, %v, want %+v", name, got, err, want)
		}
	}
	if got, err := loadSettings(write(t, "proposals: {expirySeconds: 90}")); err != nil || got.Render.Expiry != 90*time.Second {
		t.Errorf("expirySeconds: %+v, %v", got, err)
	}
	got, err := loadSettings(write(t, "hostKinds: {git.example.com: gitea}"))
	if err != nil {
		t.Fatal(err)
	}
	if kind, ok := got.HostKinds.Of("git.example.com"); !ok || kind != githost.Gitea {
		t.Errorf("the declared host has the kind %q, %v", kind, ok)
	}
}

func TestConfig_RefusesWhatCannotWork(t *testing.T) {
	for _, tc := range []struct{ content, want string }{
		{"limits: {timeout: soon}", "limits.timeout"},
		{"limits: {timeout: 0s}", "limits"},
		{"limits: {memory: lots}", "limits.memory"},
		{"limits: {memory: 64Mi}", "limits"},
		{"limits: {repoBytes: 0}", "limits.repoBytes"},
		{"limits: {repoFiles: 0}", "limits.repoFiles"},
		{"maxRequests: 201", "maxRequests"},
		{"maxRenderBytes: 524289", "maxRenderBytes"},
		{"sandboxSocket: ''", "sandboxSocket"},
		{"recheckIntervalMinutes: 61", "recheckIntervalMinutes"},
		{"proposals: {expirySeconds: -1}", "proposals.expirySeconds"},
		{"redaction: true", "redaction"},
		{"hostKinds: {git.example.com: bitbucket}", "hostKinds: the kind of git.example.com"},
		{"hostKinds: {github.com: gitea}", "hostKinds: the kind of github.com"},
	} {
		if _, err := loadSettings(write(t, tc.content)); err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%s: %v, want an error naming %s", tc.content, err, tc.want)
		}
	}
}

func TestTheSandboxModesCannotBeTurnedOff(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	socket := "--socket=" + filepath.Join(t.TempDir(), "gone", "sock")
	for _, tc := range []struct {
		args []string
		want int
	}{
		{[]string{socket, "--no-network", "--no-plugins"}, exitFailure},
		{[]string{socket, "--no-network=false"}, exitBadConfig},
		{[]string{socket, "--no-plugins=false"}, exitBadConfig},
	} {
		var stderr bytes.Buffer
		if got := runSandbox(ctx, tc.args, &stderr); got != tc.want {
			t.Errorf("%v: exit %d, want %d\n%s", tc.args, got, tc.want, stderr.String())
		}
	}
}

func TestGT16_TheProposalEngineIsNotLinked(t *testing.T) {
	out, err := exec.Command("go", "list", "-deps", ".").Output()
	if err != nil {
		t.Fatal(err)
	}
	for _, pkg := range strings.Fields(string(out)) {
		if strings.HasPrefix(pkg+"/", "github.com/kaddieorg/kaddie/pkg/proposal/") {
			t.Errorf("kaddie-git-adapter links %s; what it needs of a proposal is in pkg/gitproposal (GitOps §17)", pkg)
		}
	}
}
