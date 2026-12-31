package metrics

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/hack/dashboards/gen"
	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

// RuleFile is the Prometheus rule file format.
type RuleFile struct {
	Groups []struct {
		Name  string `json:"name"`
		Rules []struct {
			Alert       string            `json:"alert"`
			Expr        string            `json:"expr"`
			For         string            `json:"for"`
			Labels      map[string]string `json:"labels"`
			Annotations map[string]string `json:"annotations"`
		} `json:"rules"`
	} `json:"groups"`
}

func TestDashboards_TheCommittedFilesAreWhatTheGeneratorWrites(t *testing.T) {
	dir := filepath.Join(testutil.RepoRoot(), "deploy", "dashboards")
	for _, d := range gen.All() {
		want, err := gen.JSON(d)
		if err != nil {
			t.Fatal(err)
		}
		got, err := os.ReadFile(filepath.Join(dir, d.File))
		if err != nil {
			t.Fatalf("%s: %v (run `go run ./hack/dashboards`)", d.File, err)
		}
		if !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), want) {
			t.Errorf("deploy/dashboards/%s differs from the generator's output: run `go run ./hack/dashboards`", d.File)
		}
	}
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != len(gen.All()) {
		t.Errorf("deploy/dashboards holds %d files, the generator writes %d", len(files), len(gen.All()))
	}
}

func TestDashboards_EveryPanelQueriesOnlyV1Metrics(t *testing.T) {
	dir := filepath.Join(testutil.RepoRoot(), "deploy", "dashboards")
	files, _ := filepath.Glob(filepath.Join(dir, "*.json"))
	if len(files) == 0 {
		t.Fatal("no dashboards")
	}
	used := map[string]bool{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var doc struct {
			Panels []struct {
				Title   string `json:"title"`
				Targets []struct {
					Expr string `json:"expr"`
				} `json:"targets"`
			} `json:"panels"`
		}
		if err := json.Unmarshal(raw, &doc); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		for _, p := range doc.Panels {
			if len(p.Targets) == 0 {
				t.Errorf("%s: panel %q has no query", filepath.Base(f), p.Title)
			}
			for _, tg := range p.Targets {
				names, err := Check(tg.Expr)
				if err != nil {
					t.Errorf("%s: panel %q: %v", filepath.Base(f), p.Title, err)
				}
				for _, n := range names {
					used[Samples()[n]] = true
				}
			}
		}
	}
	// Every metric an operator watches has a panel. Gauges and counters that
	// only back detections or are plumbing stay off the list.
	for _, name := range []string{
		"kaddie_control_mode", "kaddie_sessions_sessions_total", "kaddie_sessions_runs_total",
		"kaddie_agent_proposals_total", "kaddie_agent_proposals_high_risk_total", "kaddie_agent_reads_forbidden_total",
		"kaddie_tools_redaction_failures_total", "kaddie_sessions_integrity_failures_total",
		"kaddie_sessions_auth_total", "kaddie_ui_executions_total", "kaddie_ui_execution_hash_mismatch_total",
		"kaddie_sessions_trigger_evaluations_total", "kaddie_sessions_trigger_fired_total",
		"kaddie_sessions_trigger_suppressed_total", "kaddie_sessions_trigger_instances",
		"kaddie_sessions_trigger_invalid", "kaddie_sessions_triggers_paused", "kaddie_sessions_webhook_requests_total",
		"kaddie_tools_source_up", "kaddie_tools_tool_available", "kaddie_tools_rejected_total",
		"kaddie_tools_results_truncated_total", "kaddie_tools_definition_changed_total",
		"kaddie_tools_mcp_server_requests_refused_total", "kaddie_tools_config_reload_failed",
		"kaddie_agent_git_proposals_total", "kaddie_agent_repo_reads_total", "kaddie_ui_git_approvals_total",
		"kaddie_git_adapter_renders_total", "kaddie_git_adapter_render_duration_seconds", "kaddie_git_adapter_sandbox_limit_total",
		"kaddie_git_adapter_requests_per_render", "kaddie_git_adapter_prs_total", "kaddie_git_adapter_prs_open",
		"kaddie_git_adapter_push_failures_total", "kaddie_git_adapter_risk_findings_total", "kaddie_git_adapter_check_duration_seconds",
	} {
		if !used[name] {
			t.Errorf("no dashboard panel shows %s", name)
		}
	}
}

func TestDetections_EveryPrometheusRuleParsesAndQueriesOnlyV1Metrics(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(testutil.RepoRoot(), "deploy", "detections", "prometheus", "kaddie-rules.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var f RuleFile
	if err := yaml.UnmarshalStrict(raw, &f); err != nil {
		t.Fatal(err)
	}
	n := 0
	for _, g := range f.Groups {
		for _, r := range g.Rules {
			n++
			if _, err := Check(r.Expr); err != nil {
				t.Errorf("%s: %v", r.Alert, err)
			}
			if strings.Contains(r.Expr, "avg_over_time") {
				t.Errorf("%s: avg_over_time skips the hours before a series existed, so a problem that starts with its series never exceeds it: use sum_over_time over the whole window", r.Alert)
			}
			if r.Labels["spec"] == "" || r.Labels["severity"] == "" || r.Annotations["summary"] == "" {
				t.Errorf("%s: needs the labels spec and severity and a summary", r.Alert)
			}
		}
	}
	if n == 0 {
		t.Fatal("no rules")
	}
}

func TestCheck_RejectsWhatTheDashboardsAndRulesMustNeverDo(t *testing.T) {
	for name, expr := range map[string]string{
		"syntax error":                 `sum(rate(kaddie_ui_auth_total[5m])`,
		"a metric outside the v1 set":  `kaddie_sessions_forwarded_total > 0`,
		"a metric that doesn't exist":  `rate(kaddie_made_up_total[5m])`,
		"a label the metric lacks":     `kaddie_ui_auth_total{user="alice"}`,
		"grouping by a label it lacks": `sum by (user) (rate(kaddie_ui_auth_total[5m]))`,
		"a bucket grouped by session":  `sum by (le, session) (rate(kaddie_sessions_claim_wait_seconds_bucket[5m]))`,
	} {
		if _, err := Check(expr); err == nil {
			t.Errorf("%s: %s was accepted", name, expr)
		}
	}
	for name, expr := range map[string]string{
		"a histogram quantile": `histogram_quantile(0.95, sum by (le, op) (rate(kaddie_sessions_store_latency_seconds_bucket[5m])))`,
		"a subquery":           `avg_over_time(sum(increase(kaddie_ui_high_risk_total[1h]))[7d:1h])`,
		"a label that exists":  `kaddie_sessions_auth_total{method="trigger", outcome="Rejected"}`,
	} {
		if _, err := Check(expr); err != nil {
			t.Errorf("%s: %v", name, err)
		}
	}
}
