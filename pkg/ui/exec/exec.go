// Package exec previews, executes and dismisses Api proposals, and previews,
// approves and dismisses Git proposals, as the viewer. Every kube call carries the viewer's own bearer token and a
// kaddie-ui User-Agent; kaddie-ui has no identity of its own and never
// impersonates (U1, base §7.1). What the operator saw is what runs (U3): an
// execution recomputes the preview and writes nothing unless the preview hash
// is the one the operator confirmed.
package exec

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/discovery"

	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
	"github.com/kaddieorg/kaddie/pkg/version"
)

// Deps is everything the handlers receive from pkg/ui/app.
type Deps struct {
	Log     *slog.Logger
	Metrics *server.Metrics
	// KubeAPIServer and KubeCAFile are where the viewer's calls go.
	KubeAPIServer         string
	KubeCAFile            string
	MaxConcurrentPreviews int
	ProposalExpirySeconds int64

	// Transport replaces the TLS transport built from KubeCAFile; the
	// viewer's token is still added around it.
	Transport http.RoundTripper
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

const defaultMaxPreviews = 8

const maxBodyBytes = 64 << 10

type Engine struct {
	d     Deps
	now   func() time.Time
	slots limiter
	disco *discoveryCache
	// schemasFor builds a session's schema provider; tests replace it.
	schemasFor func(discovery.DiscoveryInterface) schema.Provider

	transportOnce sync.Once
	transport     http.RoundTripper
	transportErr  error
}

func New(d Deps) *Engine {
	e := &Engine{d: d, now: d.Now, schemasFor: schema.Live}
	if e.now == nil {
		e.now = time.Now
	}
	if e.d.Log == nil {
		e.d.Log = slog.New(slog.NewTextHandler(io.Discard, nil))
	}
	n := d.MaxConcurrentPreviews
	if n <= 0 {
		n = defaultMaxPreviews
	}
	e.slots = newLimiter(n)
	e.disco = newDiscoveryCache(e.now)
	return e
}

// Routes registers this package's routes of Appendix A on mux.
func (e *Engine) Routes(mux *http.ServeMux) {
	mux.HandleFunc("GET /api/proposals", e.list)
	mux.HandleFunc("GET /api/proposals/{name}", e.get)
	mux.HandleFunc("POST /api/proposals/{name}/preview", e.preview)
	mux.HandleFunc("POST /api/proposals/{name}/execute", e.execute)
	mux.HandleFunc("POST /api/proposals/{name}/approve", e.approve)
	mux.HandleFunc("POST /api/proposals/{name}/dismiss", e.dismiss)
	mux.HandleFunc("POST /api/scope/preview", e.scopePreview)
	mux.HandleFunc("GET /api/resources/{group}/{version}/{resource}/{namespace}/{name}/graph", e.graph)
	mux.HandleFunc("GET /api/policy/builtins", e.builtins)
	mux.HandleFunc("POST /api/policy/simulate", e.simulate)
}

func (e *Engine) expiry() time.Duration {
	return time.Duration(e.d.ProposalExpirySeconds) * time.Second
}

func (e *Engine) baseTransport() (http.RoundTripper, error) {
	e.transportOnce.Do(func() {
		if e.d.Transport != nil {
			e.transport = e.d.Transport
			return
		}
		tr := http.DefaultTransport.(*http.Transport).Clone()
		conf := &tls.Config{MinVersion: tls.VersionTLS12}
		if e.d.KubeCAFile != "" {
			pem, err := os.ReadFile(e.d.KubeCAFile) //nolint:gosec // G703: the path is the --kube-ca-file flag, set by the operator.
			if err != nil {
				e.transportErr = fmt.Errorf("reading the kube CA: %w", err)
				return
			}
			pool := x509.NewCertPool()
			if !pool.AppendCertsFromPEM(pem) {
				e.transportErr = errors.New("the kube CA file holds no certificate")
				return
			}
			conf.RootCAs = pool
		}
		tr.TLSClientConfig = conf
		e.transport = tr
	})
	return e.transport, e.transportErr
}

type session struct {
	e       *Engine
	token   string
	kube    *kube
	disc    discovery.DiscoveryInterface
	schemas schema.Provider
}

func userAgent() string { return "kaddie-ui/" + version.Version }

func (e *Engine) newSession(token, userAgentSuffix string) (*session, error) {
	tr, err := e.baseTransport()
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errUnavailable, err)
	}
	ua := userAgent()
	if userAgentSuffix != "" {
		ua += " " + userAgentSuffix
	}
	k, err := newKube(e.d.KubeAPIServer, tr, token, ua)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errUnavailable, err)
	}
	k.onMode = e.d.Metrics.SetMode
	dc, err := discovery.NewDiscoveryClientForConfigAndClient(k.cfg, k.hc)
	if err != nil {
		return nil, fmt.Errorf("%w: %w", errUnavailable, err)
	}
	disc := e.disco.through(dc)
	return &session{e: e, token: token, kube: k, disc: disc, schemas: e.schemasFor(disc)}, nil
}

func (s *session) withProposalAgent(uid string) (*session, error) {
	return s.e.newSession(s.token, "kaddie-proposal/"+uid)
}

func bearer(r *http.Request) (string, bool) {
	scheme, token, ok := strings.Cut(r.Header.Get("Authorization"), " ")
	token = strings.TrimSpace(token)
	if !ok || !strings.EqualFold(scheme, "Bearer") || token == "" {
		return "", false
	}
	return token, true
}

func (e *Engine) begin(w http.ResponseWriter, r *http.Request) (name string, s *session, ok bool) {
	name = r.PathValue("name")
	if len(validation.IsDNS1123Subdomain(name)) > 0 {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "the proposal name is not a valid name")
		return "", nil, false
	}
	s, ok = e.viewerSession(w, r)
	return name, s, ok
}

func (e *Engine) viewerSession(w http.ResponseWriter, r *http.Request) (*session, bool) {
	token, has := bearer(r)
	if !has {
		server.WriteError(w, r, http.StatusUnauthorized, server.CodeUnauthenticated, "a kube token is required")
		return nil, false
	}
	s, err := e.newSession(token, "")
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return nil, false
	}
	server.Annotate(r).Upstream = "kube"
	return s, true
}

const codeForbidden = "Forbidden"

func (e *Engine) fail(w http.ResponseWriter, r *http.Request, err error, code string) {
	switch {
	case errors.Is(err, errUnauthenticated):
		server.WriteError(w, r, http.StatusUnauthorized, server.CodeUnauthenticated, "the kube-apiserver does not accept your token; sign in again")
	case errors.Is(err, errNotFound):
		server.WriteError(w, r, http.StatusNotFound, server.CodeNotFound, "no such proposal")
	case errors.Is(err, errBadPage):
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "the continue token is not valid any more; list again from the start")
	case errors.Is(err, errForbidden):
		server.WriteError(w, r, http.StatusForbidden, codeForbidden, "you are not allowed to read this proposal")
	case errors.Is(err, context.Canceled):
		server.WriteError(w, r, http.StatusServiceUnavailable, code, "the request was cancelled")
	default:
		server.WriteError(w, r, http.StatusBadGateway, code, truncate(err.Error(), 300))
	}
}

func readBody(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBodyBytes))
	if err := dec.Decode(v); err != nil {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "the request body is not the expected JSON")
		return false
	}
	return true
}

type limiter chan struct{}

func newLimiter(n int) limiter { return make(limiter, n) }

func (l limiter) acquire(ctx context.Context) error {
	select {
	case l <- struct{}{}:
		return nil
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (l limiter) release() { <-l }
