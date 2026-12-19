package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"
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

func set(cfg map[string]any, path string, value any) {
	keys := strings.Split(path, ".")
	m := cfg
	for _, k := range keys[:len(keys)-1] {
		m = m[k].(map[string]any)
	}
	m[keys[len(keys)-1]] = value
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

func TestConfig_AcceptsWhatTheChartRenders(t *testing.T) {
	st, err := loadSettings(writeConfig(t, chartConfig(t)))
	if err != nil {
		t.Fatalf("the chart's default config is refused: %v", err)
	}
	if st.Timeout != 10*time.Second || st.MaxResultBytes != 65536 || st.MaxArgumentBytes != 16384 {
		t.Fatalf("settings = %+v", st)
	}
}

func TestConfig_Refusals(t *testing.T) {
	tests := []struct {
		name, key string
		value     any
		want      string
	}{
		{"timeout not a duration", "defaults.limits.timeout", "ten", "defaults.limits.timeout"},
		{"timeout not positive", "defaults.limits.timeout", "0s", "positive"},
		{"no concurrency", "defaults.limits.maxConcurrent", 0, "defaults.limits.maxConcurrent"},
		{"no rate", "defaults.limits.callsPerMinute", 0, "defaults.limits.callsPerMinute"},
		{"result cap under the marker", "defaults.limits.maxResultBytes", 100, "defaults.limits.maxResultBytes"},
		{"no response cap", "defaults.limits.maxResponseBytes", 0, "defaults.limits.maxResponseBytes"},
		{"no argument cap", "defaults.limits.maxArgumentBytes", 0, "defaults.limits.maxArgumentBytes"},
		{"external source", "sources", []any{map[string]any{"name": "x"}}, "T9.1"},
		{"unknown ownership", "agentRead.ownership", "both", "agentRead.ownership"},
		{"git ownership before T12.10", "agentRead.ownership", "git", "T12.10"},
		{"negative expiry", "proposals.expirySeconds", -1, "proposals.expirySeconds"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			cfg := chartConfig(t)
			set(cfg, tt.key, tt.value)
			_, err := loadSettings(writeConfig(t, cfg))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want one naming %q", err, tt.want)
			}
		})
	}
}

func TestConfig_RefusesAnUnknownKey(t *testing.T) {
	cfg := chartConfig(t)
	cfg["surprise"] = true
	if _, err := loadSettings(writeConfig(t, cfg)); err == nil {
		t.Fatal("an unknown top-level key is accepted")
	}
}

func TestConfig_MissingFile(t *testing.T) {
	if _, err := loadSettings(filepath.Join(t.TempDir(), "absent.yaml")); err == nil {
		t.Fatal("a missing file is accepted")
	}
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
	t.Run("bad config", func(t *testing.T) {
		code, msg := startup(t, "--config", filepath.Join(t.TempDir(), "absent.yaml"))
		if code != exitBadConfig || !strings.Contains(msg, "config") {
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

func TestConfig_ProposalExpiryIsSeconds(t *testing.T) {
	cfg := chartConfig(t)
	st, err := loadSettings(writeConfig(t, cfg))
	if err != nil || st.ProposalExpiry != 0 {
		t.Fatalf("the default expiry = %v, %v; want never", st.ProposalExpiry, err)
	}
	set(cfg, "proposals.expirySeconds", 3600)
	st, err = loadSettings(writeConfig(t, cfg))
	if err != nil || st.ProposalExpiry != time.Hour {
		t.Fatalf("expiry = %v, %v; want 1h", st.ProposalExpiry, err)
	}
}
