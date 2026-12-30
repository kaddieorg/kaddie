// Package server is the network face of kaddie-tools (kaddie-tools tab §9.1,
// §10.2, §13, §14): the routes of pkg/tools/api, authentication of the
// agent and of kaddie-ui, the session and run headers, the kill switch, the
// tool lookup, argument validation, truncation, the error model and the call's
// metrics and log line. A tool does none of that: it gets validated arguments and returns a
// result or an error.
package server

import (
	"bytes"
	"cmp"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"regexp"
	"runtime/debug"
	"strings"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/result"
	"github.com/kaddieorg/kaddie/pkg/tools/schema"
)

// Defaults of tools.defaults.limits (§5.1) the built-in tools use.
const (
	DefaultMaxResultBytes = 64 << 10
	DefaultTimeout        = 10 * time.Second

	haltPoll = 250 * time.Millisecond
)

// ModeSource is the kill switch (pkg/killswitch.Switch). A mode read that
// fails comes back as Halted with the error.
type ModeSource interface {
	Mode(ctx context.Context) (v1alpha1.Mode, error)
}

type TextRedactor interface {
	RedactText(ctx context.Context, text string) (string, error)
}

type ProposalBy string

const (
	BySession ProposalBy = "session"
	ByRun     ProposalBy = "run"
)

// Proposals lists the proposals of a session or run, redacted (§12.4).
type Proposals interface {
	List(ctx context.Context, by ProposalBy, id string) (api.Proposals, error)
}

// Limits are tools.defaults.limits for the built-in tools.
type Limits struct {
	// MaxResultBytes is the one cap on what the model receives (§10.4).
	MaxResultBytes int
	// MaxArgumentBytes caps a call's arguments as JSON (§9.4).
	MaxArgumentBytes int
	Timeout          time.Duration
}

type Config struct {
	Authn     *authn.Authenticator
	Catalog   *catalog.Store
	Mode      ModeSource
	Redactor  TextRedactor
	Proposals Proposals
	// Repositories lists the registered repositories, redacted. Nil serves none.
	Repositories func(context.Context) ([]api.Repository, error)
	// RepositoryHealth reads each registered repository's tip, redacted.
	RepositoryHealth func(context.Context) ([]api.RepositoryHealth, error)
	// GitCredentialsSecret is the name of the Secret with the git hosts'
	// credentials.
	GitCredentialsSecret string
	Limits               Limits
	Metrics              *Metrics
	Log                  *slog.Logger
	Now                  func() time.Time
	// Ready reports why the process isn't ready, or nil. It backs /readyz.
	Ready func() error
}

type Server struct {
	Config
	handler http.Handler
}

func New(cfg Config) *Server {
	if cfg.Limits.MaxResultBytes <= 0 {
		cfg.Limits.MaxResultBytes = DefaultMaxResultBytes
	}
	if cfg.Limits.MaxArgumentBytes <= 0 {
		cfg.Limits.MaxArgumentBytes = schema.MaxArgumentBytes
	}
	if cfg.Limits.Timeout <= 0 {
		cfg.Limits.Timeout = DefaultTimeout
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Metrics == nil {
		cfg.Metrics = NewMetrics()
	}
	s := &Server{Config: cfg}
	mux := http.NewServeMux()
	mux.HandleFunc("GET "+api.PathCatalog, s.catalog)
	mux.HandleFunc("GET "+api.PathMode, s.mode)
	mux.HandleFunc("GET "+api.PathProposals, s.proposals)
	mux.HandleFunc("GET "+api.PathUICatalog, s.uiCatalog)
	mux.HandleFunc("GET "+api.PathUIRepositories, s.uiRepositories)
	mux.HandleFunc("POST "+api.PathCallPrefix+"{call}", s.call)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		s.refuse(w, api.NewError(api.ReasonUnknownTool, "no such route"))
	})
	s.handler = s.recoverPanics(mux)
	return s
}

// Handler serves the API (port 8443, behind TLS).
func (s *Server) Handler() http.Handler { return s.handler }

// Health serves /healthz and /readyz (port 8081, kubelet probes only).
// /healthz depends on nothing; /readyz on the process's internal state (§4.3).
func (s *Server) Health() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok\n") })
	mux.HandleFunc("GET /readyz", func(w http.ResponseWriter, _ *http.Request) {
		if s.Ready != nil {
			if err := s.Ready(); err != nil {
				http.Error(w, err.Error(), http.StatusServiceUnavailable)
				return
			}
		}
		_, _ = io.WriteString(w, "ok\n")
	})
	return mux
}

// MetricsHandler serves /metrics (port 9090).
func MetricsHandler(g prometheus.Gatherer) http.Handler {
	mux := http.NewServeMux()
	mux.Handle("GET /metrics", promhttp.HandlerFor(g, promhttp.HandlerOpts{}))
	return mux
}

func (s *Server) recoverPanics(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if p := recover(); p != nil {
				s.Log.Error("handler panicked", "panic", "redacted", "stack", string(debug.Stack()))
				s.refuse(w, api.NewError(api.ReasonInternal, "internal error"))
			}
		}()
		next.ServeHTTP(w, r)
	})
}

var idPattern = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)

// preflight is §10.2 steps 1 and 2: the caller, the IDs and the kill switch.
// Only GET /v1/mode may run in Halted.
func (s *Server) preflight(r *http.Request, haltedOK bool) (api.IDs, *api.Error) {
	if _, err := s.Authn.Authenticate(r.Context(), r, authn.RouteAgent); err != nil {
		return api.IDs{}, api.NewError(api.ReasonUnauthenticated, "unauthenticated")
	}
	ids := api.IDs{Session: r.Header.Get(api.HeaderSession), Run: r.Header.Get(api.HeaderRun)}
	if !idPattern.MatchString(ids.Session) || !idPattern.MatchString(ids.Run) {
		return ids, api.NewError(api.ReasonMissingIDs, api.HeaderSession+" and "+api.HeaderRun+" are required on every request")
	}
	if !haltedOK {
		if halted(s.Mode.Mode(r.Context())) {
			return ids, api.NewError(api.ReasonHalted, "kaddie is halted: no tool call is served")
		}
	}
	return ids, nil
}

// preflightUI is the preflight of kaddie-ui's routes. They serve a person, so
// they take no IDs and answer in Halted.
func (s *Server) preflightUI(r *http.Request) *api.Error {
	if _, err := s.Authn.Authenticate(r.Context(), r, authn.RouteUI); err != nil {
		return api.NewError(api.ReasonUnauthenticated, "unauthenticated")
	}
	return nil
}

func (s *Server) catalog(w http.ResponseWriter, r *http.Request) {
	ids, e := s.preflight(r, false)
	if e != nil {
		s.refuse(w, e)
		return
	}
	s.serveCatalog(w, r, ids)
}

func (s *Server) uiCatalog(w http.ResponseWriter, r *http.Request) {
	if e := s.preflightUI(r); e != nil {
		s.refuse(w, e)
		return
	}
	s.serveCatalog(w, r, api.IDs{})
}

func (s *Server) uiRepositories(w http.ResponseWriter, r *http.Request) {
	if e := s.preflightUI(r); e != nil {
		s.refuse(w, e)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.Limits.Timeout)
	defer cancel()
	rows, err := s.RepositoryHealth(ctx)
	if err != nil {
		s.refuseRepositories(ctx, w, err, api.IDs{})
		return
	}
	writeJSON(w, http.StatusOK, api.Repositories{CredentialsSecret: s.GitCredentialsSecret, ReadAt: s.Now().UTC(), Repositories: rows})
}

func (s *Server) serveCatalog(w http.ResponseWriter, r *http.Request, ids api.IDs) {
	cat := s.Catalog.Current().API()
	if s.Repositories != nil {
		ctx, cancel := context.WithTimeout(r.Context(), s.Limits.Timeout)
		defer cancel()
		registered, err := s.Repositories(ctx)
		if err != nil {
			s.refuseRepositories(ctx, w, err, ids)
			return
		}
		cat.Repositories = append(cat.Repositories, registered...)
	}
	writeJSON(w, http.StatusOK, cat)
}

func (s *Server) refuseRepositories(ctx context.Context, w http.ResponseWriter, err error, ids api.IDs) {
	e := s.toolError(ctx, err, s.Limits.Timeout)
	if e.Reason == api.ReasonInternal {
		// A failed read of the API server passes: the caller may retry.
		e = api.NewError(api.ReasonSourceUnavailable, "the registered repositories could not be read")
	}
	s.Log.Warn("listing the registered repositories failed", "sessionId", ids.Session, "runId", ids.Run, "reason", e.Reason)
	s.refuse(w, e)
}

func (s *Server) mode(w http.ResponseWriter, r *http.Request) {
	if _, e := s.preflight(r, true); e != nil {
		s.refuse(w, e)
		return
	}
	m, _ := s.Mode.Mode(r.Context())
	if halted(m, nil) {
		m = v1alpha1.ModeHalted
	}
	writeJSON(w, http.StatusOK, api.Mode{Mode: string(m), ObservedAt: s.Now().UTC()})
}

func (s *Server) proposals(w http.ResponseWriter, r *http.Request) {
	ids, e := s.preflight(r, false)
	if e != nil {
		s.refuse(w, e)
		return
	}
	q := r.URL.Query()
	session, run := q.Get("session"), q.Get("run")
	var by ProposalBy
	var id string
	switch {
	case session != "" && run == "":
		by, id = BySession, session
	case run != "" && session == "":
		by, id = ByRun, run
	default:
		s.refuse(w, api.NewError(api.ReasonInvalidArguments, "pass exactly one of session and run"))
		return
	}
	if !idPattern.MatchString(id) {
		s.refuse(w, api.NewError(api.ReasonInvalidArguments, "the "+string(by)+" ID is not valid"))
		return
	}
	if s.Proposals == nil {
		s.refuse(w, api.NewError(api.ReasonInternal, "proposals are not served"))
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), s.Limits.Timeout)
	defer cancel()
	out, err := s.Proposals.List(ctx, by, id)
	if err != nil {
		e := s.toolError(ctx, err, s.Limits.Timeout)
		s.Log.Warn("proposal list failed", "sessionId", ids.Session, "runId", ids.Run, "reason", e.Reason)
		s.refuse(w, e)
		return
	}
	writeJSON(w, http.StatusOK, out)
}

// halted is true for anything but Enabled and ExecutionPaused, and when the
// mode couldn't be read: the kill switch fails closed (§14.1).
func halted(m v1alpha1.Mode, _ error) bool {
	return m != v1alpha1.ModeEnabled && m != v1alpha1.ModeExecutionPaused
}

var errHalted = errors.New("halted")

// call is POST /v1/tools/{wireName}:call, §10.2 steps 1 to 11.
func (s *Server) call(w http.ResponseWriter, r *http.Request) {
	start := s.Now()
	rec := callRecord{tool: "unknown"}
	finish := func(e *api.Error, outcome string) {
		rec.dur = s.Now().Sub(start)
		if e != nil {
			e = s.redactError(e)
			rec.reason = e.Reason
			s.Metrics.Rejected.WithLabelValues(rec.source, e.Reason).Inc()
			if e.Reason == api.ReasonForbidden {
				s.Metrics.ReadsForbidden.WithLabelValues(cmp.Or(e.Resource, "unknown")).Inc()
			}
		}
		rec.outcome = outcome
		s.Metrics.Calls.WithLabelValues(rec.source, rec.tool, outcome).Inc()
		s.Metrics.Duration.WithLabelValues(rec.source).Observe(rec.dur.Seconds())
		s.logCall(rec)
		if e != nil {
			writeError(w, e)
		}
	}

	ids, e := s.preflight(r, false)
	rec.ids = ids
	if e != nil {
		finish(e, OutcomeRefused)
		return
	}
	wire, ok := strings.CutSuffix(r.PathValue("call"), api.PathCallSuffix)
	if !ok || wire == "" {
		finish(api.NewError(api.ReasonUnknownTool, "no such route"), OutcomeRefused)
		return
	}
	entry, err := s.Catalog.Resolve(wire)
	if err != nil {
		finish(api.NewError(api.ReasonUnknownTool, "no tool named "+quote(wire)), OutcomeRefused)
		return
	}
	rec.tool, rec.source = entry.Def.DisplayName, entry.Def.Source

	body, err := io.ReadAll(http.MaxBytesReader(w, r.Body, api.MaxRequestBytes))
	if err != nil {
		finish(api.NewError(api.ReasonInvalidArguments, "the request body is unreadable or over "+itoa(api.MaxRequestBytes)+" bytes"), OutcomeRefused)
		return
	}
	var req api.CallRequest
	dec := json.NewDecoder(bytes.NewReader(body))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		finish(api.NewError(api.ReasonInvalidArguments, `the body must be {"arguments": {...}}`), OutcomeRefused)
		return
	}
	sum := sha256.Sum256(req.Arguments)
	rec.argsLen, rec.argsSHA = len(req.Arguments), hex.EncodeToString(sum[:])
	maxArgs := s.Limits.MaxArgumentBytes
	if entry.MaxArgumentBytes > 0 {
		maxArgs = entry.MaxArgumentBytes
	}
	if err := entry.Schema.Validate(req.Arguments, maxArgs); err != nil {
		finish(api.NewError(api.ReasonInvalidArguments, err.Error()), OutcomeRefused)
		return
	}

	ctx, cancel := context.WithCancelCause(r.Context())
	defer cancel(nil)
	timeout := cmp.Or(entry.Timeout, s.Limits.Timeout)
	ctx, stop := context.WithTimeout(ctx, timeout)
	defer stop()
	go s.watchHalt(ctx, cancel)

	res, err := entry.Handle(ctx, catalog.Call{Session: ids.Session, Run: ids.Run, Args: req.Arguments})
	if err != nil {
		if errors.Is(context.Cause(ctx), errHalted) {
			finish(api.NewError(api.ReasonHalted, "kaddie was halted while this call ran: it was cancelled"), OutcomeInterrupted)
			return
		}
		finish(s.toolError(ctx, err, timeout), OutcomeError)
		return
	}

	content, omitted := res.Content, 0
	if !isProposalCreated(entry.Def, res) {
		content, omitted = result.Truncate(res.Content, cmp.Or(entry.MaxResultBytes, s.Limits.MaxResultBytes))
	}
	out := api.CallResult{
		Source: entry.Def.Source, Tool: entry.Def.DisplayName, ContentType: res.ContentType,
		Truncated: omitted > 0, OmittedBytes: omitted, Content: content, Attribution: res.Attribution,
	}
	rec.bytes, rec.truncated, rec.attr = len(content), omitted > 0, res.Attribution
	if omitted > 0 {
		s.Metrics.Truncated.WithLabelValues(rec.source, rec.tool).Inc()
	}
	finish(nil, OutcomeOk)
	writeJSON(w, http.StatusOK, out)
}

// watchHalt cancels a call's context when the mode becomes Halted, so a call
// in flight doesn't outlive the switch (§14.1, TT11). The switch is a watch
// plus a cached read, so polling it is cheap.
func (s *Server) watchHalt(ctx context.Context, cancel context.CancelCauseFunc) {
	t := time.NewTicker(haltPoll)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if halted(s.Mode.Mode(context.WithoutCancel(ctx))) {
				cancel(errHalted)
				return
			}
		}
	}
}

func (s *Server) toolError(ctx context.Context, err error, timeout time.Duration) *api.Error {
	var ae *api.Error
	switch {
	case errors.As(err, &ae):
		cp := *ae
		if cp.Reason != api.ReasonHTTPStatus { // its creator sets Retryable: 5xx is, 4xx isn't
			_, cp.Retryable = api.Status(cp.Reason)
		}
		return &cp
	case errors.Is(err, redact.ErrRedactionFailed):
		return api.NewError(api.ReasonRedactionFailed, "redaction failed: nothing from this read was returned")
	case errors.Is(err, context.DeadlineExceeded), errors.Is(ctx.Err(), context.DeadlineExceeded):
		return api.NewError(api.ReasonTimeout, "the call took longer than "+timeout.String())
	}
	s.logInternal(err)
	return api.NewError(api.ReasonInternal, "internal error")
}

// logInternal logs an unexpected error's text, after redaction: kaddie-tools'
// own logs never hold an unredacted read (base §10.3).
func (s *Server) logInternal(err error) {
	text, rerr := s.Redactor.RedactText(context.Background(), err.Error())
	if rerr != nil {
		text = "(redaction failed)"
	}
	s.Log.Error("internal error", "error", text)
}

// redactError is §13.3's last word on a message: whatever a read or a
// validation message echoes passes RedactText, and a failure replaces the
// whole error (fail closed).
func (s *Server) redactError(e *api.Error) *api.Error {
	switch e.Reason {
	case api.ReasonUnauthenticated, api.ReasonMissingIDs, api.ReasonHalted, api.ReasonRedactionFailed:
		return e
	}
	ctx := context.Background()
	msg, err := s.Redactor.RedactText(ctx, e.Message)
	if err != nil {
		s.Metrics.PayloadsDropped.Inc()
		return api.NewError(api.ReasonRedactionFailed, "redaction failed: nothing from this read was returned")
	}
	cp := *e
	cp.Message = msg
	return &cp
}

func (s *Server) refuse(w http.ResponseWriter, e *api.Error) {
	e = s.redactError(e)
	s.Metrics.Rejected.WithLabelValues("", e.Reason).Inc()
	writeError(w, e)
}

func writeError(w http.ResponseWriter, e *api.Error) {
	status, _ := api.Status(e.Reason)
	if secs, ok := e.Details["retryAfterSeconds"]; ok {
		w.Header().Set("Retry-After", itoa(toInt(secs)))
	}
	writeJSON(w, status, api.ErrorBody{Error: *e})
}

func toInt(v any) int {
	switch n := v.(type) {
	case int:
		return n
	case int32:
		return int(n)
	case int64:
		return int(n)
	case float64:
		return int(n)
	}
	return 1
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	enc := json.NewEncoder(w)
	enc.SetEscapeHTML(false)
	_ = enc.Encode(v)
}

func isProposalCreated(def api.ToolDef, res catalog.Result) bool {
	return def.Kind == api.KindBuiltin && def.Source == "" && res.ContentType == api.ContentTypeProposalCreated
}
