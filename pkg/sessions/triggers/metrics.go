package triggers

import (
	"github.com/prometheus/client_golang/prometheus"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// Evaluation is how one evaluation of a trigger's condition ended, the
// outcome label of kaddie_sessions_trigger_evaluations_total.
type Evaluation string

const (
	// EvaluationMatched: the condition held, or a schedule was due.
	EvaluationMatched Evaluation = "matched"
	// EvaluationNotMatched: the condition did not hold, or a schedule's
	// occurrence was too late to run.
	EvaluationNotMatched Evaluation = "not_matched"
	// EvaluationError: the expression failed, which makes the trigger invalid.
	EvaluationError Evaluation = "error"
)

var (
	evaluations = []Evaluation{EvaluationMatched, EvaluationNotMatched, EvaluationError}
	modes       = []v1alpha1.TriggerMode{v1alpha1.TriggerModeShadow, v1alpha1.TriggerModeActive}
	reasons     = []trigger.Suppression{
		trigger.SuppressCooldown, trigger.SuppressBudget, trigger.SuppressHalted,
		trigger.SuppressSessionGone, trigger.SuppressInstanceLimit, trigger.SuppressMissingName,
	}
)

// Metrics is what the evaluator exports (harness §11.3). The evaluator sets
// the gauges from its own goroutine, so a scrape never reads its state. All
// methods accept a nil *Metrics.
type Metrics struct {
	evaluations  *prometheus.CounterVec
	fires        *prometheus.CounterVec
	suppressions *prometheus.CounterVec
	invalid      *prometheus.GaugeVec
	instances    *prometheus.GaugeVec
	paused       prometheus.Gauge
}

func NewMetrics() *Metrics {
	return &Metrics{
		evaluations: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_sessions_trigger_evaluations_total",
			Help: "Evaluations of a trigger's condition, by outcome.",
		}, []string{"trigger", "outcome"}),
		fires: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_sessions_trigger_fired_total",
			Help: "Trigger fires: sessions started or resumed in Active mode, fires recorded in Shadow mode.",
		}, []string{"trigger", "mode"}),
		suppressions: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_sessions_trigger_suppressed_total",
			Help: "Matches that started nothing, by reason.",
		}, []string{"trigger", "reason"}),
		invalid: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kaddie_sessions_trigger_invalid",
			Help: "1 while the trigger is invalid, 0 while it is valid.",
		}, []string{"trigger"}),
		instances: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kaddie_sessions_trigger_instances",
			Help: "Stored instances of each trigger.",
		}, []string{"trigger", "mode", "firing"}),
		paused: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kaddie_sessions_triggers_paused",
			Help: "1 while SREConfig triggersPaused is true.",
		}),
	}
}

func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.evaluations, m.fires, m.suppressions, m.invalid, m.instances, m.paused} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}

// Paused is the gauge the kill switch sets, or nil for a nil *Metrics.
func (m *Metrics) Paused() prometheus.Gauge {
	if m == nil {
		return nil
	}
	return m.paused
}

// declare creates a new trigger's counter series at zero, so that a rate or
// increase over them sees the first event.
func (m *Metrics) declare(name string) {
	if m == nil {
		return
	}
	for _, o := range evaluations {
		m.evaluations.WithLabelValues(name, string(o))
	}
	for _, mode := range modes {
		m.fires.WithLabelValues(name, string(mode))
	}
	for _, r := range reasons {
		m.suppressions.WithLabelValues(name, string(r))
	}
}

// forget drops every series of a deleted trigger.
func (m *Metrics) forget(name string) {
	if m == nil {
		return
	}
	l := prometheus.Labels{"trigger": name}
	for _, v := range []interface{ DeletePartialMatch(prometheus.Labels) int }{m.evaluations, m.fires, m.suppressions, m.invalid, m.instances} {
		v.DeletePartialMatch(l)
	}
}

func (m *Metrics) evaluated(name string, o Evaluation) {
	if m != nil {
		m.evaluations.WithLabelValues(name, string(o)).Inc()
	}
}

func evaluationOf(held bool) Evaluation {
	if held {
		return EvaluationMatched
	}
	return EvaluationNotMatched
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

// publishMetrics sets the gauges from the evaluator's state. Only the loop
// calls it.
func (e *Evaluator) publishMetrics() {
	m := e.cfg.Metrics
	if m == nil {
		return
	}
	for _, ts := range e.triggers {
		invalid := 0.0
		if ts.inv != nil {
			invalid = 1
		}
		m.invalid.WithLabelValues(ts.name).Set(invalid)
		for _, mode := range modes {
			firing := len(e.idx.firings[countKey{ts.uid, mode}])
			m.instances.WithLabelValues(ts.name, string(mode), "true").Set(float64(firing))
			m.instances.WithLabelValues(ts.name, string(mode), "false").Set(float64(e.idx.count(ts.uid, mode) - firing))
		}
	}
}
