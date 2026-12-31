package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"
)

var components = []string{"kaddie-agent", "kaddie-git-adapter", "kaddie-sessions", "kaddie-store-fs", "kaddie-tools", "kaddie-ui"}

// chartCopy copies the real Chart.yaml and values.yaml into a temp chart dir.
func chartCopy(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	for _, f := range []string{"Chart.yaml", "values.yaml"} {
		b, err := os.ReadFile(filepath.Join("..", "..", "..", "charts", "kaddie", f))
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(dir, f), b, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func chartVersion(t *testing.T, dir string) (version, appVersion string) {
	t.Helper()
	var c struct{ Version, AppVersion string }
	b, err := os.ReadFile(filepath.Join(dir, "Chart.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := yaml.Unmarshal(b, &c); err != nil {
		t.Fatal(err)
	}
	return c.Version, c.AppVersion
}

func digestFile(t *testing.T, registry string, names ...string) string {
	t.Helper()
	var b strings.Builder
	for i, n := range names {
		fmt.Fprintf(&b, "%s/%s@sha256:%064x\n", registry, n, i+1)
	}
	f := filepath.Join(t.TempDir(), "digests.txt")
	if err := os.WriteFile(f, []byte(b.String()), 0o600); err != nil {
		t.Fatal(err)
	}
	return f
}

func TestStampsEveryImageAndKeepsComments(t *testing.T) {
	dir := chartCopy(t)
	before, _ := os.ReadFile(filepath.Join(dir, "values.yaml"))
	if err := run(dir, "0.0.0-dryrun.abc1234", true, digestFile(t, "ghcr.io/kaddieorg/dryrun", components...)); err != nil {
		t.Fatal(err)
	}
	if v, av := chartVersion(t, dir); v != "0.0.0-dryrun.abc1234" || av != "0.0.0-dryrun.abc1234" {
		t.Errorf("Chart.yaml version, appVersion = %s, %s", v, av)
	}
	after, _ := os.ReadFile(filepath.Join(dir, "values.yaml"))
	if strings.Contains(string(after), placeholder) {
		t.Error("a placeholder digest is left")
	}
	for i, n := range components {
		want := fmt.Sprintf("repository: ghcr.io/kaddieorg/dryrun/%s\n", n)
		if !strings.Contains(string(after), want) || !strings.Contains(string(after), fmt.Sprintf("digest: sha256:%064x", i+1)) {
			t.Errorf("%s not stamped", n)
		}
	}
	if got, want := strings.Count(string(after), "\n"), strings.Count(string(before), "\n"); got != want {
		t.Errorf("values.yaml has %d lines after stamping, %d before", got, want)
	}
	if !strings.Contains(string(after), "# ReadWriteOnce") {
		t.Error("stamping dropped comments")
	}
}

func TestReleaseVersionMustMatchChart(t *testing.T) {
	dir := chartCopy(t)
	v, _ := chartVersion(t, dir)
	if err := run(dir, v, false, ""); err != nil {
		t.Errorf("Chart.yaml's own version %s: %v", v, err)
	}
	err := run(dir, "9.9.9", false, "")
	if err == nil || !strings.Contains(err.Error(), "want 9.9.9") {
		t.Errorf("mismatched version: err = %v, want a mismatch", err)
	}
	if got, _ := chartVersion(t, dir); got != v {
		t.Errorf("a failed check rewrote Chart.yaml to %s", got)
	}
}

func TestRefusesIncompleteOrBadDigests(t *testing.T) {
	v, _ := chartVersion(t, chartCopy(t))
	for name, digests := range map[string]string{
		"missing component": digestFile(t, "ghcr.io/kaddieorg", components[1:]...),
		"unknown component": digestFile(t, "ghcr.io/kaddieorg", append(components, "kaddie-unknown")...),
	} {
		if err := run(chartCopy(t), v, false, digests); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
	bad := filepath.Join(t.TempDir(), "d.txt")
	for _, line := range []string{"ghcr.io/kaddieorg/kaddie-agent:v1", "ghcr.io/kaddieorg/kaddie-agent@" + placeholder} {
		if err := os.WriteFile(bad, []byte(line+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := run(chartCopy(t), v, false, bad); err == nil {
			t.Errorf("%q: no error", line)
		}
	}
	if err := run(chartCopy(t), "v0.1.0", false, ""); err == nil {
		t.Error("version with a leading v: no error")
	}
}
