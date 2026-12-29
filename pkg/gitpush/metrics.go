package gitpush

import "github.com/prometheus/client_golang/prometheus"

// Values of the label action.
const (
	actionOpened = "opened"
	actionMerged = "merged"
	actionClosed = "closed"
)

// Metrics are the push step's collectors (GitOps §12.4).
type Metrics struct {
	prs      *prometheus.CounterVec
	open     prometheus.Gauge
	failures *prometheus.CounterVec
	findings *prometheus.CounterVec
	duration prometheus.Histogram
}

func NewMetrics() *Metrics {
	return &Metrics{
		prs: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_git_adapter_prs_total",
			Help: "Pull requests recorded as opened, merged or closed.",
		}, []string{"action"}),
		open: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kaddie_git_adapter_prs_open",
			Help: "Pull requests recorded as open. 0 in a replica that doesn't lead.",
		}),
		failures: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_git_adapter_push_failures_total",
			Help: "Attempts that opened no pull request for an approved proposal. BaseTooOld, EditsDontApply, TreeMismatch and TooLarge close the proposal; an attempt with any other reason is repeated.",
		}, []string{"reason"}),
		findings: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_git_adapter_risk_findings_total",
			Help: "Risk findings listed in the pull requests opened.",
		}, []string{"check"}),
		duration: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "kaddie_git_adapter_check_duration_seconds",
			Help:    "Time to fetch the base commit and run the repository checks on it.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60, 120},
		}),
	}
}

func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.prs, m.open, m.failures, m.findings, m.duration} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}
