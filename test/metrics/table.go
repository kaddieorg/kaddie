// Package metrics holds the table of v1 metrics (base §9.5, harness §11.3,
// Session Store §16.1, kaddie-tools tab §15.1, ui §10.1, GitOps §12.4) and the tests that
// hold the components, the dashboards and the detection rules to it.
package metrics

import "slices"

// Component names the process whose registry carries a metric.
type Component string

const (
	Agent      Component = "kaddie-agent"
	Sessions   Component = "kaddie-sessions"
	Tools      Component = "kaddie-tools"
	UI         Component = "kaddie-ui"
	GitAdapter Component = "kaddie-git-adapter"
)

// Metric is one v1 metric: its name as a Prometheus family, its type, and its
// label set in declaration order.
type Metric struct {
	Name   string
	Type   string // counter, gauge or histogram
	Labels []string
}

func m(name, typ string, labels ...string) Metric {
	return Metric{Name: name, Type: typ, Labels: labels}
}

// V1 is every metric each component's registry MUST carry in v1.
var V1 = map[Component][]Metric{
	Agent: {
		m("kaddie_agent_sessions_total", "counter", "outcome"),
		m("kaddie_agent_llm_requests_total", "counter", "outcome"),
		m("kaddie_agent_llm_tokens_total", "counter", "direction"),
		m("kaddie_agent_tool_calls_total", "counter", "tool", "outcome"),
		m("kaddie_agent_proposals_total", "counter", "outcome"),
		m("kaddie_agent_proposals_refused_total", "counter", "reason"),
		m("kaddie_agent_proposals_high_risk_total", "counter", "reason"),
		m("kaddie_agent_git_proposals_total", "counter", "outcome"),
		m("kaddie_agent_repo_reads_total", "counter", "outcome"),
		m("kaddie_control_mode", "gauge", "mode"),
	},
	Sessions: {
		m("kaddie_sessions_sessions_total", "counter", "source", "outcome"),
		m("kaddie_sessions_runs_total", "counter", "outcome", "reason"),
		m("kaddie_sessions_runs_active", "gauge"),
		m("kaddie_sessions_queue_depth", "gauge"),
		m("kaddie_sessions_rejected_total", "counter", "reason"),
		m("kaddie_sessions_auth_total", "counter", "method", "outcome"),
		m("kaddie_sessions_visibility_denied_total", "counter"),
		m("kaddie_sessions_store_ops_total", "counter", "op", "outcome"),
		m("kaddie_sessions_store_latency_seconds", "histogram", "op"),
		m("kaddie_sessions_integrity_failures_total", "counter"),
		m("kaddie_sessions_trigger_evaluations_total", "counter", "trigger", "outcome"),
		m("kaddie_sessions_trigger_fired_total", "counter", "trigger", "mode"),
		m("kaddie_sessions_trigger_suppressed_total", "counter", "trigger", "reason"),
		m("kaddie_sessions_webhook_requests_total", "counter", "path", "outcome"),
		m("kaddie_sessions_trigger_invalid", "gauge", "trigger"),
		m("kaddie_sessions_triggers_paused", "gauge"),
		m("kaddie_sessions_trigger_instances", "gauge", "trigger", "mode", "firing"),
		m("kaddie_sessions_retention_deleted_total", "counter", "reason"),
		m("kaddie_sessions_retention_last_run_timestamp_seconds", "gauge"),
		m("kaddie_sessions_leader", "gauge"),
		m("kaddie_sessions_leader_transitions_total", "counter"),
		m("kaddie_sessions_rebuild_seconds", "histogram"),
		m("kaddie_sessions_unsynced_sessions", "gauge"),
		m("kaddie_sessions_follow_streams", "gauge"),
		m("kaddie_sessions_claim_wait_seconds", "histogram"),
		m("kaddie_control_mode", "gauge", "mode"),
	},
	Tools: {
		m("kaddie_tools_calls_total", "counter", "source", "tool", "outcome"),
		m("kaddie_tools_rejected_total", "counter", "source", "reason"),
		m("kaddie_tools_call_duration_seconds", "histogram", "source"),
		m("kaddie_tools_results_truncated_total", "counter", "source", "tool"),
		m("kaddie_tools_redactions_total", "counter", "class"),
		m("kaddie_tools_redaction_failures_total", "counter"),
		m("kaddie_tools_payloads_dropped_total", "counter"),
		m("kaddie_agent_reads_forbidden_total", "counter", "resource"),
		m("kaddie_tools_source_up", "gauge", "source"),
		m("kaddie_tools_tool_available", "gauge", "source", "tool"),
		m("kaddie_tools_definition_changed_total", "counter", "source", "tool"),
		m("kaddie_tools_mcp_server_requests_refused_total", "counter", "source", "method"),
		m("kaddie_tools_token_refresh_total", "counter", "source", "outcome"),
		m("kaddie_tools_config_reloads_total", "counter", "outcome"),
		m("kaddie_tools_config_reload_failed", "gauge"),
		m("kaddie_control_mode", "gauge", "mode"),
	},
	UI: {
		m("kaddie_ui_requests_total", "counter", "route", "upstream", "outcome"),
		m("kaddie_ui_upstream_latency_seconds", "histogram", "upstream"),
		m("kaddie_ui_auth_total", "counter", "outcome"),
		m("kaddie_ui_assertions_total", "counter"),
		m("kaddie_ui_high_risk_total", "counter", "type", "reason"),
		m("kaddie_ui_high_risk_confirmations_total", "counter", "type", "action"),
		m("kaddie_ui_previews_total", "counter", "type", "outcome"),
		m("kaddie_ui_executions_total", "counter", "type", "outcome"),
		m("kaddie_ui_execution_refused_total", "counter", "reason"),
		m("kaddie_ui_execution_hash_mismatch_total", "counter"),
		m("kaddie_ui_git_approvals_total", "counter", "decision", "risk"),
		m("kaddie_ui_simulations_total", "counter", "outcome"),
		m("kaddie_ui_follow_streams_active", "gauge"),
		m("kaddie_ui_rbac_denied_total", "counter", "resource"),
		m("kaddie_ui_build_info", "gauge", "version"),
		m("kaddie_control_mode", "gauge", "mode"),
	},
	GitAdapter: {
		m("kaddie_git_adapter_renders_total", "counter", "phase", "reason"),
		m("kaddie_git_adapter_render_duration_seconds", "histogram", "tool"),
		m("kaddie_git_adapter_sandbox_limit_total", "counter", "limit"),
		m("kaddie_git_adapter_requests_per_render", "histogram"),
		m("kaddie_git_adapter_prs_total", "counter", "action"),
		m("kaddie_git_adapter_prs_open", "gauge"),
		m("kaddie_git_adapter_push_failures_total", "counter", "reason"),
		m("kaddie_git_adapter_risk_findings_total", "counter", "check"),
		m("kaddie_git_adapter_check_duration_seconds", "histogram"),
		m("kaddie_control_mode", "gauge", "mode"),
	},
}

// Later is a spec metric a v1 component doesn't carry, with the task that
// adds it. A later metric a registry already carries is a test failure: move
// it to V1.
var Later = map[string]string{
	"kaddie_sessions_forwarded_total": "Wish list (standby forwarding, not scheduled)",
}

// Forbidden are label names no metric may carry: they hold a person, a
// session, a run, a proposal, an object or a credential, which are unbounded
// and sensitive (base §9.5, Session Store §16.1, ui §10.1).
var Forbidden = []string{
	"username", "user", "subject", "email", "actor",
	"session", "session_id", "sessionid", "run", "run_id", "runid",
	"proposal", "proposal_uid", "proposaluid", "uid",
	"name", "object", "object_name",
	"token", "assertion",
}

// Names returns every v1 metric name across components.
func Names() []string {
	var out []string
	for _, ms := range V1 {
		for _, x := range ms {
			if !slices.Contains(out, x.Name) {
				out = append(out, x.Name)
			}
		}
	}
	slices.Sort(out)
	return out
}
