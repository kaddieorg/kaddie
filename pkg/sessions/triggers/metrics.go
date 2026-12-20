package triggers

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// Metrics counts what the evaluator decided. The full trigger metric set is
// T11.6; these two are what the evaluator needs on its own.
type Metrics struct {
	fires        *prometheus.CounterVec
	suppressions *prometheus.CounterVec
}

func NewMetrics() *Metrics {
	return &Metrics{
		fires: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_sessions_trigger_fires_total",
			Help: "Trigger fires: sessions started or resumed in Active mode, fires recorded in Shadow mode.",
		}, []string{"trigger", "mode"}),
		suppressions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_sessions_trigger_suppressions_total",
			Help: "Matches that started nothing, by reason.",
		}, []string{"trigger", "reason"}),
	}
}

func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.fires, m.suppressions} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}

func (m *Metrics) fired(name string, mode v1alpha1.TriggerMode) {
	if m != nil {
		m.fires.WithLabelValues(name, string(mode)).Inc()
	}
}

func (m *Metrics) suppressed(name string, reason trigger.Suppression) {
	if m != nil {
		m.suppressions.WithLabelValues(name, string(reason)).Inc()
	}
}
