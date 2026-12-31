package main

import (
	"fmt"
	"os"
	"path/filepath"
	"time"

	"k8s.io/apimachinery/pkg/api/resource"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/gitadapter/renderstep"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
)

// The most that status.render may hold (GitOps §5.1). The CRD refuses more
// requests.
const (
	maxRequests    = 200
	maxRenderBytes = 512 << 10
)

type config struct {
	Limits struct {
		Timeout     string `json:"timeout"`
		Memory      string `json:"memory"`
		OutputBytes int64  `json:"outputBytes"`
		Objects     int    `json:"objects"`
		RepoBytes   int64  `json:"repoBytes"`
		RepoFiles   int    `json:"repoFiles"`
	} `json:"limits"`
	MaxRequests            int    `json:"maxRequests"`
	MaxRenderBytes         int    `json:"maxRenderBytes"`
	RerenderOnConfigChange bool   `json:"rerenderOnConfigChange"`
	SandboxSocket          string `json:"sandboxSocket"`
	RecheckIntervalMinutes int    `json:"recheckIntervalMinutes"`
	Proposals              struct {
		ExpirySeconds int `json:"expirySeconds"`
	} `json:"proposals"`
	HostKinds map[string]string `json:"hostKinds"`
}

func defaultConfig() *config {
	var c config
	c.Limits.Timeout = "60s"
	c.Limits.Memory = "512Mi"
	c.Limits.OutputBytes = 10 << 20
	c.Limits.Objects = 5000
	c.Limits.RepoBytes = 256 << 20
	c.Limits.RepoFiles = 50000
	c.MaxRequests = maxRequests
	c.MaxRenderBytes = maxRenderBytes
	c.RerenderOnConfigChange = true
	c.SandboxSocket = "/run/render/sock"
	c.RecheckIntervalMinutes = 15
	return &c
}

type settings struct {
	Render          renderstep.Settings
	SandboxSocket   string
	RecheckInterval time.Duration
	HostKinds       githost.Kinds
}

func bad(key, format string, args ...any) error {
	return fmt.Errorf("config key %s: %s", key, fmt.Sprintf(format, args...))
}

func loadSettings(path string) (*settings, error) {
	data, err := os.ReadFile(filepath.Clean(path))
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c := defaultConfig()
	if err := yaml.UnmarshalStrict(data, c); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return c.resolve()
}

func (c *config) resolve() (*settings, error) {
	timeout, err := time.ParseDuration(c.Limits.Timeout)
	if err != nil {
		return nil, bad("limits.timeout", "%q is not a duration such as 60s", c.Limits.Timeout)
	}
	memory, err := resource.ParseQuantity(c.Limits.Memory)
	if err != nil {
		return nil, bad("limits.memory", "%q is not a quantity such as 512Mi", c.Limits.Memory)
	}
	limits := sandbox.Limits{Timeout: timeout, MemoryBytes: memory.Value(), OutputBytes: c.Limits.OutputBytes, Objects: c.Limits.Objects}
	if err := limits.Validate(); err != nil {
		return nil, bad("limits", "%v", err)
	}
	switch {
	case c.Limits.RepoBytes < 1:
		return nil, bad("limits.repoBytes", "must be at least 1, got %d", c.Limits.RepoBytes)
	case c.Limits.RepoFiles < 1:
		return nil, bad("limits.repoFiles", "must be at least 1, got %d", c.Limits.RepoFiles)
	case c.MaxRequests < 1 || c.MaxRequests > maxRequests:
		return nil, bad("maxRequests", "must be 1-%d, got %d", maxRequests, c.MaxRequests)
	case c.MaxRenderBytes < 1 || c.MaxRenderBytes > maxRenderBytes:
		return nil, bad("maxRenderBytes", "must be 1-%d, got %d", maxRenderBytes, c.MaxRenderBytes)
	case c.SandboxSocket == "":
		return nil, bad("sandboxSocket", "must not be empty")
	case c.RecheckIntervalMinutes < 1 || c.RecheckIntervalMinutes > 60:
		return nil, bad("recheckIntervalMinutes", "must be 1-60, got %d", c.RecheckIntervalMinutes)
	case c.Proposals.ExpirySeconds < 0:
		return nil, bad("proposals.expirySeconds", "must not be negative, got %d", c.Proposals.ExpirySeconds)
	}
	kinds, err := githost.NewKinds(c.HostKinds)
	if err != nil {
		return nil, bad("hostKinds", "%v", err)
	}
	return &settings{
		HostKinds:       kinds,
		SandboxSocket:   c.SandboxSocket,
		RecheckInterval: time.Duration(c.RecheckIntervalMinutes) * time.Minute,
		Render: renderstep.Settings{
			Limits: limits, RepoBytes: c.Limits.RepoBytes, RepoFiles: c.Limits.RepoFiles,
			Status:                 preview.Limits{Requests: c.MaxRequests, Bytes: c.MaxRenderBytes},
			RerenderOnConfigChange: c.RerenderOnConfigChange,
			Expiry:                 time.Duration(c.Proposals.ExpirySeconds) * time.Second,
		},
	}, nil
}
