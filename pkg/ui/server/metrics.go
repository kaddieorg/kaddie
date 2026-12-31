package server

import (
	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// Metrics declares every collector of ui §10.1 and GitOps §12.4, with exactly its labels. No
// label carries a username, token fragment, object name or session ID.
type Metrics struct {
	Registry *prometheus.Registry

	Requests              *prometheus.CounterVec   // route, upstream, outcome
	UpstreamLatency       *prometheus.HistogramVec // upstream
	Auth                  *prometheus.CounterVec   // outcome
	Assertions            prometheus.Counter
	HighRisk              *prometheus.CounterVec // type, reason
	HighRiskConfirmation  *prometheus.CounterVec // type, action
	Previews              *prometheus.CounterVec // type, outcome
	Executions            *prometheus.CounterVec // type, outcome
	ExecutionRefused      *prometheus.CounterVec // reason
	ExecutionHashMismatch prometheus.Counter
	GitApprovals          *prometheus.CounterVec // decision, risk
	Simulations           *prometheus.CounterVec // outcome
	FollowStreamsActive   prometheus.Gauge
	RBACDenied            *prometheus.CounterVec // resource
	BuildInfo             *prometheus.GaugeVec   // version
	Mode                  *prometheus.GaugeVec   // mode
}

// NewMetrics creates the collectors on a fresh registry that also serves the
// Go runtime and process collectors, and sets kaddie_ui_build_info.
func NewMetrics(version string) *Metrics {
	counter := func(name, help string, labels ...string) *prometheus.CounterVec {
		return prometheus.NewCounterVec(prometheus.CounterOpts{Name: name, Help: help}, labels)
	}
	m := &Metrics{
		Registry: prometheus.NewRegistry(),
		Requests: counter("kaddie_ui_requests_total", "Requests by route pattern, upstream and outcome (a reason code, or Ok, ClientError, ServerError).", "route", "upstream", "outcome"),
		UpstreamLatency: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "kaddie_ui_upstream_latency_seconds", Help: "Latency of calls to an upstream.", Buckets: prometheus.DefBuckets,
		}, []string{"upstream"}),
		Auth:                 counter("kaddie_ui_auth_total", "Sign-in, refresh, logout and assertion outcomes.", "outcome"),
		Assertions:           prometheus.NewCounter(prometheus.CounterOpts{Name: "kaddie_ui_assertions_total", Help: "Assertions sent to kaddie-sessions."}),
		HighRisk:             counter("kaddie_ui_high_risk_total", "Proposals flagged high risk at listing, by first reason.", "type", "reason"),
		HighRiskConfirmation: counter("kaddie_ui_high_risk_confirmations_total", "Execute or ReadyForPR confirmed on a high-risk proposal.", "type", "action"),
		Previews:             counter("kaddie_ui_previews_total", "Proposal previews by proposal type and outcome.", "type", "outcome"),
		Executions:           counter("kaddie_ui_executions_total", "Proposal executions by proposal type and outcome.", "type", "outcome"),
		ExecutionRefused:     counter("kaddie_ui_execution_refused_total", "Executions refused, by stable reason.", "reason"),
		ExecutionHashMismatch: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kaddie_ui_execution_hash_mismatch_total", Help: "Executions refused because the preview hash no longer matched.",
		}),
		GitApprovals:        counter("kaddie_ui_git_approvals_total", "Decisions recorded on Git proposals, by risk (normal, high or unrenderable).", "decision", "risk"),
		Simulations:         counter("kaddie_ui_simulations_total", "Policy simulations by outcome.", "outcome"),
		FollowStreamsActive: prometheus.NewGauge(prometheus.GaugeOpts{Name: "kaddie_ui_follow_streams_active", Help: "Open follow (SSE) streams."}),
		RBACDenied:          counter("kaddie_ui_rbac_denied_total", "Kube reads the API server denied for the viewer, by resource.", "resource"),
		Mode: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kaddie_control_mode", Help: "1 for the control mode of the SREConfig kaddie-ui last read (a missing SREConfig reads as Halted).",
		}, []string{"mode"}),
		BuildInfo: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kaddie_ui_build_info", Help: "1 for the version this replica runs.",
		}, []string{"version"}),
	}
	m.Registry.MustRegister(
		collectors.NewGoCollector(), collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}),
		m.Requests, m.UpstreamLatency, m.Auth, m.Assertions, m.HighRisk, m.HighRiskConfirmation,
		m.Previews, m.Executions, m.ExecutionRefused, m.ExecutionHashMismatch, m.GitApprovals, m.Simulations,
		m.FollowStreamsActive, m.RBACDenied, m.BuildInfo, m.Mode,
	)
	m.BuildInfo.WithLabelValues(version).Set(1)
	return m
}

// SetMode records the mode of the SREConfig an execution path just read. A
// nil *Metrics records nothing.
func (m *Metrics) SetMode(mode v1alpha1.Mode) {
	if m == nil {
		return
	}
	m.Mode.Reset()
	m.Mode.WithLabelValues(string(mode)).Set(1)
}
