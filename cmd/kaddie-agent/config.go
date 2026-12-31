package main

import (
	"errors"
	"fmt"
	"os"
	"path"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/agent"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/prompts"
)

const (
	defaultConfigPath     = "/etc/kaddie-agent/config.yaml"
	defaultLLMKeyFile     = "/var/run/secrets/kaddie/llm/apiKey"
	defaultTokenDir       = "/var/run/secrets/kaddie/tokens" //nolint:gosec // G101: a directory of projected tokens, not a credential.
	defaultCAFile         = "/var/run/secrets/kaddie/ca/ca.crt"
	defaultMetricsAddr    = ":9090"
	sessionsTokenAudience = "kaddie-sessions"
	toolsTokenAudience    = "kaddie-tools"
)

type fileConfig struct {
	LLM struct {
		Provider            string `json:"provider"`
		Endpoint            string `json:"endpoint"`
		Model               string `json:"model"`
		CredentialsSecret   string `json:"credentialsSecret"`
		ContextWindowTokens int    `json:"contextWindowTokens"`
		MaxOutputTokens     int    `json:"maxOutputTokens"`
		TimeoutSeconds      int    `json:"timeoutSeconds"`
		PromptSet           string `json:"promptSet"`
	} `json:"llm"`
	Budgets struct {
		MaxTurns             int    `json:"maxTurns"`
		MaxToolCalls         int    `json:"maxToolCalls"`
		MaxInputTokensPerRun int64  `json:"maxInputTokensPerRun"`
		WallClock            string `json:"wallClock"`
		MaxProposals         int    `json:"maxProposals"`
		MaxReadProposals     int    `json:"maxReadProposals"`
		MaxWaits             int    `json:"maxWaits"`
		MaxWait              string `json:"maxWait"`
	} `json:"budgets"`
	Context struct {
		ClearAt               float64 `json:"clearAt"`
		SummarizeAt           float64 `json:"summarizeAt"`
		KeepRecentToolResults int     `json:"keepRecentToolResults"`
		KeepRecentTurns       int     `json:"keepRecentTurns"`
		TailRecords           int     `json:"tailRecords"`
		MaxCompactionsPerRun  int     `json:"maxCompactionsPerRun"`
		HeaderBytes           int     `json:"headerBytes"`
		CaseFileBytes         int     `json:"caseFileBytes"`
		TailBytes             int     `json:"tailBytes"`
	} `json:"context"`
	TranscriptLogging bool `json:"transcriptLogging"`
	Endpoints         struct {
		Sessions string `json:"sessions"`
		Tools    string `json:"tools"`
	} `json:"endpoints"`
}

func defaultFileConfig() *fileConfig {
	var c fileConfig
	c.LLM.CredentialsSecret = "kaddie-agent-llm"
	c.LLM.ContextWindowTokens = 200000
	c.LLM.MaxOutputTokens = 32768
	c.LLM.TimeoutSeconds = 600
	c.LLM.PromptSet = prompts.DefaultVersion
	b, ctx := agent.DefaultBudgets(), agent.DefaultContext()
	c.Budgets.MaxTurns, c.Budgets.MaxToolCalls = b.MaxTurns, b.MaxToolCalls
	c.Budgets.MaxInputTokensPerRun, c.Budgets.WallClock = b.MaxInputTokensPerRun, b.WallClock.String()
	c.Budgets.MaxProposals, c.Budgets.MaxReadProposals = b.MaxProposals, b.MaxReadProposals
	c.Budgets.MaxWaits, c.Budgets.MaxWait = b.MaxWaits, b.MaxWait.String()
	c.Context.ClearAt, c.Context.SummarizeAt = ctx.ClearAt, ctx.SummarizeAt
	c.Context.KeepRecentToolResults, c.Context.KeepRecentTurns = ctx.KeepRecentToolResults, ctx.KeepRecentTurns
	c.Context.TailRecords, c.Context.MaxCompactionsPerRun = ctx.TailRecords, ctx.MaxCompactionsPerRun
	c.Context.HeaderBytes, c.Context.CaseFileBytes, c.Context.TailBytes = ctx.HeaderBytes, ctx.CaseFileBytes, ctx.TailBytes
	c.Endpoints.Sessions = "https://kaddie-sessions.kaddie-system.svc:8443"
	c.Endpoints.Tools = "https://kaddie-tools.kaddie-system.svc:8443"
	return &c
}

type LLM struct {
	Provider            string
	Endpoint            string
	Model               string
	CredentialsSecret   string
	KeyFile             string
	ContextWindowTokens int
	MaxOutputTokens     int
	Timeout             time.Duration
}

type Endpoints struct{ Sessions, Tools string }

type Config struct {
	LLM       LLM
	Agent     agent.Config
	Endpoints Endpoints

	SessionsTokenFile string
	ToolsTokenFile    string
	CAFile            string
	MetricsAddr       string
}

type configError struct{ key, problem string }

func (e *configError) Error() string { return fmt.Sprintf("config key %s: %s", e.key, e.problem) }

func bad(key, format string, args ...any) error {
	return &configError{key: key, problem: fmt.Sprintf(format, args...)}
}

type paths struct{ llmKey, tokenDir, ca, metrics string }

func defaultPaths() paths {
	return paths{llmKey: defaultLLMKeyFile, tokenDir: defaultTokenDir, ca: defaultCAFile, metrics: defaultMetricsAddr}
}

func loadConfig(path string, p paths) (*Config, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the path is the --config flag, set by the operator.
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	fc := defaultFileConfig()
	if err := yaml.UnmarshalStrict(data, fc); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return fc.resolve(p)
}

func (fc *fileConfig) resolve(p paths) (*Config, error) {
	wall, err := time.ParseDuration(fc.Budgets.WallClock)
	switch {
	case err != nil:
		return nil, bad("budgets.wallClock", "%q is not a duration such as 20m", fc.Budgets.WallClock)
	case wall <= 0:
		return nil, bad("budgets.wallClock", "must be positive, got %s", fc.Budgets.WallClock)
	case fc.LLM.Provider == "":
		return nil, bad("llm.provider", "must name an adapter")
	case fc.LLM.Endpoint == "":
		return nil, bad("llm.endpoint", "must be set: it is the one LLM egress")
	case fc.LLM.Model == "":
		return nil, bad("llm.model", "must be set")
	case fc.LLM.CredentialsSecret == "":
		return nil, bad("llm.credentialsSecret", "must name the Secret that holds the API key")
	case fc.LLM.MaxOutputTokens < 1 || fc.LLM.MaxOutputTokens >= fc.LLM.ContextWindowTokens:
		return nil, bad("llm.maxOutputTokens", "must be at least 1 and below contextWindowTokens %d, got %d", fc.LLM.ContextWindowTokens, fc.LLM.MaxOutputTokens)
	case fc.LLM.TimeoutSeconds < 1:
		return nil, bad("llm.timeoutSeconds", "must be at least 1, got %d", fc.LLM.TimeoutSeconds)
	case fc.Budgets.MaxTurns < 1:
		return nil, bad("budgets.maxTurns", "must be at least 1, got %d", fc.Budgets.MaxTurns)
	case fc.Budgets.MaxToolCalls < 1:
		return nil, bad("budgets.maxToolCalls", "must be at least 1, got %d", fc.Budgets.MaxToolCalls)
	case fc.Budgets.MaxInputTokensPerRun < 1:
		return nil, bad("budgets.maxInputTokensPerRun", "must be at least 1, got %d", fc.Budgets.MaxInputTokensPerRun)
	case fc.Budgets.MaxProposals < 0 || fc.Budgets.MaxReadProposals < 0:
		return nil, bad("budgets.maxProposals", "limits must not be negative")
	case fc.Context.ClearAt <= 0 || fc.Context.ClearAt >= fc.Context.SummarizeAt || fc.Context.SummarizeAt > 1:
		return nil, bad("context.clearAt", "must satisfy 0 < clearAt < summarizeAt <= 1, got %g and %g", fc.Context.ClearAt, fc.Context.SummarizeAt)
	case fc.Context.TailRecords < 0 || fc.Context.KeepRecentToolResults < 0 || fc.Context.KeepRecentTurns < 0 || fc.Context.MaxCompactionsPerRun < 0:
		return nil, bad("context", "counts must not be negative")
	case fc.Context.HeaderBytes < 1 || fc.Context.CaseFileBytes < 1 || fc.Context.TailBytes < 1:
		return nil, bad("context.headerBytes", "byte caps must be positive")
	}
	maxWait, err := time.ParseDuration(fc.Budgets.MaxWait)
	switch {
	case fc.Budgets.MaxWaits < 0:
		return nil, bad("budgets.maxWaits", "must not be negative, got %d", fc.Budgets.MaxWaits)
	case err != nil:
		return nil, bad("budgets.maxWait", "%q is not a duration such as 30m", fc.Budgets.MaxWait)
	case maxWait < time.Minute || maxWait > session.MaxWaitSeconds*time.Second || maxWait%time.Minute != 0:
		return nil, bad("budgets.maxWait", "must be whole minutes from 1m to 24h, got %s", fc.Budgets.MaxWait)
	}
	for _, e := range []struct{ key, url string }{{"endpoints.sessions", fc.Endpoints.Sessions}, {"endpoints.tools", fc.Endpoints.Tools}} {
		if len(e.url) < 9 || e.url[:8] != "https://" {
			return nil, bad(e.key, "must be an https URL, got %q", e.url)
		}
	}
	if _, err := prompts.Load(fc.LLM.PromptSet); err != nil {
		return nil, bad("llm.promptSet", "%v", err)
	}

	return &Config{
		LLM: LLM{
			Provider: fc.LLM.Provider, Endpoint: fc.LLM.Endpoint, Model: fc.LLM.Model,
			CredentialsSecret: fc.LLM.CredentialsSecret, KeyFile: p.llmKey,
			ContextWindowTokens: fc.LLM.ContextWindowTokens, MaxOutputTokens: fc.LLM.MaxOutputTokens,
			Timeout: time.Duration(fc.LLM.TimeoutSeconds) * time.Second,
		},
		Agent: agent.Config{
			Budgets: agent.Budgets{
				MaxTurns: fc.Budgets.MaxTurns, MaxToolCalls: fc.Budgets.MaxToolCalls,
				MaxInputTokensPerRun: fc.Budgets.MaxInputTokensPerRun, WallClock: wall,
				MaxProposals: fc.Budgets.MaxProposals, MaxReadProposals: fc.Budgets.MaxReadProposals,
				MaxWaits: fc.Budgets.MaxWaits, MaxWait: maxWait,
			},
			Context: agent.ContextConfig{
				ClearAt: fc.Context.ClearAt, SummarizeAt: fc.Context.SummarizeAt,
				KeepRecentToolResults: fc.Context.KeepRecentToolResults, KeepRecentTurns: fc.Context.KeepRecentTurns,
				TailRecords: fc.Context.TailRecords, MaxCompactionsPerRun: fc.Context.MaxCompactionsPerRun,
				HeaderBytes: fc.Context.HeaderBytes, CaseFileBytes: fc.Context.CaseFileBytes, TailBytes: fc.Context.TailBytes,
			},
			LLM:               agent.LLMConfig{ContextWindowTokens: fc.LLM.ContextWindowTokens, MaxOutputTokens: fc.LLM.MaxOutputTokens},
			TranscriptLogging: fc.TranscriptLogging,
			PromptVersion:     fc.LLM.PromptSet,
		},
		Endpoints:         Endpoints{Sessions: fc.Endpoints.Sessions, Tools: fc.Endpoints.Tools},
		SessionsTokenFile: path.Join(p.tokenDir, sessionsTokenAudience),
		ToolsTokenFile:    path.Join(p.tokenDir, toolsTokenAudience),
		CAFile:            p.ca,
		MetricsAddr:       p.metrics,
	}, nil
}

func (c *Config) checkLLMCredential() error {
	b, err := os.ReadFile(c.LLM.KeyFile)
	switch {
	case errors.Is(err, os.ErrNotExist):
		return fmt.Errorf("the LLM credential is missing: Secret %q must exist in kaddie-system and hold the key apiKey, mounted at %s (create it with: kubectl -n kaddie-system create secret generic %s --from-literal=apiKey=<key>)",
			c.LLM.CredentialsSecret, c.LLM.KeyFile, c.LLM.CredentialsSecret)
	case err != nil:
		return fmt.Errorf("the LLM credential Secret %q could not be read at %s: %w", c.LLM.CredentialsSecret, c.LLM.KeyFile, err)
	case len(trimSpace(b)) == 0:
		return fmt.Errorf("the LLM credential is empty: key apiKey of Secret %q, at %s, holds no value", c.LLM.CredentialsSecret, c.LLM.KeyFile)
	}
	return nil
}

func trimSpace(b []byte) []byte {
	start, end := 0, len(b)
	for start < end && (b[start] == ' ' || b[start] == '\n' || b[start] == '\r' || b[start] == '\t') {
		start++
	}
	for end > start && (b[end-1] == ' ' || b[end-1] == '\n' || b[end-1] == '\r' || b[end-1] == '\t') {
		end--
	}
	return b[start:end]
}
