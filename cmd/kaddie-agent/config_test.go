package main

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/agent"
)

// sampleConfig is yaml-samples/configmaps/configmap-kaddie-agent.yaml's
// config.yaml.
const sampleConfig = `
llm:
  provider: example-adapter
  endpoint: https://llm.example.com/v1
  model: example-model-id
  credentialsSecret: kaddie-agent-llm
  contextWindowTokens: 200000
  maxOutputTokens: 32768
  timeoutSeconds: 600
  promptSet: v1
budgets:
  maxTurns: 20
  maxToolCalls: 50
  maxInputTokensPerRun: 3500000
  wallClock: 20m
  maxProposals: 3
  maxReadProposals: 10
  maxWaits: 12
  maxWait: 30m
context:
  clearAt: 0.60
  summarizeAt: 0.85
  keepRecentToolResults: 3
  keepRecentTurns: 4
  tailRecords: 20
  maxCompactionsPerRun: 3
  headerBytes: 73728
  caseFileBytes: 32768
  tailBytes: 65536
transcriptLogging: false
endpoints:
  sessions: https://kaddie-sessions.kaddie-system.svc:8443
  tools: https://kaddie-tools.kaddie-system.svc:8443
`

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.yaml")
	if err := os.WriteFile(p, []byte(body), 0o600); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestTheSampleConfigMapLoadsToTheDefaults(t *testing.T) {
	cfg, err := loadConfig(writeConfig(t, sampleConfig), defaultPaths())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent.Budgets != agent.DefaultBudgets() || cfg.Agent.Context != agent.DefaultContext() {
		t.Errorf("budgets %+v context %+v", cfg.Agent.Budgets, cfg.Agent.Context)
	}
	if cfg.LLM.Timeout != 10*time.Minute || cfg.LLM.Model != "example-model-id" || cfg.Agent.TranscriptLogging {
		t.Errorf("llm = %+v transcriptLogging = %v", cfg.LLM, cfg.Agent.TranscriptLogging)
	}
	if cfg.SessionsTokenFile != "/var/run/secrets/kaddie/tokens/kaddie-sessions" || cfg.ToolsTokenFile != "/var/run/secrets/kaddie/tokens/kaddie-tools" || cfg.CAFile != "/var/run/secrets/kaddie/ca/ca.crt" {
		t.Errorf("token and CA files = %q %q %q", cfg.SessionsTokenFile, cfg.ToolsTokenFile, cfg.CAFile)
	}
	if cfg.Agent.LLM.MaxOutputTokens != 32768 || cfg.Agent.PromptVersion != "v1" {
		t.Errorf("agent config = %+v", cfg.Agent)
	}
}

func TestMinimalConfigTakesTheDefaults(t *testing.T) {
	cfg, err := loadConfig(writeConfig(t, "llm: {provider: p, endpoint: 'https://x', model: m}\n"), defaultPaths())
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Agent.Budgets != agent.DefaultBudgets() || cfg.LLM.CredentialsSecret != "kaddie-agent-llm" {
		t.Errorf("cfg = %+v", cfg)
	}
}

func TestConfigRefusals(t *testing.T) {
	tests := []struct {
		name, old, new, want string
	}{
		{"unknown key", "maxTurns: 20", "maxTurnz: 20", "maxTurnz"},
		{"bad duration", "wallClock: 20m", "wallClock: soon", "budgets.wallClock"},
		{"zero turns", "maxTurns: 20", "maxTurns: 0", "budgets.maxTurns"},
		{"negative waits", "maxWaits: 12", "maxWaits: -1", "budgets.maxWaits"},
		{"bad wait", "maxWait: 30m", "maxWait: soon", "budgets.maxWait"},
		{"wait of part of a minute", "maxWait: 30m", "maxWait: 90s", "budgets.maxWait"},
		{"wait over a day", "maxWait: 30m", "maxWait: 25h", "budgets.maxWait"},
		{"output over window", "maxOutputTokens: 32768", "maxOutputTokens: 300000", "llm.maxOutputTokens"},
		{"plain http", "tools: https://kaddie-tools.kaddie-system.svc:8443", "tools: http://kaddie-tools:8080", "endpoints.tools"},
		{"thresholds", "clearAt: 0.60", "clearAt: 0.9", "context.clearAt"},
		{"unknown prompt set", "promptSet: v1", "promptSet: v9", "llm.promptSet"},
		{"no endpoint", "endpoint: https://llm.example.com/v1", "endpoint: ''", "llm.endpoint"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			if !strings.Contains(sampleConfig, tc.old) {
				t.Fatalf("the sample has no %q", tc.old)
			}
			body := strings.Replace(sampleConfig, tc.old, tc.new, 1)
			_, err := loadConfig(writeConfig(t, body), defaultPaths())
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to mention %q", err, tc.want)
			}
		})
	}
	if _, err := loadConfig(filepath.Join(t.TempDir(), "absent.yaml"), defaultPaths()); err == nil {
		t.Error("a missing config file was accepted")
	}
}

func TestMissingLLMSecretStopsStartupNamingTheSecretAndTheFile(t *testing.T) {
	dir := t.TempDir()
	cfgPath := writeConfig(t, strings.Replace(sampleConfig, "credentialsSecret: kaddie-agent-llm", "credentialsSecret: my-llm-secret", 1))
	key := filepath.Join(dir, "llm", "apiKey")

	var stderr bytes.Buffer
	if code := run([]string{"--config", cfgPath, "--llm-key-file", key}, &stderr); code != exitBadConfig {
		t.Fatalf("exit code %d, want %d", code, exitBadConfig)
	}
	for _, want := range []string{"my-llm-secret", key, "apiKey"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr %q does not name %q", stderr.String(), want)
		}
	}

	if err := os.MkdirAll(filepath.Dir(key), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(key, []byte("\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	stderr.Reset()
	if code := run([]string{"--config", cfgPath, "--llm-key-file", key}, &stderr); code != exitBadConfig {
		t.Fatalf("exit code %d for an empty key, want %d", code, exitBadConfig)
	}
	for _, want := range []string{"my-llm-secret", key, "empty"} {
		if !strings.Contains(stderr.String(), want) {
			t.Errorf("stderr %q does not name %q", stderr.String(), want)
		}
	}
}

func TestInvalidConfigExitsWithTheBadConfigCode(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"--config", writeConfig(t, "llm: {bogus: 1}\n")}, &stderr); code != exitBadConfig {
		t.Errorf("exit code %d", code)
	}
	if code := run([]string{"--version"}, &stderr); code != exitOK {
		t.Errorf("--version exit code %d", code)
	}
}
