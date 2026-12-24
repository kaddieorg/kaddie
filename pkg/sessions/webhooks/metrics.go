package webhooks

import "github.com/prometheus/client_golang/prometheus"

// Outcome is how a webhook request ended, the label of the request counter.
type Outcome string

const (
	// OutcomeAccepted: authenticated, parsed and queued for the evaluator
	// (202).
	OutcomeAccepted Outcome = "accepted"
	// OutcomeDeliverFailed: authenticated and parsed, but the evaluator
	// would not queue it (202 all the same).
	OutcomeDeliverFailed Outcome = "deliver_failed"
	// OutcomeNotFound: not POST /webhooks/{path}, or no valid trigger serves
	// the path (404).
	OutcomeNotFound Outcome = "not_found"
	// OutcomeNotLeader: this process isn't serving as the leader (503).
	OutcomeNotLeader Outcome = "not_leader"
	// OutcomeRateLimited: the path's bucket is empty (429).
	OutcomeRateLimited Outcome = "rate_limited"
	// OutcomeUnauthorized: bad or missing token or signature (401).
	OutcomeUnauthorized Outcome = "unauthorized"
	// OutcomeSecretUnavailable: the trigger's Secret or key is missing or
	// empty, so nothing can authenticate (401).
	OutcomeSecretUnavailable Outcome = "secret_unavailable"
	// OutcomeTooLarge: body over 64 KiB (413).
	OutcomeTooLarge Outcome = "too_large"
	// OutcomeBadRequest: the body isn't a JSON object (400).
	OutcomeBadRequest Outcome = "bad_request"
)

var outcomes = []Outcome{
	OutcomeAccepted, OutcomeDeliverFailed, OutcomeNotFound, OutcomeNotLeader, OutcomeRateLimited,
	OutcomeUnauthorized, OutcomeSecretUnavailable, OutcomeTooLarge, OutcomeBadRequest,
}

// Metrics counts webhook requests. All methods accept a nil *Metrics.
type Metrics struct {
	requests *prometheus.CounterVec
}

func NewMetrics() *Metrics {
	m := &Metrics{requests: prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kaddie_sessions_webhook_requests_total",
		Help: "Webhook requests, by path and how they ended. The path is empty unless a valid trigger serves it.",
	}, []string{"path", "outcome"})}
	for _, o := range outcomes {
		m.requests.WithLabelValues("", string(o))
	}
	return m
}

func (m *Metrics) Register(r prometheus.Registerer) error { return r.Register(m.requests) }

// Forget drops the series of a path no trigger names any more. The series
// with an empty path stay.
func (m *Metrics) Forget(path string) {
	if m != nil && path != "" {
		m.requests.DeletePartialMatch(prometheus.Labels{"path": path})
	}
}

// request counts one request. path must be empty or a path a valid trigger
// serves, since any caller controls the URL.
func (m *Metrics) request(path string, o Outcome) {
	if m != nil {
		m.requests.WithLabelValues(path, string(o)).Inc()
	}
}
