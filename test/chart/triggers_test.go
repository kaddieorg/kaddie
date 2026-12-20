package chart

import (
	"testing"

	"sigs.k8s.io/yaml"
)

// T8.3: the chart renders no SRETrigger, whatever the values. kaddie-sessions
// creates proposal-outcome itself when it becomes leader, because a fresh
// helm install maps every object before it creates the CRDs, which are
// templates, so a rendered SRETrigger fails with "no matches for kind".
func TestHT18_TheChartRendersNoSRETrigger(t *testing.T) {
	for name, args := range map[string][]string{
		"defaults":          nil,
		"enabled":           {"--set", "sessions.triggers.proposalOutcome.enabled=true"},
		"disabled":          {"--set", "sessions.triggers.proposalOutcome.enabled=false"},
		"sessions disabled": {"--set", "sessions.enabled=false"},
		"webhooks":          {"--set", "sessions.webhooks.enabled=true"},
	} {
		gitopsModes(t, func(t *testing.T, _ bool, gargs []string) {
			if n := len(ofKind(render(t, chartDir, append(gargs, args...)...), "SRETrigger")); n != 0 {
				t.Errorf("%s: rendered %d SRETriggers, want none", name, n)
			}
		})
	}
}

// The value reaches kaddie-sessions as configuration.
func TestHT18_ProposalOutcomeValueIsInTheSessionsConfig(t *testing.T) {
	for _, enabled := range []string{"true", "false"} {
		cm := find(render(t, chartDir, "--set", "sessions.triggers.proposalOutcome.enabled="+enabled), "ConfigMap", "kaddie-sessions")
		if cm == nil {
			t.Fatal("no kaddie-sessions ConfigMap")
		}
		var cfg struct {
			Triggers struct {
				ProposalOutcome struct {
					Enabled bool `json:"enabled"`
				} `json:"proposalOutcome"`
			} `json:"triggers"`
		}
		if err := yaml.Unmarshal([]byte(cm.Object["data"].(map[string]any)["config.yaml"].(string)), &cfg); err != nil {
			t.Fatal(err)
		}
		if got := cfg.Triggers.ProposalOutcome.Enabled; got != (enabled == "true") {
			t.Errorf("enabled=%s: config triggers.proposalOutcome.enabled = %v", enabled, got)
		}
	}
	if _, err := helmTemplate(chartDir, "--set", "sessions.triggers.proposalOutcome.enabled=maybe"); err == nil {
		t.Error("a non-boolean proposalOutcome.enabled was accepted")
	}
}
