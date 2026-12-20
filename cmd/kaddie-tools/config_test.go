package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/tools/app"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
)

// chartConfig is what the chart renders into config.yaml, built from
// values.yaml the way templates/kaddie-tools/_helpers.tpl does.
func chartConfig(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "charts", "kaddie", "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		AgentRead map[string]any `json:"agentRead"`
		Proposals map[string]any `json:"proposals"`
		Tools     map[string]any `json:"tools"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	return map[string]any{
		"defaults":  values.Tools["defaults"],
		"sources":   values.Tools["sources"],
		"agentRead": map[string]any{"ownership": values.AgentRead["ownership"]},
		"proposals": map[string]any{"expirySeconds": values.Proposals["expirySeconds"]},
	}
}

func writeConfig(t *testing.T, cfg map[string]any) string {
	t.Helper()
	b, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, b, 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func startup(t *testing.T, args ...string) (int, string) {
	t.Helper()
	var stderr bytes.Buffer
	code := run(args, &stderr)
	return code, stderr.String()
}

func TestRun_ExitCodes(t *testing.T) {
	good := writeConfig(t, chartConfig(t))
	t.Run("version", func(t *testing.T) {
		if code, _ := startup(t, "--version"); code != exitOK {
			t.Errorf("exit %d", code)
		}
	})
	t.Run("bad flag", func(t *testing.T) {
		if code, _ := startup(t, "--nope"); code != exitBadConfig {
			t.Errorf("exit %d", code)
		}
	})
	t.Run("missing config", func(t *testing.T) {
		code, msg := startup(t, "--config", filepath.Join(t.TempDir(), "absent.yaml"))
		if code != exitBadConfig || !strings.Contains(msg, "config") {
			t.Errorf("exit %d, stderr %q", code, msg)
		}
	})
	t.Run("structural error names the key", func(t *testing.T) {
		cfg := chartConfig(t)
		cfg["sources"] = []any{map[string]any{"name": "Bad_Name", "type": "http", "url": "https://x.example"}}
		code, msg := startup(t, "--config", writeConfig(t, cfg))
		if code != exitBadConfig || !strings.Contains(msg, "sources[0].name") {
			t.Errorf("exit %d, stderr %q", code, msg)
		}
	})
	t.Run("a source type this build lacks", func(t *testing.T) {
		built := app.SourceTypes
		app.SourceTypes = registry.Factories{}
		t.Cleanup(func() { app.SourceTypes = built })
		cfg := chartConfig(t)
		cfg["sources"] = []any{map[string]any{"name": "grafana", "type": "mcp", "url": "https://grafana.example/mcp"}}
		code, msg := startup(t, "--config", writeConfig(t, cfg))
		if code != exitBadConfig || !strings.Contains(msg, "sources[0].type") || !strings.Contains(msg, "not built into") {
			t.Errorf("exit %d, stderr %q", code, msg)
		}
	})
	t.Run("missing key names the Secret, the file and the command", func(t *testing.T) {
		key := filepath.Join(t.TempDir(), "hmacKey")
		code, msg := startup(t, "--config", good, "--redaction-key-file", key)
		if code != exitFailure {
			t.Fatalf("exit %d", code)
		}
		for _, want := range []string{"kaddie-redaction-key", "hmacKey", key, "kubectl -n kaddie-system create secret generic"} {
			if !strings.Contains(msg, want) {
				t.Errorf("stderr lacks %q:\n%s", want, msg)
			}
		}
	})
	t.Run("short key", func(t *testing.T) {
		key := filepath.Join(t.TempDir(), "hmacKey")
		if err := os.WriteFile(key, []byte("short"), 0o600); err != nil {
			t.Fatal(err)
		}
		if code, msg := startup(t, "--config", good, "--redaction-key-file", key); code != exitFailure || !strings.Contains(msg, "kaddie-redaction-key") {
			t.Errorf("exit %d, stderr %q", code, msg)
		}
	})
	t.Run("missing TLS pair names the Secret and the files", func(t *testing.T) {
		key := filepath.Join(t.TempDir(), "hmacKey")
		if err := os.WriteFile(key, []byte(strings.Repeat("k", 40)), 0o600); err != nil {
			t.Fatal(err)
		}
		dir := t.TempDir()
		code, msg := startup(t, "--config", good, "--redaction-key-file", key, "--tls-dir", dir)
		if code != exitFailure {
			t.Fatalf("exit %d", code)
		}
		for _, want := range []string{"kaddie-tools-tls", "tls.crt", "tls.key", dir} {
			if !strings.Contains(msg, want) {
				t.Errorf("stderr lacks %q:\n%s", want, msg)
			}
		}
	})
}
