// Package authn decides who is calling kaddie-sessions or kaddie-tools and what
// they may do.
//
// Two callers are trusted, kaddie-agent and kaddie-ui, each by a
// ServiceAccount token bound to the called component's audience. A human reaches
// kaddie-sessions only through kaddie-ui, which states the human's identity in
// the Kaddie-Assertion header; authorization and transcript visibility are asked
// of the kube-apiserver with SubjectAccessReview. Nothing here keeps a list of
// users or groups.
package authn

import (
	"errors"
	"fmt"
	"io"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

const (
	Audience        = "kaddie-sessions"
	ToolsAudience   = "kaddie-tools"
	AgentUsername   = "system:serviceaccount:kaddie-system:kaddie-agent"
	UIUsername      = "system:serviceaccount:kaddie-system:kaddie-ui"
	AssertionHeader = "Kaddie-Assertion"

	// MaxAccessReviewTTL is harness §5.5's ceiling on caching access reviews.
	MaxAccessReviewTTL = 60 * time.Second
)

// Errors the server maps to the Session Store §7.2 codes with errors.Is.
var (
	ErrUnauthenticated       = errors.New("unauthenticated")
	ErrForbidden             = errors.New("forbidden")
	ErrVisibilityDenied      = errors.New("visibility denied")
	ErrAuthorizerUnavailable = errors.New("authorizer unavailable")
)

// Code returns the Session Store §7.2 error code for an error from this
// package, or "" for any other error.
func Code(err error) string {
	switch {
	case errors.Is(err, ErrUnauthenticated):
		return "Unauthenticated"
	case errors.Is(err, ErrForbidden):
		return "Forbidden"
	case errors.Is(err, ErrVisibilityDenied):
		return "VisibilityDenied"
	case errors.Is(err, ErrAuthorizerUnavailable):
		return "AuthorizerUnavailable"
	}
	return ""
}

func reject(kind error, reason string) error {
	return fmt.Errorf("%w: %s", kind, reason)
}

// Caller is a trusted service.
type Caller int

const (
	CallerAgent Caller = iota + 1
	CallerUI
)

func (c Caller) String() string {
	switch c {
	case CallerAgent:
		return "kaddie-agent"
	case CallerUI:
		return "kaddie-ui"
	}
	return "unknown"
}

// RouteClass says which callers a route accepts.
type RouteClass int

const (
	// RouteAgent is /v1/agent/*: kaddie-agent only.
	RouteAgent RouteClass = iota + 1
	// RouteHuman is every other /v1 route: kaddie-ui with an assertion.
	RouteHuman
	// RouteUI is /v1/ui/* of kaddie-tools: kaddie-ui for itself. It checks the
	// viewer before it calls.
	RouteUI
)

// Identity is a human as the kube-apiserver's SelfSubjectReview reports them.
type Identity struct {
	Username string              `json:"username"`
	UID      string              `json:"uid"`
	Groups   []string            `json:"groups"`
	Extra    map[string][]string `json:"extra"`
}

// Principal is an authenticated caller. Human is set only for a RouteHuman
// request, from the assertion.
type Principal struct {
	Caller Caller
	Human  *Identity
}

// Values of the method and outcome labels of kaddie_sessions_auth_total.
const (
	MethodToken     = "token"
	MethodAssertion = "assertion"
	MethodSAR       = "sar"
	MethodTrigger   = "trigger"

	OutcomeOK          = "Ok"
	OutcomeRejected    = "Rejected"
	OutcomeUnavailable = "Unavailable"
)

// Metrics are the collectors pkg/authn increments. They register on whatever
// registerer the caller passes; there is no global registry.
type Metrics struct {
	Auth             *prometheus.CounterVec
	VisibilityDenied prometheus.Counter
}

func NewMetrics() *Metrics {
	return &Metrics{
		Auth: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_sessions_auth_total",
			Help: "Authentication and authorization decisions by method and outcome.",
		}, []string{"method", "outcome"}),
		VisibilityDenied: prometheus.NewCounter(prometheus.CounterOpts{
			Name: "kaddie_sessions_visibility_denied_total",
			Help: "Requests denied by the transcript visibility check.",
		}),
	}
}

func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.Auth, m.VisibilityDenied} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}

// Count increments auth_total.
func (m *Metrics) Count(method, outcome string) { m.Auth.WithLabelValues(method, outcome).Inc() }

type audit struct{ log *slog.Logger }

func newAudit(l *slog.Logger) audit {
	if l == nil {
		l = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	return audit{log: l}
}

func (a audit) rejected(method, reason string, err error, attrs ...any) {
	a.log.Warn("auth rejected", append([]any{"audit", true, "event", "auth.rejected", "method", method, "reason", reason, "code", Code(err)}, attrs...)...)
}

func (a audit) denied(reason string, err error, attrs ...any) {
	a.log.Warn("access denied", append([]any{"audit", true, "event", "access.denied", "reason", reason, "code", Code(err)}, attrs...)...)
}

func orMetrics(m *Metrics) *Metrics {
	if m == nil {
		return NewMetrics()
	}
	return m
}

func orNow(now func() time.Time) func() time.Time {
	if now == nil {
		return time.Now
	}
	return now
}
