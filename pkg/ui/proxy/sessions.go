package proxy

import (
	"bufio"
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"regexp"
	"strings"

	kauthn "github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
	"github.com/kaddieorg/kaddie/pkg/ui/upstream"
)

const (
	apiSessionsPrefix = "/api/sessions"
	v1SessionsPrefix  = "/v1/sessions"

	apiTriggerInstancesPrefix = "/api/trigger-instances"
	v1TriggerInstancesPrefix  = "/v1/trigger-instances"
	maxSessionsBody           = 1 << 20
	maxRejectionBody          = 4 << 10

	// OutcomeAssertionRejected is the kaddie_ui_auth_total outcome (ui §4.5).
	OutcomeAssertionRejected = "AssertionRejected"
)

var sessionsHeaders = []string{"Accept", "Content-Type", "Last-Event-ID"}

var reasonToken = regexp.MustCompile(`^[a-z0-9_]{1,64}$`)

func (p *Proxy) handleSessions(w http.ResponseWriter, r *http.Request) {
	suffix := strings.TrimPrefix(r.URL.EscapedPath(), apiSessionsPrefix)
	p.forwardToSessions(w, r, v1SessionsPrefix+suffix, r.URL.RawQuery)
}

// handleTriggerInstances serves GET /api/triggers/{name}/instances. The trigger
// in the path wins over any trigger the browser put in the query.
func (p *Proxy) handleTriggerInstances(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	q.Set("trigger", r.PathValue("name"))
	p.forwardToSessions(w, r, v1TriggerInstancesPrefix, q.Encode())
}

// handleTriggerInstance serves GET /api/trigger-instances/{id}.
func (p *Proxy) handleTriggerInstance(w http.ResponseWriter, r *http.Request) {
	suffix := strings.TrimPrefix(r.URL.EscapedPath(), apiTriggerInstancesPrefix)
	p.forwardToSessions(w, r, v1TriggerInstancesPrefix+suffix, r.URL.RawQuery)
}

func (p *Proxy) forwardToSessions(w http.ResponseWriter, r *http.Request, path, rawQuery string) {
	viewer, ok := p.d.Reviewer.Authenticate(w, r)
	if !ok {
		return
	}
	token, err := p.d.Token.Token()
	if err != nil {
		p.d.Log.Error("kaddie-ui's token for kaddie-sessions is unavailable", "reason", server.CodeUpstreamError, "cause", err.Error())
		server.WriteError(w, r, http.StatusBadGateway, server.CodeUpstreamError, "kaddie-ui's own token for kaddie-sessions is unavailable")
		return
	}
	assertion, err := kauthn.EncodeAssertion(viewer.Identity)
	if err != nil {
		server.WriteError(w, r, http.StatusBadGateway, server.CodeUpstreamError, "your identity is too large to assert to kaddie-sessions")
		return
	}

	out, err := p.sessionsRequest(w, r, path, rawQuery, token, assertion)
	if err != nil {
		server.WriteError(w, r, http.StatusBadGateway, server.CodeUpstreamError, "the request could not be built")
		return
	}
	server.Annotate(r).Upstream = "sessions"
	p.d.Metrics.Assertions.Inc()
	resp, err := p.client.Do(out) //nolint:gosec // G704: the host is the operator-configured sessionsURL; only the path and query come from the request.
	if err != nil {
		if clientGone(err) {
			return
		}
		p.d.Log.Warn("kaddie-sessions request failed", "reason", server.CodeUpstreamError, "cause", upstream.FailureCause(err))
		server.WriteError(w, r, http.StatusBadGateway, server.CodeUpstreamError, "kaddie-sessions could not be reached")
		return
	}
	defer resp.Body.Close()

	if resp.StatusCode == http.StatusUnauthorized {
		p.assertionRejected(w, r, resp)
		return
	}
	dropHopByHop(resp.Header)
	h := w.Header()
	for k, v := range resp.Header {
		h[k] = v
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		p.relayEvents(w, r, resp)
		return
	}
	w.WriteHeader(resp.StatusCode)
	_, _ = io.Copy(w, resp.Body)
}

func (p *Proxy) sessionsRequest(w http.ResponseWriter, r *http.Request, path, rawQuery, token, assertion string) (*http.Request, error) {
	u := p.sessions.Scheme + "://" + p.sessions.Host + path
	if rawQuery != "" {
		u += "?" + rawQuery
	}
	var body io.Reader = http.NoBody
	if r.Body != nil && r.ContentLength != 0 {
		body = http.MaxBytesReader(w, r.Body, maxSessionsBody)
	}
	out, err := http.NewRequestWithContext(r.Context(), r.Method, u, body) //nolint:gosec // G704: the host is the operator-configured sessionsURL; only the path and query come from the request.
	if err != nil {
		return nil, err
	}
	if body != http.NoBody {
		out.ContentLength = r.ContentLength
	}
	copyHeaders(out.Header, r.Header, sessionsHeaders...)
	out.Header.Set("Authorization", "Bearer "+token)
	out.Header.Set(kauthn.AssertionHeader, assertion)
	out.Header.Set("User-Agent", "kaddie-ui/"+p.d.Version)
	return out, nil
}

func (p *Proxy) assertionRejected(w http.ResponseWriter, r *http.Request, resp *http.Response) {
	reason := rejectionReason(resp.Body)
	p.d.Metrics.Auth.WithLabelValues(OutcomeAssertionRejected).Inc()
	p.d.Log.Warn("kaddie-sessions refused kaddie-ui's identity assertion",
		"reason", server.CodeAssertionRejected, "sessionsReason", reason)
	msg := "kaddie-sessions refused kaddie-ui's identity assertion"
	if reason != "" {
		msg += " (" + reason + ")"
	}
	msg += ": kaddie-ui's token is probably projected with the wrong audience or the pod runs under another ServiceAccount"
	server.WriteError(w, r, http.StatusBadGateway, server.CodeAssertionRejected, msg)
}

func rejectionReason(body io.Reader) string {
	raw, _ := io.ReadAll(io.LimitReader(body, maxRejectionBody))
	var env struct {
		Error struct {
			Message string `json:"message"`
		} `json:"error"`
	}
	if json.Unmarshal(raw, &env) != nil {
		return ""
	}
	_, reason, ok := strings.Cut(env.Error.Message, ": ")
	if ok && reasonToken.MatchString(reason) {
		return reason
	}
	return ""
}

func (p *Proxy) relayEvents(w http.ResponseWriter, r *http.Request, resp *http.Response) {
	if strings.HasSuffix(r.URL.Path, "/follow") {
		p.d.Metrics.FollowStreamsActive.Inc()
		defer p.d.Metrics.FollowStreamsActive.Dec()
	}
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(resp.StatusCode)
	rc := http.NewResponseController(w)
	if err := rc.Flush(); err != nil && !errors.Is(err, http.ErrNotSupported) {
		return
	}
	br := bufio.NewReader(resp.Body)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			if _, werr := w.Write(line); werr != nil {
				return
			}
			if isBoundary(line) {
				if ferr := rc.Flush(); ferr != nil && !errors.Is(ferr, http.ErrNotSupported) {
					return
				}
			}
		}
		if err != nil {
			_ = rc.Flush()
			return
		}
	}
}

// isBoundary reports whether line ends an event (a blank line) or is a comment.
func isBoundary(line []byte) bool {
	return len(bytes.TrimRight(line, "\r\n")) == 0 || line[0] == ':'
}
