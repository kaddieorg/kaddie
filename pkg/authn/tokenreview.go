package authn

import (
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"log/slog"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"time"
)

// FailureTTL is how long a rejected token's review is remembered, to blunt
// floods of bad tokens.
const FailureTTL = 5 * time.Second

// TokenStatus is the part of a TokenReview's status the authenticator reads.
type TokenStatus struct {
	Authenticated bool
	Username      string
	Audiences     []string
}

// TokenReviewer asks the kube-apiserver to validate token for audiences. An
// error means the review could not be made, not that the token is bad.
type TokenReviewer interface {
	Review(ctx context.Context, token string, audiences []string) (TokenStatus, error)
}

type AuthenticatorConfig struct {
	Reviewer TokenReviewer
	// Audience is the token audience this server accepts: Audience
	// (kaddie-sessions) when empty, ToolsAudience for kaddie-tools.
	Audience string
	// TTL is caches.tokenReviewTTL; a success is cached for min(TTL, the
	// token's remaining life).
	TTL     time.Duration
	Now     func() time.Time
	Metrics *Metrics
	Log     *slog.Logger
}

type Authenticator struct {
	cfg   AuthenticatorConfig
	now   func() time.Time
	audit audit
	cache ttlCache[tokenVerdict]
}

type tokenVerdict struct {
	caller Caller
	reason string
	kind   error
}

func NewAuthenticator(cfg AuthenticatorConfig) *Authenticator {
	cfg.Metrics = orMetrics(cfg.Metrics)
	if cfg.Audience == "" {
		cfg.Audience = Audience
	}
	return &Authenticator{cfg: cfg, now: orNow(cfg.Now), audit: newAudit(cfg.Log)}
}

// Authenticate identifies the caller of r and, on a human route, the human
// the caller vouches for. Errors satisfy errors.Is against ErrUnauthenticated,
// ErrForbidden or ErrAuthorizerUnavailable and carry only a reason code.
func (a *Authenticator) Authenticate(ctx context.Context, r *http.Request, route RouteClass) (Principal, error) {
	token, reason := bearerToken(r)
	if reason != "" {
		return Principal{}, a.fail(MethodToken, reason, ErrUnauthenticated)
	}
	v, err := a.verdict(ctx, token)
	if err != nil {
		return Principal{}, err
	}
	if v.kind != nil {
		return Principal{}, a.fail(MethodToken, v.reason, v.kind)
	}
	a.cfg.Metrics.Count(MethodToken, OutcomeOK)

	assertions := r.Header.Values(AssertionHeader)
	if len(assertions) > 0 && v.caller != CallerUI {
		return Principal{}, a.fail(MethodAssertion, "assertion_from_"+v.caller.String(), ErrForbidden)
	}
	switch route {
	case RouteAgent:
		if v.caller != CallerAgent {
			return Principal{}, a.fail(MethodToken, "agent_route_called_by_"+v.caller.String(), ErrForbidden)
		}
		return Principal{Caller: CallerAgent}, nil
	case RouteHuman:
		if v.caller != CallerUI {
			return Principal{}, a.fail(MethodToken, "human_route_called_by_"+v.caller.String(), ErrForbidden)
		}
	case RouteUI:
		if v.caller != CallerUI {
			return Principal{}, a.fail(MethodToken, "ui_route_called_by_"+v.caller.String(), ErrForbidden)
		}
		return Principal{Caller: CallerUI}, nil
	default:
		return Principal{}, a.fail(MethodToken, "unknown_route_class", ErrForbidden)
	}
	if len(assertions) != 1 {
		reason := "assertion_missing"
		if len(assertions) > 1 {
			reason = "assertion_repeated"
		}
		return Principal{}, a.fail(MethodAssertion, reason, ErrUnauthenticated)
	}
	id, err := DecodeAssertion(assertions[0])
	if err != nil {
		return Principal{}, a.fail(MethodAssertion, "assertion_invalid", ErrUnauthenticated)
	}
	a.cfg.Metrics.Count(MethodAssertion, OutcomeOK)
	return Principal{Caller: CallerUI, Human: &id}, nil
}

func (a *Authenticator) fail(method, reason string, kind error) error {
	err := reject(kind, reason)
	a.cfg.Metrics.Count(method, OutcomeRejected)
	a.audit.rejected(method, reason, err)
	return err
}

func (a *Authenticator) verdict(ctx context.Context, token string) (tokenVerdict, error) {
	key := sha256.Sum256([]byte(token))
	now := a.now()
	if v, ok := a.cache.get(key, now); ok {
		return v, nil
	}
	st, err := a.cfg.Reviewer.Review(ctx, token, []string{a.cfg.Audience})
	if err != nil {
		a.cfg.Metrics.Count(MethodToken, OutcomeUnavailable)
		e := reject(ErrAuthorizerUnavailable, "token_review_failed")
		a.audit.rejected(MethodToken, "token_review_failed", e)
		return tokenVerdict{}, e
	}
	v := classify(st, a.cfg.Audience)
	ttl := FailureTTL
	if v.kind == nil {
		ttl = min(a.cfg.TTL, unverifiedRemainingLife(token, now))
	}
	a.cache.put(key, v, ttl, now)
	return v, nil
}

func classify(st TokenStatus, audience string) tokenVerdict {
	switch {
	case !st.Authenticated:
		return tokenVerdict{reason: "token_not_authenticated", kind: ErrUnauthenticated}
	case !slices.Contains(st.Audiences, audience):
		return tokenVerdict{reason: "wrong_audience", kind: ErrUnauthenticated}
	case st.Username == AgentUsername:
		return tokenVerdict{caller: CallerAgent}
	case st.Username == UIUsername:
		return tokenVerdict{caller: CallerUI}
	}
	return tokenVerdict{reason: "unknown_caller", kind: ErrUnauthenticated}
}

var queryCredentials = []string{"access_token", "token", "bearer_token", "id_token"}

func bearerToken(r *http.Request) (token, reason string) {
	for _, h := range []string{"Proxy-Authorization", "Cookie"} {
		if len(r.Header.Values(h)) > 0 {
			return "", "other_credential"
		}
	}
	q, _ := url.ParseQuery(r.URL.RawQuery)
	for _, k := range queryCredentials {
		if q.Has(k) {
			return "", "query_credential"
		}
	}
	auth := r.Header.Values("Authorization")
	switch len(auth) {
	case 0:
		return "", "credential_missing"
	case 1:
	default:
		return "", "credential_repeated"
	}
	scheme, tok, ok := strings.Cut(auth[0], " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return "", "not_bearer"
	}
	if tok == "" || strings.ContainsAny(tok, " \t,") {
		return "", "bearer_malformed"
	}
	return tok, ""
}

func unverifiedRemainingLife(token string, now time.Time) time.Duration {
	parts := strings.Split(token, ".")
	if len(parts) != 3 {
		return 0
	}
	payload, err := base64.RawURLEncoding.DecodeString(strings.TrimRight(parts[1], "="))
	if err != nil {
		return 0
	}
	var claims struct {
		Exp json.Number `json:"exp"`
	}
	if json.Unmarshal(payload, &claims) != nil {
		return 0
	}
	exp, err := claims.Exp.Float64()
	if err != nil {
		return 0
	}
	return time.Unix(int64(exp), 0).Sub(now)
}
