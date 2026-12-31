// Package proxy is the allowlisted kube proxy, the kaddie-sessions proxy
// (T6.2) and the two reads kaddie-ui passes on from kaddie-tools. The
// kube proxy forwards the viewer's own token to the kube-apiserver and nothing
// it does not allow. The sessions proxy never forwards that
// token: it reviews it, then calls kaddie-sessions with kaddie-ui's own
// projected token and the viewer's identity assertion. The kaddie-tools reads
// go out with another projected token and nothing of the viewer's.
package proxy

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/url"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/ui/authn"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
	"github.com/kaddieorg/kaddie/pkg/ui/upstream"
)

// Deps is everything the handlers receive from pkg/ui/app.
type Deps struct {
	Log      *slog.Logger
	Metrics  *server.Metrics
	Version  string
	Reviewer *authn.Reviewer
	// KubeAPIServer and KubeTransport are the upstream of /api/k8s.
	KubeAPIServer string
	KubeTransport http.RoundTripper
	// SessionsURL and SessionsTransport reach kaddie-sessions; Token is
	// kaddie-ui's own projected token for it.
	SessionsURL       string
	SessionsTransport http.RoundTripper
	Token             *upstream.TokenFile
	// ToolsURL, ToolsTransport and ToolsToken are the same for kaddie-tools.
	ToolsURL       string
	ToolsTransport http.RoundTripper
	ToolsToken     *upstream.TokenFile
}

type Proxy struct {
	d        Deps
	kube     *url.URL
	sessions *url.URL
	tools    *url.URL
	// client calls kaddie-sessions, toolsClient kaddie-tools.
	client      *http.Client
	toolsClient *http.Client
}

// New builds the proxy. It fails when an upstream's address is not an absolute
// http(s) URL.
func New(d Deps) (*Proxy, error) {
	kube, err := parseUpstream("kube-apiserver", d.KubeAPIServer)
	if err != nil {
		return nil, err
	}
	sessions, err := parseUpstream("kaddie-sessions", d.SessionsURL)
	if err != nil {
		return nil, err
	}
	tools, err := parseUpstream("kaddie-tools", d.ToolsURL)
	if err != nil {
		return nil, err
	}
	return &Proxy{
		d: d, kube: kube, sessions: sessions, tools: tools,
		client:      d.client(d.SessionsTransport, "sessions"),
		toolsClient: d.client(d.ToolsTransport, "tools"),
	}, nil
}

func (d Deps) client(rt http.RoundTripper, label string) *http.Client {
	if d.Metrics != nil {
		rt = upstream.Timed(rt, d.Metrics.UpstreamLatency.WithLabelValues(label))
	}
	return &http.Client{Transport: rt, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
}

func parseUpstream(name, raw string) (*url.URL, error) {
	u, err := url.Parse(strings.TrimRight(raw, "/"))
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" {
		return nil, fmt.Errorf("the %s address %q must be an absolute http(s) URL", name, raw)
	}
	return u, nil
}

// Routes registers this package's routes of Appendix A on mux.
func (p *Proxy) Routes(mux *http.ServeMux) {
	mux.HandleFunc("/api/k8s/{path...}", p.handleKube)
	mux.HandleFunc("GET /api/sessions", p.handleSessions)
	mux.HandleFunc("POST /api/sessions", p.handleSessions)
	mux.HandleFunc("GET /api/sessions/{id}", p.handleSessions)
	mux.HandleFunc("DELETE /api/sessions/{id}", p.handleSessions)
	mux.HandleFunc("GET /api/sessions/{id}/follow", p.handleSessions)
	mux.HandleFunc("POST /api/sessions/{id}/messages", p.handleSessions)
	mux.HandleFunc("GET /api/triggers/{name}/instances", p.handleTriggerInstances)
	mux.HandleFunc("GET /api/trigger-instances/{id}", p.handleTriggerInstance)
	mux.HandleFunc("GET /api/tools", p.handleTools(api.PathUICatalog))
	mux.HandleFunc("GET /api/repositories", p.handleTools(api.PathUIRepositories))
}

// hopByHop are the headers a proxy must not forward (RFC 9110 §7.6.1).
var hopByHop = []string{
	"Connection", "Proxy-Connection", "Keep-Alive", "Proxy-Authenticate", "Proxy-Authorization",
	"Te", "Trailer", "Transfer-Encoding", "Upgrade",
}

func dropHopByHop(h http.Header) {
	for _, v := range h.Values("Connection") {
		for _, name := range strings.Split(v, ",") {
			if name = strings.TrimSpace(name); name != "" {
				h.Del(name)
			}
		}
	}
	for _, name := range hopByHop {
		h.Del(name)
	}
}

func copyHeaders(out, in http.Header, names ...string) {
	for _, n := range names {
		if v := in.Values(n); len(v) > 0 {
			out[http.CanonicalHeaderKey(n)] = append([]string(nil), v...)
		}
	}
}

func clientGone(err error) bool {
	return errors.Is(err, context.Canceled)
}
