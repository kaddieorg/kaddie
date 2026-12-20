package main

import (
	"bytes"
	"maps"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"
)

func chartConfig(t *testing.T) map[string]any {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "charts", "kaddie", "values.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var values struct {
		Proposals map[string]any `json:"proposals"`
		Sessions  map[string]any `json:"sessions"`
	}
	if err := yaml.Unmarshal(raw, &values); err != nil {
		t.Fatal(err)
	}
	s := values.Sessions
	store := s["store"].(map[string]any)
	webhooks := s["webhooks"].(map[string]any)
	// proposalOutcome is a chart value, which the chart keeps out of the config.
	triggers := maps.Clone(s["triggers"].(map[string]any))
	delete(triggers, "proposalOutcome")
	return map[string]any{
		"api": s["api"], "caches": s["caches"], "leaderElection": s["leaderElection"],
		"store":         map[string]any{"driver": store["driver"], "socket": store["socket"]},
		"retentionDays": s["retentionDays"], "budgets": s["budgets"], "quotas": s["quotas"],
		"webhooks": map[string]any{
			"enabled": webhooks["enabled"], "port": webhooks["port"],
			"rateLimitPerMinute": webhooks["rateLimitPerMinute"], "secrets": webhooks["secrets"],
		},
		"proposals":         map[string]any{"expirySeconds": values.Proposals["expirySeconds"]},
		"proposalRetention": s["proposalRetention"], "triggers": triggers,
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
	if st.APIPort != 8443 || st.LeaseSeconds != 60 || st.MaxAttempts != 3 || st.RetentionDays != 0 || st.MaxTriggerRunsPerDay != 200 || st.StartsPerHour != 20 || st.Read.Keepalive != 15*time.Second || st.Read.MaxStreamsPerUser != 20 || st.Read.MaxAccessReviews != 200 {
		t.Fatalf("settings = %+v", st)
	}
	if st.RetentionInterval != 15*time.Minute || st.ProposalRetention != 720*time.Hour || st.ProposalExpiry != 0 {
		t.Fatalf("retention settings = %v %v %v", st.RetentionInterval, st.ProposalRetention, st.ProposalExpiry)
	}
	if st.LeaseDuration.String() != "15s" || st.RenewDeadline.String() != "10s" || st.RetryPeriod.String() != "2s" || st.ClaimMaxWait.String() != "30s" {
		t.Fatalf("durations = %+v", st)
	}
}

func TestConfig_EmptyFileTakesTheSpecDefaults(t *testing.T) {
	p := filepath.Join(t.TempDir(), "c.yaml")
	if err := os.WriteFile(p, []byte("{}"), 0o600); err != nil {
		t.Fatal(err)
	}
	got, err := loadSettings(p)
	if err != nil {
		t.Fatal(err)
	}
	want, err := loadSettings(writeConfig(t, chartConfig(t)))
	if err != nil {
		t.Fatal(err)
	}
	want.Triggers.WebhookSecrets = nil
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("empty file resolves to %+v, want the chart defaults %+v", *got, *want)
	}
}

func TestConfig_EachOutOfRangeValueExitsNonZeroNamingTheKey(t *testing.T) {
	for _, tc := range []struct {
		name  string
		key   string
		value any
	}{
		{"lease below 30 s", "budgets.run.leaseSeconds", 29},
		{"lease zero", "budgets.run.leaseSeconds", 0},
		{"retention zero", "retentionDays", 0},
		{"retention negative", "retentionDays", -1},
		{"retention over 3650", "retentionDays", 3651},
		{"renew equals lease", "leaderElection.renewDeadline", "15s"},
		{"renew above lease", "leaderElection.renewDeadline", "20s"},
		{"retry x 1.2 equals renew", "leaderElection.retryPeriod", "8.333333334s"},
		{"retry above renew", "leaderElection.retryPeriod", "11s"},
		{"bad duration", "caches.tokenReviewTTL", "soon"},
		{"zero duration", "api.dedupeWindow", "0s"},
		{"port out of range", "api.port", 70000},
		{"no store socket", "store.socket", ""},
		{"no attempts", "budgets.run.maxAttempts", 0},
		{"no concurrency", "budgets.global.maxConcurrentRuns", 0},
		{"bad retention interval", "proposalRetention.interval", "0s"},
		{"bad proposal retention", "proposalRetention.retention", "forever"},
		{"negative expiry", "proposals.expirySeconds", -1},
		{"no CEL cost limit", "triggers.celCostLimit", 0},
		{"bad CEL timeout", "triggers.celTimeout", "fast"},
		{"resync over a minute", "triggers.resync", "2m"},
		{"zero status interval", "triggers.statusMinInterval", "0s"},
		{"no instance cap", "triggers.maxInstancesPerTrigger", 0},
		{"webhook port out of range", "webhooks.port", 0},
		{"no webhook rate limit", "webhooks.rateLimitPerMinute", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := chartConfig(t)
			set(cfg, tc.key, tc.value)
			var stderr bytes.Buffer
			code := run([]string{"--config", writeConfig(t, cfg)}, &stderr)
			if code == 0 {
				t.Fatal("exit code 0")
			}
			if !strings.Contains(stderr.String(), tc.key) {
				t.Fatalf("stderr does not name %s: %q", tc.key, stderr.String())
			}
		})
	}
}

func TestConfig_BoundaryValuesAreAccepted(t *testing.T) {
	for name, edit := range map[string]func(map[string]any){
		"lease 30":        func(c map[string]any) { set(c, "budgets.run.leaseSeconds", 30) },
		"retention 1":     func(c map[string]any) { set(c, "retentionDays", 1) },
		"retention 3650":  func(c map[string]any) { set(c, "retentionDays", 3650) },
		"retention unset": func(c map[string]any) { set(c, "retentionDays", nil) },
		"retry 8.3s":      func(c map[string]any) { set(c, "leaderElection.retryPeriod", "8.3s") },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := chartConfig(t)
			edit(cfg)
			if _, err := loadSettings(writeConfig(t, cfg)); err != nil {
				t.Fatal(err)
			}
		})
	}
}

func TestConfig_UnknownKeysAreRefusedAndNamed(t *testing.T) {
	for name, edit := range map[string]func(map[string]any){
		"top level":   func(c map[string]any) { c["bogusKey"] = 1 },
		"nested":      func(c map[string]any) { set(c, "budgets.run.bogusLimit", 1) },
		"in webhooks": func(c map[string]any) { c["webhooks"].(map[string]any)["bogusHook"] = true },
		"in triggers": func(c map[string]any) { c["triggers"].(map[string]any)["bogusTrigger"] = true },
	} {
		t.Run(name, func(t *testing.T) {
			cfg := chartConfig(t)
			edit(cfg)
			var stderr bytes.Buffer
			if code := run([]string{"--config", writeConfig(t, cfg)}, &stderr); code == 0 || !strings.Contains(stderr.String(), "bogus") {
				t.Fatalf("code %d stderr %q", code, stderr.String())
			}
		})
	}
}

func TestRun_MissingConfigAndBadFlagsExitNonZero(t *testing.T) {
	var stderr bytes.Buffer
	if code := run([]string{"--config", filepath.Join(t.TempDir(), "absent.yaml")}, &stderr); code == 0 {
		t.Fatal("a missing config file must fail")
	}
	if code := run([]string{"--no-such-flag"}, &stderr); code == 0 {
		t.Fatal("an unknown flag must fail")
	}
}

func TestRun_ValidConfigOutsideAClusterFailsToStartWithoutPanicking(t *testing.T) {
	t.Setenv("KUBERNETES_SERVICE_HOST", "")
	var stderr bytes.Buffer
	code := run([]string{"--config", writeConfig(t, chartConfig(t))}, &stderr)
	if code != 1 || !strings.Contains(stderr.String(), "in-cluster") {
		t.Fatalf("code %d stderr %q", code, stderr.String())
	}
}

func TestConfig_EnabledWebhooksNeedAPortOfTheirOwn(t *testing.T) {
	for name, port := range map[string]int{"the API port": 8443, "the probe port": 9090} {
		cfg := chartConfig(t)
		set(cfg, "webhooks.enabled", true)
		set(cfg, "webhooks.port", port)
		if _, err := loadSettings(writeConfig(t, cfg)); err == nil || !strings.Contains(err.Error(), "webhooks.port") {
			t.Errorf("webhooks on %s: error %v, want one naming webhooks.port", name, err)
		}
	}
	cfg := chartConfig(t)
	set(cfg, "webhooks.enabled", true)
	st, err := loadSettings(writeConfig(t, cfg))
	if err != nil || st.WebhookPort != 9443 || st.Triggers.WebhookRateLimitPerMinute != 60 {
		t.Errorf("default port: %+v, %v", st, err)
	}
}
