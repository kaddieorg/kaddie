package renderstep

import "github.com/prometheus/client_golang/prometheus"

// phaseRetried is the phase label of an attempt that ended without a render.
const phaseRetried = "Retried"

// Metrics are the render step's collectors (GitOps §12.4).
type Metrics struct {
	renders  *prometheus.CounterVec
	duration *prometheus.HistogramVec
	limits   *prometheus.CounterVec
	requests prometheus.Histogram
}

func NewMetrics() *Metrics {
	return &Metrics{
		renders: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_git_adapter_renders_total",
			Help: "Renders of Git proposals by phase and reason. Retried is an attempt that ended without a render and is repeated.",
		}, []string{"phase", "reason"}),
		duration: prometheus.NewHistogramVec(prometheus.HistogramOpts{
			Name:    "kaddie_git_adapter_render_duration_seconds",
			Help:    "Time the sandbox took to render one deploy path at one tree.",
			Buckets: []float64{0.1, 0.25, 0.5, 1, 2.5, 5, 10, 30, 60},
		}, []string{"tool"}),
		limits: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_git_adapter_sandbox_limit_total",
			Help: "Renders cut off by a sandbox limit.",
		}, []string{"limit"}),
		requests: prometheus.NewHistogram(prometheus.HistogramOpts{
			Name:    "kaddie_git_adapter_requests_per_render",
			Help:    "Requests in one status.render.",
			Buckets: []float64{0, 1, 2, 5, 10, 20, 50, 100, 200},
		}),
	}
}

func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.renders, m.duration, m.limits, m.requests} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}
