package main

import (
	"fmt"
	"os"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/tools/schema"
)

type limitsSection struct {
	Timeout          string `json:"timeout"`
	MaxConcurrent    int    `json:"maxConcurrent"`
	CallsPerMinute   int    `json:"callsPerMinute"`
	MaxResultBytes   int    `json:"maxResultBytes"`
	MaxResponseBytes int    `json:"maxResponseBytes"`
	MaxArgumentBytes int    `json:"maxArgumentBytes"`
}

type config struct {
	Defaults struct {
		Limits limitsSection `json:"limits"`
	} `json:"defaults"`
	Sources   []map[string]any `json:"sources"`
	AgentRead struct {
		Ownership string `json:"ownership"`
	} `json:"agentRead"`
	Proposals struct {
		ExpirySeconds int `json:"expirySeconds"`
	} `json:"proposals"`
}

func defaultConfig() *config {
	var c config
	c.Defaults.Limits = limitsSection{
		Timeout: "10s", MaxConcurrent: 4, CallsPerMinute: 60,
		MaxResultBytes: 65536, MaxResponseBytes: 8388608, MaxArgumentBytes: schema.MaxArgumentBytes,
	}
	c.AgentRead.Ownership = "cluster"
	return &c
}

type settings struct {
	Timeout          time.Duration
	MaxResultBytes   int
	MaxArgumentBytes int
	ProposalExpiry   time.Duration
}

type configError struct{ key, problem string }

func (e *configError) Error() string { return fmt.Sprintf("config key %s: %s", e.key, e.problem) }

func bad(key, format string, args ...any) error {
	return &configError{key: key, problem: fmt.Sprintf(format, args...)}
}

const minResultBytes = 1024

func loadSettings(path string) (*settings, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the path is the --config flag, set by the operator.
	if err != nil {
		return nil, fmt.Errorf("config: %w (the chart renders it from tools.* into the ConfigMap kaddie-tools)", err)
	}
	c := defaultConfig()
	if err := yaml.UnmarshalStrict(data, c); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return c.resolve()
}

func (c *config) resolve() (*settings, error) {
	l := c.Defaults.Limits
	timeout, err := time.ParseDuration(l.Timeout)
	switch {
	case err != nil:
		return nil, bad("defaults.limits.timeout", "%q is not a duration such as 10s", l.Timeout)
	case timeout <= 0:
		return nil, bad("defaults.limits.timeout", "must be positive, got %s", l.Timeout)
	case l.MaxConcurrent < 1:
		return nil, bad("defaults.limits.maxConcurrent", "must be at least 1, got %d", l.MaxConcurrent)
	case l.CallsPerMinute < 1:
		return nil, bad("defaults.limits.callsPerMinute", "must be at least 1, got %d", l.CallsPerMinute)
	case l.MaxResultBytes < minResultBytes:
		return nil, bad("defaults.limits.maxResultBytes", "must be at least %d, got %d", minResultBytes, l.MaxResultBytes)
	case l.MaxResponseBytes < 1:
		return nil, bad("defaults.limits.maxResponseBytes", "must be at least 1, got %d", l.MaxResponseBytes)
	case l.MaxArgumentBytes < 1:
		return nil, bad("defaults.limits.maxArgumentBytes", "must be at least 1, got %d", l.MaxArgumentBytes)
	case len(c.Sources) > 0:
		return nil, bad("sources", "external sources arrive with v1.1 (implementation plan T9.1); this build serves the built-in tools only, but the config lists %d", len(c.Sources))
	case c.AgentRead.Ownership == "git":
		return nil, bad("agentRead.ownership", "git ownership arrives with v2 (implementation plan T12.10); until then propose_read builds only cluster-mode read proposals")
	case c.AgentRead.Ownership != "cluster":
		return nil, bad("agentRead.ownership", "must be cluster or git, got %q", c.AgentRead.Ownership)
	case c.Proposals.ExpirySeconds < 0:
		return nil, bad("proposals.expirySeconds", "must not be negative, got %d", c.Proposals.ExpirySeconds)
	}
	return &settings{
		Timeout: timeout, MaxResultBytes: l.MaxResultBytes, MaxArgumentBytes: l.MaxArgumentBytes,
		ProposalExpiry: time.Duration(c.Proposals.ExpirySeconds) * time.Second,
	}, nil
}
