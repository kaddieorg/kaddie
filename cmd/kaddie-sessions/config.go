package main

import (
	"fmt"
	"os"
	"time"

	"k8s.io/client-go/tools/leaderelection"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/sessions/server"
)

type webhooksSection struct {
	Enabled            bool     `json:"enabled"`
	Port               int      `json:"port"`
	RateLimitPerMinute int      `json:"rateLimitPerMinute"`
	Secrets            []string `json:"secrets"`
}

type triggersSection struct {
	CELCostLimit           int    `json:"celCostLimit"`
	CELTimeout             string `json:"celTimeout"`
	Resync                 string `json:"resync"`
	StatusMinInterval      string `json:"statusMinInterval"`
	MaxInstancesPerTrigger int    `json:"maxInstancesPerTrigger"`
	ProposalOutcome        struct {
		Enabled bool `json:"enabled"`
	} `json:"proposalOutcome"`
}

type config struct {
	API struct {
		Port         int    `json:"port"`
		ClaimMaxWait string `json:"claimMaxWait"`
		Follow       struct {
			MaxStreamsPerUser int    `json:"maxStreamsPerUser"`
			MaxStreams        int    `json:"maxStreams"`
			BufferRecords     int    `json:"bufferRecords"`
			Keepalive         string `json:"keepalive"`
		} `json:"follow"`
		List struct {
			MaxPageSize                int `json:"maxPageSize"`
			MaxAccessReviewsPerRequest int `json:"maxAccessReviewsPerRequest"`
		} `json:"list"`
		DedupeWindow string `json:"dedupeWindow"`
	} `json:"api"`
	Caches struct {
		TokenReviewTTL  string `json:"tokenReviewTTL"`
		AccessReviewTTL string `json:"accessReviewTTL"`
	} `json:"caches"`
	LeaderElection struct {
		LeaseDuration string `json:"leaseDuration"`
		RenewDeadline string `json:"renewDeadline"`
		RetryPeriod   string `json:"retryPeriod"`
	} `json:"leaderElection"`
	Store struct {
		Driver string `json:"driver"`
		Socket string `json:"socket"`
	} `json:"store"`
	RetentionDays *int `json:"retentionDays"`
	Budgets       struct {
		Run struct {
			MaxAttempts  int `json:"maxAttempts"`
			LeaseSeconds int `json:"leaseSeconds"`
		} `json:"run"`
		Global struct {
			MaxConcurrentRuns int `json:"maxConcurrentRuns"`
			Triggered         struct {
				MaxRunsPerDay int `json:"maxRunsPerDay"`
			} `json:"triggered"`
		} `json:"global"`
	} `json:"budgets"`
	Quotas struct {
		Human struct {
			StartsPerHour int `json:"startsPerHour"`
		} `json:"human"`
	} `json:"quotas"`
	Webhooks  webhooksSection `json:"webhooks"`
	Proposals struct {
		ExpirySeconds int `json:"expirySeconds"`
	} `json:"proposals"`
	ProposalRetention struct {
		Interval  string `json:"interval"`
		Retention string `json:"retention"`
	} `json:"proposalRetention"`
	Triggers triggersSection `json:"triggers"`
}

func defaultConfig() *config {
	var c config
	c.API.Port = 8443
	c.API.ClaimMaxWait = "30s"
	c.API.DedupeWindow = "10m"
	c.API.Follow.MaxStreamsPerUser = 20
	c.API.Follow.MaxStreams = 1000
	c.API.Follow.BufferRecords = 1000
	c.API.Follow.Keepalive = "15s"
	c.API.List.MaxPageSize = 200
	c.API.List.MaxAccessReviewsPerRequest = 200
	c.Caches.TokenReviewTTL = "60s"
	c.Caches.AccessReviewTTL = "60s"
	c.LeaderElection.LeaseDuration = "15s"
	c.LeaderElection.RenewDeadline = "10s"
	c.LeaderElection.RetryPeriod = "2s"
	c.Store.Driver = "filesystem"
	c.Store.Socket = "/var/run/kaddie/store/store.sock"
	c.ProposalRetention.Interval = "15m"
	c.ProposalRetention.Retention = "720h"
	c.Budgets.Run.MaxAttempts = 3
	c.Budgets.Run.LeaseSeconds = 60
	c.Budgets.Global.MaxConcurrentRuns = 10
	c.Budgets.Global.Triggered.MaxRunsPerDay = 200
	c.Quotas.Human.StartsPerHour = 20
	c.Webhooks.Port = 9443
	c.Webhooks.RateLimitPerMinute = 60
	c.Triggers.CELCostLimit = 1_000_000
	c.Triggers.CELTimeout = "100ms"
	c.Triggers.Resync = "60s"
	c.Triggers.StatusMinInterval = "10s"
	c.Triggers.MaxInstancesPerTrigger = 10000
	c.Triggers.ProposalOutcome.Enabled = true
	return &c
}

type settings struct {
	APIPort, WebhookPort                                        int
	ClaimMaxWait, DedupeWindow, TokenReviewTTL, AccessReviewTTL time.Duration

	LeaseDuration, RenewDeadline, RetryPeriod time.Duration

	StoreSocket string

	MaxAttempts, LeaseSeconds, MaxConcurrentRuns, MaxTriggerRunsPerDay, StartsPerHour int

	RetentionDays                                        int
	RetentionInterval, ProposalRetention, ProposalExpiry time.Duration

	Read server.ReadConfig

	Triggers server.TriggersConfig
}

type configError struct{ key, problem string }

func (e *configError) Error() string { return fmt.Sprintf("config key %s: %s", e.key, e.problem) }

func bad(key, format string, args ...any) error {
	return &configError{key: key, problem: fmt.Sprintf(format, args...)}
}

func loadSettings(path string) (*settings, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the path is the --config flag, set by the operator.
	if err != nil {
		return nil, fmt.Errorf("config: %w", err)
	}
	c := defaultConfig()
	if err := yaml.UnmarshalStrict(data, c); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return c.resolve()
}

type durationKey struct {
	key string
	val string
	out *time.Duration
}

func (c *config) resolve() (*settings, error) {
	var s settings
	for _, d := range []durationKey{
		{"api.claimMaxWait", c.API.ClaimMaxWait, &s.ClaimMaxWait},
		{"api.dedupeWindow", c.API.DedupeWindow, &s.DedupeWindow},
		{"api.follow.keepalive", c.API.Follow.Keepalive, &s.Read.Keepalive},
		{"caches.tokenReviewTTL", c.Caches.TokenReviewTTL, &s.TokenReviewTTL},
		{"caches.accessReviewTTL", c.Caches.AccessReviewTTL, &s.AccessReviewTTL},
		{"proposalRetention.interval", c.ProposalRetention.Interval, &s.RetentionInterval},
		{"proposalRetention.retention", c.ProposalRetention.Retention, &s.ProposalRetention},
		{"triggers.celTimeout", c.Triggers.CELTimeout, &s.Triggers.CELTimeout},
		{"triggers.resync", c.Triggers.Resync, &s.Triggers.Resync},
		{"triggers.statusMinInterval", c.Triggers.StatusMinInterval, &s.Triggers.StatusMinInterval},
		{"leaderElection.leaseDuration", c.LeaderElection.LeaseDuration, &s.LeaseDuration},
		{"leaderElection.renewDeadline", c.LeaderElection.RenewDeadline, &s.RenewDeadline},
		{"leaderElection.retryPeriod", c.LeaderElection.RetryPeriod, &s.RetryPeriod},
	} {
		v, err := time.ParseDuration(d.val)
		if err != nil {
			return nil, bad(d.key, "%q is not a duration such as 30s", d.val)
		}
		if v <= 0 {
			return nil, bad(d.key, "must be positive, got %s", d.val)
		}
		*d.out = v
	}

	switch {
	case c.API.Port < 1 || c.API.Port > 65535:
		return nil, bad("api.port", "must be 1-65535, got %d", c.API.Port)
	case c.Store.Socket == "":
		return nil, bad("store.socket", "must not be empty")
	case c.Budgets.Run.LeaseSeconds < 30:
		return nil, bad("budgets.run.leaseSeconds", "must be at least 30 because the agent heartbeats at least every 20 s, got %d", c.Budgets.Run.LeaseSeconds)
	case c.Budgets.Run.MaxAttempts < 1:
		return nil, bad("budgets.run.maxAttempts", "must be at least 1, got %d", c.Budgets.Run.MaxAttempts)
	case c.Budgets.Global.MaxConcurrentRuns < 1:
		return nil, bad("budgets.global.maxConcurrentRuns", "must be at least 1, got %d", c.Budgets.Global.MaxConcurrentRuns)
	case c.Proposals.ExpirySeconds < 0:
		return nil, bad("proposals.expirySeconds", "must not be negative, got %d", c.Proposals.ExpirySeconds)
	case c.Budgets.Global.Triggered.MaxRunsPerDay < 0:
		return nil, bad("budgets.global.triggered.maxRunsPerDay", "must not be negative, got %d", c.Budgets.Global.Triggered.MaxRunsPerDay)
	}
	switch {
	case c.Triggers.CELCostLimit < 1:
		return nil, bad("triggers.celCostLimit", "must be at least 1, got %d", c.Triggers.CELCostLimit)
	case s.Triggers.Resync > time.Minute:
		return nil, bad("triggers.resync", "must be at most 1m because harness 7.3 evaluates at least every minute, got %s", c.Triggers.Resync)
	case c.Triggers.MaxInstancesPerTrigger < 1:
		return nil, bad("triggers.maxInstancesPerTrigger", "must be at least 1, got %d", c.Triggers.MaxInstancesPerTrigger)
	case c.Webhooks.Port < 1 || c.Webhooks.Port > 65535:
		return nil, bad("webhooks.port", "must be 1-65535, got %d", c.Webhooks.Port)
	case c.Webhooks.RateLimitPerMinute < 1:
		return nil, bad("webhooks.rateLimitPerMinute", "must be at least 1, got %d", c.Webhooks.RateLimitPerMinute)
	}
	for _, name := range c.Webhooks.Secrets {
		if name == "" {
			return nil, bad("webhooks.secrets", "must not contain an empty name")
		}
	}
	s.Triggers.CELCostLimit = uint64(c.Triggers.CELCostLimit)
	s.Triggers.MaxInstancesPerTrigger = c.Triggers.MaxInstancesPerTrigger
	s.Triggers.ProposalOutcomeEnabled = c.Triggers.ProposalOutcome.Enabled
	s.Triggers.WebhooksEnabled, s.Triggers.WebhookSecrets = c.Webhooks.Enabled, c.Webhooks.Secrets
	s.Triggers.WebhookRateLimitPerMinute = c.Webhooks.RateLimitPerMinute
	s.WebhookPort = c.Webhooks.Port
	if c.Webhooks.Enabled && (c.Webhooks.Port == c.API.Port || c.Webhooks.Port == probePort) {
		return nil, bad("webhooks.port", "%d is taken by the API or the probes: the webhook listener needs a port of its own", c.Webhooks.Port)
	}
	if c.RetentionDays != nil {
		if d := *c.RetentionDays; d < 1 || d > 3650 {
			return nil, bad("retentionDays", "must be 1-3650 when set, got %d", d)
		}
		s.RetentionDays = *c.RetentionDays
	}
	if s.RenewDeadline >= s.LeaseDuration {
		return nil, bad("leaderElection.renewDeadline", "%s must be less than leaseDuration %s", s.RenewDeadline, s.LeaseDuration)
	}
	if time.Duration(leaderelection.JitterFactor*float64(s.RetryPeriod)) >= s.RenewDeadline {
		return nil, bad("leaderElection.retryPeriod", "%s x %g must be less than renewDeadline %s", s.RetryPeriod, leaderelection.JitterFactor, s.RenewDeadline)
	}

	s.ProposalExpiry = time.Duration(c.Proposals.ExpirySeconds) * time.Second
	s.APIPort = c.API.Port
	s.StoreSocket = c.Store.Socket
	s.MaxAttempts, s.LeaseSeconds = c.Budgets.Run.MaxAttempts, c.Budgets.Run.LeaseSeconds
	s.MaxConcurrentRuns = c.Budgets.Global.MaxConcurrentRuns
	s.MaxTriggerRunsPerDay = c.Budgets.Global.Triggered.MaxRunsPerDay
	if n := c.Quotas.Human.StartsPerHour; n < 0 {
		return nil, bad("quotas.human.startsPerHour", "must not be negative, got %d", n)
	}
	s.StartsPerHour = c.Quotas.Human.StartsPerHour
	for _, n := range []struct {
		key string
		val int
		dst *int
	}{
		{"api.follow.maxStreamsPerUser", c.API.Follow.MaxStreamsPerUser, &s.Read.MaxStreamsPerUser},
		{"api.follow.maxStreams", c.API.Follow.MaxStreams, &s.Read.MaxStreams},
		{"api.follow.bufferRecords", c.API.Follow.BufferRecords, &s.Read.BufferRecords},
		{"api.list.maxPageSize", c.API.List.MaxPageSize, &s.Read.MaxPageSize},
		{"api.list.maxAccessReviewsPerRequest", c.API.List.MaxAccessReviewsPerRequest, &s.Read.MaxAccessReviews},
	} {
		if n.val < 0 {
			return nil, bad(n.key, "must not be negative, got %d", n.val)
		}
		*n.dst = n.val
	}
	return &s, nil
}
