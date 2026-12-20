// Package server is the network face of kaddie-sessions (Session Store §7 and
// §8): the /v1 router, the pipeline every operation runs through, the §7.2
// error envelope and the probes. Each area of the API lives in its own file
// and registers its routes from init with registerRoutes; see routes.go.
package server

import (
	"context"
	"log/slog"
	"net/http"
	"path"
	"strings"
	"sync"
	"time"

	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
	"github.com/kaddieorg/kaddie/pkg/sessions/quota"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

// Config is what the routes need. Authn and Authz are the shared pkg/authn
// objects; Mode is the kill switch.
type Config struct {
	Journal *journal.Journal
	Sched   *queue.Scheduler
	Authn   *authn.Authenticator
	Authz   *authn.Authorizer
	// AuthnMetrics counts trigger routes under auth_total{method="trigger"}.
	AuthnMetrics *authn.Metrics
	Mode         queue.ModeSource
	Life         *Lifecycle
	Metrics      *Metrics
	Log          *slog.Logger
	// Ping checks the store for /readyz on the leader; nil means healthy.
	Ping func(context.Context) error
	Now  func() time.Time
	// Quota is the per-human startsPerHour limit; nil means the default of 20.
	Quota *quota.Limiter
	// Store serves DeleteSession of a usr_ document; nil means there is none.
	Store sessionstore.Store
	// Read holds api.follow and api.list; zero fields take the defaults.
	Read ReadConfig
	// Triggers serves the trigger instance routes; nil means they answer 404.
	Triggers TriggerInstances
}

// Server routes /v1 requests. Route files read its Config through the
// embedded fields.
type Server struct {
	Config

	handler http.Handler
	reads   *readAPI

	pingMu  sync.Mutex
	pingAt  time.Time
	pingErr error
}

func New(cfg Config) *Server {
	if cfg.Life == nil {
		cfg.Life = NewLifecycle(PhaseServing)
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Quota == nil {
		cfg.Quota = quota.New(0, cfg.Now)
	}
	s := &Server{Config: cfg}
	mux := http.NewServeMux()
	for _, group := range routeGroups {
		for _, rt := range group(s) {
			mux.Handle(rt.Method+" "+rt.Path, s.pipeline(rt))
		}
	}
	mux.HandleFunc("/", s.unknownRoute)
	s.handler = s.guardTriggerRoutes(mux)
	return s
}

// Handler serves the API (port 8443, behind TLS).
func (s *Server) Handler() http.Handler { return s.handler }

var triggerPrefixes = []string{"/v1/internal/", "/v1/triggers/"}

func isTriggerPath(p string) bool {
	for _, q := range []string{p, path.Clean(p)} {
		q += "/"
		for _, prefix := range triggerPrefixes {
			if strings.HasPrefix(q, prefix) {
				return true
			}
		}
	}
	return false
}

func (s *Server) guardTriggerRoutes(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isTriggerPath(r.URL.Path) {
			next.ServeHTTP(w, r)
			return
		}
		if s.AuthnMetrics != nil {
			s.AuthnMetrics.Count(authn.MethodTrigger, authn.OutcomeRejected)
		}
		s.Metrics.rejected(CodeNotFound)
		s.audit("auth.rejected", "method", authn.MethodTrigger, "reason", "trigger_route", "code", CodeNotFound)
		writeJSON(w, http.StatusNotFound, notFoundBody())
	})
}

func (s *Server) unknownRoute(w http.ResponseWriter, _ *http.Request) {
	s.Metrics.rejected(CodeNotFound)
	writeJSON(w, http.StatusNotFound, notFoundBody())
}

func (s *Server) audit(event string, kv ...any) {
	s.Log.Info(event, append([]any{"audit", true, "event", event}, kv...)...)
}
