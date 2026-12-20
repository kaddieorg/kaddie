package server

import (
	"github.com/prometheus/client_golang/prometheus"
)

// Outcomes of kaddie_tools_calls_total, as the tool_result outcomes of the
// session records.
const (
	OutcomeOk          = "Ok"
	OutcomeError       = "Error"
	OutcomeRefused     = "Refused"
	OutcomeInterrupted = "Interrupted"
)

// Metrics are the kaddie-tools collectors of §15.1 the server owns. Labels
// never hold arguments, query text or credentials. The redactor's own
// counters and kaddie_control_mode come from pkg/redact and pkg/killswitch.
type Metrics struct {
	Calls           *prometheus.CounterVec
	Rejected        *prometheus.CounterVec
	Duration        *prometheus.HistogramVec
	Truncated       *prometheus.CounterVec
	PayloadsDropped prometheus.Counter
	ReadsForbidden  *prometheus.CounterVec
}

func NewMetrics() *Metrics {
	return &Metrics{
		Calls: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_tools_calls_total", Help: "Tool calls by source, tool (display name) and outcome.",
		}, []string{"source", "tool", "outcome"}),
		Rejected: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_tools_rejected_total", Help: "Requests that failed, by source and reason (the wire error reasons).",
		}, []string{"source", "reason"}),
		Duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name: "kaddie_tools_call_duration_seconds", Help: "Tool call duration by source.", Buckets: prometheus.DefBuckets,
		}, []string{"source"}),
		Truncated: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_tools_results_truncated_total", Help: "Results cut at maxResultBytes.",
		}, []string{"source", "tool"}),
		PayloadsDropped: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kaddie_tools_payloads_dropped_total", Help: "Payloads dropped because redaction failed.",
		}),
		ReadsForbidden: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_agent_reads_forbidden_total", Help: "Cluster reads kaddie-tools refused as Forbidden, by resource type (detection D8).",
		}, []string{"resource"}),
	}
}

func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.Calls, m.Rejected, m.Duration, m.Truncated, m.PayloadsDropped, m.ReadsForbidden} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}
