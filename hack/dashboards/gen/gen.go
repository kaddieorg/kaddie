// Package gen builds the Grafana dashboards in deploy/dashboards from the
// panel tables below, so no dashboard is edited by hand. Regenerate with
// `go run ./hack/dashboards`; test/metrics fails when the files drift and when
// a panel queries a metric outside the v1 table.
package gen

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Panel is one chart. A Stat panel shows the latest value of one series per
// legend entry; the rest are time series.
type Panel struct {
	Title       string
	Description string
	Unit        string
	Stat        bool
	Targets     []Target
}

type Target struct {
	Expr   string
	Legend string
}

// Dashboard is one file in deploy/dashboards.
type Dashboard struct {
	File   string
	UID    string
	Title  string
	Panels []Panel
}

func p(title, unit string, targets ...Target) Panel {
	return Panel{Title: title, Unit: unit, Targets: targets}
}

func t(expr, legend string) Target { return Target{Expr: expr, Legend: legend} }

func stat(title string, targets ...Target) Panel {
	return Panel{Title: title, Stat: true, Targets: targets}
}

func p95(metric, by string) string {
	return fmt.Sprintf("histogram_quantile(0.95, sum by (le, %s) (rate(%s_bucket[5m])))", by, metric)
}

func p95All(metric string) string {
	return fmt.Sprintf("histogram_quantile(0.95, sum by (le) (rate(%s_bucket[5m])))", metric)
}

// All is every dashboard.
func All() []Dashboard {
	return []Dashboard{overview(), agentAndTools(), sessions(), ui(), gitAdapter()}
}

func overview() Dashboard {
	return Dashboard{
		File: "kaddie-overview.json", UID: "kaddie-overview", Title: "Kaddie / Overview",
		Panels: []Panel{
			stat("Control mode (every component)", t("kaddie_control_mode == 1", "{{mode}} {{job}}")),
			p("Sessions started", "ops", t("sum by (source, outcome) (rate(kaddie_sessions_sessions_total[5m]))", "{{source}} {{outcome}}")),
			p("Runs ended", "ops", t("sum by (outcome, reason) (rate(kaddie_sessions_runs_total[5m]))", "{{outcome}} {{reason}}")),
			p("Runs active and queued", "short",
				t("sum(kaddie_sessions_runs_active)", "active"), t("sum(kaddie_sessions_queue_depth)", "queued")),
			p("Proposals the agent created", "ops",
				t(`sum(rate(kaddie_agent_proposals_total{outcome="Created"}[5m]))`, "created"),
				t(`sum(rate(kaddie_agent_proposals_total{outcome!="Created"}[5m]))`, "not created")),
			p("Proposal outcomes recorded by operators", "ops", t("sum by (type, outcome) (rate(kaddie_ui_executions_total[5m]))", "{{type}} {{outcome}}")),
			p("Proposals created flagged high risk", "ops", t("sum by (reason) (rate(kaddie_agent_proposals_high_risk_total[5m]))", "{{reason}}")),
			p("High-risk proposals seen by operators (D7)", "ops", t("sum by (type, reason) (rate(kaddie_ui_high_risk_total[5m]))", "{{type}} {{reason}}")),
		},
	}
}

func agentAndTools() Dashboard {
	return Dashboard{
		File: "kaddie-agent-and-tools.json", UID: "kaddie-agent-tools", Title: "Kaddie / Agent and tools",
		Panels: []Panel{
			p("Runs the agent ended", "ops", t("sum by (outcome) (rate(kaddie_agent_sessions_total[5m]))", "{{outcome}}")),
			p("LLM requests", "ops", t("sum by (outcome) (rate(kaddie_agent_llm_requests_total[5m]))", "{{outcome}}")),
			p("LLM tokens", "short", t("sum by (direction) (rate(kaddie_agent_llm_tokens_total[5m]))", "{{direction}}")),
			p("Tool calls", "ops", t("sum by (tool, outcome) (rate(kaddie_agent_tool_calls_total[5m]))", "{{tool}} {{outcome}}")),
			p("Proposal calls", "ops", t("sum by (outcome) (rate(kaddie_agent_proposals_total[5m]))", "{{outcome}}")),
			p("Proposals refused", "ops", t("sum by (reason) (rate(kaddie_agent_proposals_refused_total[5m]))", "{{reason}}")),
			p("Git proposal calls", "ops", t("sum by (outcome) (rate(kaddie_agent_git_proposals_total[5m]))", "{{outcome}}")),
			p("Repository reads", "ops", t("sum by (outcome) (rate(kaddie_agent_repo_reads_total[5m]))", "{{outcome}}")),
			p("kaddie-tools calls", "ops", t("sum by (tool, outcome) (rate(kaddie_tools_calls_total[5m]))", "{{tool}} {{outcome}}")),
			p("kaddie-tools rejections", "ops", t("sum by (reason) (rate(kaddie_tools_rejected_total[5m]))", "{{reason}}")),
			p("kaddie-tools call duration, p95", "s", t(p95("kaddie_tools_call_duration_seconds", "source"), "{{source}}")),
			p("Results truncated", "ops", t("sum by (tool) (rate(kaddie_tools_results_truncated_total[5m]))", "{{tool}}")),
			p("Redactions by class", "ops", t("sum by (class) (rate(kaddie_tools_redactions_total[5m]))", "{{class}}")),
			p("Redaction failures and dropped payloads (D9, HD8)", "ops",
				t("sum(rate(kaddie_tools_redaction_failures_total[5m]))", "failures"),
				t("sum(rate(kaddie_tools_payloads_dropped_total[5m]))", "dropped")),
			p("Forbidden reads by resource type (D8)", "ops", t("sum by (resource) (rate(kaddie_agent_reads_forbidden_total[5m]))", "{{resource}}")),
			p("Tool sources up (TD3)", "short", t("min by (source) (kaddie_tools_source_up)", "{{source}}")),
			p("Tools available (TD3)", "short", t("min by (source, tool) (kaddie_tools_tool_available)", "{{tool}}")),
			p("Refused destinations and source auth failures (HD4, TD2)", "ops",
				t(`sum by (source, reason) (rate(kaddie_tools_rejected_total{reason=~"Destination|SourceAuthFailed"}[5m]))`, "{{source}} {{reason}}")),
			p("MCP tool definitions changed (HD3)", "short", t("sum by (source, tool) (kaddie_tools_definition_changed_total)", "{{tool}}")),
			p("MCP server requests refused (TD1)", "ops", t("sum by (source, method) (rate(kaddie_tools_mcp_server_requests_refused_total[5m]))", "{{source}} {{method}}")),
			p("OAuth token requests", "ops", t("sum by (source, outcome) (rate(kaddie_tools_token_refresh_total[5m]))", "{{source}} {{outcome}}")),
			p("Config reloads (TD5)", "short",
				t("max(kaddie_tools_config_reload_failed)", "last reload rejected"),
				t("sum by (outcome) (increase(kaddie_tools_config_reloads_total[1h]))", "{{outcome}} in the last hour")),
		},
	}
}

func sessions() Dashboard {
	return Dashboard{
		File: "kaddie-sessions.json", UID: "kaddie-sessions", Title: "Kaddie / Sessions",
		Panels: []Panel{
			p("Requests by auth method (HD1, HD5)", "ops", t("sum by (method, outcome) (rate(kaddie_sessions_auth_total[5m]))", "{{method}} {{outcome}}")),
			p("API errors by code", "ops", t("sum by (reason) (rate(kaddie_sessions_rejected_total[5m]))", "{{reason}}")),
			p("Visibility denials (HD6)", "ops", t("sum(rate(kaddie_sessions_visibility_denied_total[5m]))", "denied")),
			p("Integrity failures (HD2)", "short", t("sum(increase(kaddie_sessions_integrity_failures_total[1h]))", "last hour")),
			p("Store operations", "ops", t("sum by (op, outcome) (rate(kaddie_sessions_store_ops_total[5m]))", "{{op}} {{outcome}}")),
			p("Store latency, p95", "s", t(p95("kaddie_sessions_store_latency_seconds", "op"), "{{op}}")),
			p("Proposals retired", "short", t("sum by (reason) (increase(kaddie_sessions_retention_deleted_total[1h]))", "{{reason}}")),
			p("Time since the retention loop last ran (D6)", "s", t("time() - max(kaddie_sessions_retention_last_run_timestamp_seconds)", "age")),
			p("Leader and transitions (SS16.4)", "short",
				t("sum(kaddie_sessions_leader)", "leaders"), t("sum(increase(kaddie_sessions_leader_transitions_total[1h]))", "transitions in the last hour")),
			p("State rebuild after restart, p95", "s", t(p95All("kaddie_sessions_rebuild_seconds"), "p95")),
			p("Sessions not yet synced to the store", "short", t("sum(kaddie_sessions_unsynced_sessions)", "unsynced")),
			p("Open follow streams", "short", t("sum(kaddie_sessions_follow_streams)", "streams")),
			p("Claim wait, p95", "s", t(p95All("kaddie_sessions_claim_wait_seconds"), "p95")),
			p("Trigger evaluations", "ops", t("sum by (trigger, outcome) (rate(kaddie_sessions_trigger_evaluations_total[5m]))", "{{trigger}} {{outcome}}")),
			p("Trigger fires (HD7)", "ops", t("sum by (trigger, mode) (rate(kaddie_sessions_trigger_fired_total[5m]))", "{{trigger}} {{mode}}")),
			p("Trigger suppressions (HD7)", "ops", t("sum by (trigger, reason) (rate(kaddie_sessions_trigger_suppressed_total[5m]))", "{{trigger}} {{reason}}")),
			p("Firing trigger instances", "short", t(`sum by (trigger, mode) (kaddie_sessions_trigger_instances{firing="true"})`, "{{trigger}} {{mode}}")),
			p("Stored trigger instances", "short", t("sum by (trigger) (kaddie_sessions_trigger_instances)", "{{trigger}}")),
			p("Invalid triggers", "short", t("max by (trigger) (kaddie_sessions_trigger_invalid)", "{{trigger}}")),
			stat("Triggers paused (L5)", t("max(kaddie_sessions_triggers_paused)", "paused")),
			p("Webhook requests", "ops", t("sum by (path, outcome) (rate(kaddie_sessions_webhook_requests_total[5m]))", "{{path}} {{outcome}}")),
		},
	}
}

func ui() Dashboard {
	return Dashboard{
		File: "kaddie-ui.json", UID: "kaddie-ui", Title: "Kaddie / UI",
		Panels: []Panel{
			p("Requests by route", "ops", t("sum by (route, outcome) (rate(kaddie_ui_requests_total[5m]))", "{{route}} {{outcome}}")),
			p("Upstream latency, p95", "s", t(p95("kaddie_ui_upstream_latency_seconds", "upstream"), "{{upstream}}")),
			p("Sign-in outcomes", "ops", t("sum by (outcome) (rate(kaddie_ui_auth_total[5m]))", "{{outcome}}")),
			p("Assertions sent to kaddie-sessions", "ops", t("sum(rate(kaddie_ui_assertions_total[5m]))", "assertions")),
			p("High-risk proposals listed (D7)", "ops", t("sum by (type, reason) (rate(kaddie_ui_high_risk_total[5m]))", "{{type}} {{reason}}")),
			p("High-risk confirmations", "ops", t("sum by (type, action) (rate(kaddie_ui_high_risk_confirmations_total[5m]))", "{{type}} {{action}}")),
			p("Previews", "ops", t("sum by (type, outcome) (rate(kaddie_ui_previews_total[5m]))", "{{type}} {{outcome}}")),
			p("Executions", "ops", t("sum by (type, outcome) (rate(kaddie_ui_executions_total[5m]))", "{{type}} {{outcome}}")),
			p("Executions refused", "ops", t("sum by (reason) (rate(kaddie_ui_execution_refused_total[5m]))", "{{reason}}")),
			p("Preview hash mismatches (UD2)", "ops", t("sum(rate(kaddie_ui_execution_hash_mismatch_total[5m]))", "mismatches")),
			p("Decisions on Git proposals (GD8)", "short", t("sum by (decision, risk) (increase(kaddie_ui_git_approvals_total[1h]))", "{{decision}} {{risk}}")),
			p("Policy simulations", "ops", t("sum by (outcome) (rate(kaddie_ui_simulations_total[5m]))", "{{outcome}}")),
			p("Open follow streams", "short", t("sum(kaddie_ui_follow_streams_active)", "streams")),
			p("Kube reads denied for viewers", "ops", t("sum by (resource) (rate(kaddie_ui_rbac_denied_total[5m]))", "{{resource}}")),
			stat("Running versions", t("kaddie_ui_build_info", "{{version}}")),
		},
	}
}

func gitAdapter() Dashboard {
	return Dashboard{
		File: "kaddie-git-adapter.json", UID: "kaddie-git-adapter", Title: "Kaddie / Git adapter",
		Panels: []Panel{
			p("Renders (GD2)", "short", t("sum by (phase, reason) (increase(kaddie_git_adapter_renders_total[1h]))", "{{phase}} {{reason}}")),
			p("Render duration, p95", "s", t(p95("kaddie_git_adapter_render_duration_seconds", "tool"), "{{tool}}")),
			p("Renders cut off by a sandbox limit (GD10)", "short", t("sum by (limit) (increase(kaddie_git_adapter_sandbox_limit_total[1h]))", "{{limit}}")),
			p("Requests per render, p95", "short", t(p95All("kaddie_git_adapter_requests_per_render"), "p95")),
			p("Pull requests", "short", t("sum by (action) (increase(kaddie_git_adapter_prs_total[1h]))", "{{action}}")),
			p("Open pull requests", "short", t("sum(kaddie_git_adapter_prs_open)", "open")),
			p("Push failures (GD2, GD9)", "short", t("sum by (reason) (increase(kaddie_git_adapter_push_failures_total[1h]))", "{{reason}}")),
			p("Risk findings in the pull requests opened", "short", t("sum by (check) (increase(kaddie_git_adapter_risk_findings_total[1h]))", "{{check}}")),
			p("Fetch and check duration, p95", "s", t(p95All("kaddie_git_adapter_check_duration_seconds"), "p95")),
		},
	}
}

const (
	panelWidth  = 12
	panelHeight = 8
)

// JSON renders one dashboard as Grafana's dashboard model (schema 39).
func JSON(d Dashboard) ([]byte, error) {
	ds := map[string]any{"type": "prometheus", "uid": "${datasource}"}
	panels := make([]map[string]any, 0, len(d.Panels))
	for i, pn := range d.Panels {
		targets := make([]map[string]any, len(pn.Targets))
		for j, tg := range pn.Targets {
			targets[j] = map[string]any{"refId": string(rune('A' + j)), "expr": tg.Expr, "legendFormat": tg.Legend, "datasource": ds}
		}
		kind := "timeseries"
		if pn.Stat {
			kind = "stat"
		}
		panels = append(panels, map[string]any{
			"id": i + 1, "type": kind, "title": pn.Title, "description": pn.Description, "datasource": ds,
			"gridPos":     map[string]any{"h": panelHeight, "w": panelWidth, "x": panelWidth * (i % 2), "y": panelHeight * (i / 2)},
			"fieldConfig": map[string]any{"defaults": map[string]any{"unit": pn.Unit}, "overrides": []any{}},
			"targets":     targets,
		})
	}
	doc := map[string]any{
		"uid": d.UID, "title": d.Title, "tags": []string{"kaddie"}, "schemaVersion": 39, "version": 1,
		"editable": true, "refresh": "30s", "time": map[string]any{"from": "now-6h", "to": "now"},
		"templating": map[string]any{"list": []any{map[string]any{
			"name": "datasource", "label": "Prometheus", "type": "datasource", "query": "prometheus",
		}}},
		"panels": panels,
	}
	var b bytes.Buffer
	enc := json.NewEncoder(&b)
	enc.SetIndent("", "  ")
	enc.SetEscapeHTML(false)
	if err := enc.Encode(doc); err != nil {
		return nil, err
	}
	return b.Bytes(), nil
}

// Write renders every dashboard into dir.
func Write(dir string) error {
	for _, d := range All() {
		b, err := JSON(d)
		if err != nil {
			return err
		}
		if err := os.WriteFile(filepath.Join(dir, d.File), b, 0o644); err != nil {
			return err
		}
	}
	return nil
}
