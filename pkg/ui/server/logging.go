package server

import (
	"context"
	"log/slog"
	"net/http"
	"time"
)

// Annotation is what a handler tells the request log and metrics about the
// request beyond its status. Handlers set fields through Annotate; the zero
// value is fine.
type Annotation struct {
	// Upstream is "kube", "sessions", "tools" or "issuer"; empty when none was called.
	Upstream string
	// Reason is the stable reason code of a refusal or failure.
	Reason string
	// User is the viewer's username, once known.
	User string
}

type annotationKey struct{}

// Annotate returns the request's Annotation. It is never nil, also for a
// request that did not pass through the server's middleware.
func Annotate(r *http.Request) *Annotation {
	if a, ok := r.Context().Value(annotationKey{}).(*Annotation); ok {
		return a
	}
	return &Annotation{}
}

type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func observe(log *slog.Logger, m *Metrics, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		start := time.Now()
		a := &Annotation{}
		r = r.WithContext(context.WithValue(r.Context(), annotationKey{}, a))
		sw := &statusWriter{ResponseWriter: w}
		next.ServeHTTP(sw, r)
		if sw.status == 0 {
			sw.status = http.StatusOK
		}

		route := r.Pattern
		if route == "" {
			route = "unmatched"
		}
		outcome := a.Reason
		if outcome == "" {
			outcome = statusOutcome(sw.status)
		}
		m.Requests.WithLabelValues(route, a.Upstream, outcome).Inc()

		attrs := []any{
			"route", route, "method", r.Method, "status", sw.status,
			"latencyMs", time.Since(start).Milliseconds(),
		}
		if a.Upstream != "" {
			attrs = append(attrs, "upstream", a.Upstream)
		}
		if a.Reason != "" {
			attrs = append(attrs, "reason", a.Reason)
		}
		if a.User != "" {
			attrs = append(attrs, "user", a.User)
		}
		log.Info("request", attrs...)
	})
}

func statusOutcome(status int) string {
	switch {
	case status >= 500:
		return "ServerError"
	case status >= 400:
		return "ClientError"
	default:
		return "Ok"
	}
}
