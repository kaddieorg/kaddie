package authn

import (
	"errors"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

type authFixture struct {
	rev   *FakeTokenReviewer
	clk   *clock
	m     *Metrics
	log   *logSink
	auth  *Authenticator
	agent string
	ui    string
}

func newAuthFixture(t *testing.T) *authFixture {
	t.Helper()
	f := &authFixture{
		rev:   &FakeTokenReviewer{Tokens: map[string]TokenStatus{}},
		clk:   newClock(),
		m:     NewMetrics(),
		log:   &logSink{},
		agent: jwtExp("agent", t0.Add(time.Hour)),
		ui:    jwtExp("ui", t0.Add(time.Hour)),
	}
	f.rev.Tokens[f.agent] = status(AgentUsername)
	f.rev.Tokens[f.ui] = status(UIUsername)
	f.auth = NewAuthenticator(AuthenticatorConfig{Reviewer: f.rev, TTL: time.Minute, Now: f.clk.Now, Metrics: f.m, Log: f.log.logger()})
	return f
}

var alice = Identity{Username: "oidc:alice@example.com", UID: "1", Groups: []string{"oidc:sre"}, Extra: map[string][]string{}}

func (f *authFixture) human(t *testing.T, headers ...string) (Principal, error) {
	t.Helper()
	return f.auth.Authenticate(t.Context(), request(t, "/v1/sessions", headers...), RouteHuman)
}

func (f *authFixture) agentCall(t *testing.T, headers ...string) (Principal, error) {
	t.Helper()
	return f.auth.Authenticate(t.Context(), request(t, "/v1/agent/claim", headers...), RouteAgent)
}

func TestHT3_OnlyAudienceBoundAgentAndUITokensAuthenticate(t *testing.T) {
	f := newAuthFixture(t)
	f.rev.Tokens["default-audience-sa-token"] = TokenStatus{}
	f.rev.Tokens["kaddie-tools-audience-token"] = TokenStatus{}
	f.rev.Tokens["human-kube-token"] = TokenStatus{}
	f.rev.Tokens["other-sa-right-audience"] = status("system:serviceaccount:kaddie-system:kaddie-tools")
	f.rev.Tokens["other-ns-agent"] = status("system:serviceaccount:other:kaddie-agent")
	f.rev.Tokens["human-right-audience"] = status("oidc:alice@example.com")
	f.rev.Tokens["agent-wrong-audience-echoed"] = TokenStatus{Authenticated: true, Username: AgentUsername, Audiences: []string{"https://kubernetes.default.svc"}}

	for _, tok := range []string{
		"default-audience-sa-token", "kaddie-tools-audience-token", "human-kube-token",
		"other-sa-right-audience", "other-ns-agent", "human-right-audience", "agent-wrong-audience-echoed",
		"never-seen-token",
	} {
		for _, route := range []RouteClass{RouteAgent, RouteHuman} {
			r := request(t, "/v1/x", "Authorization", bearer(tok), AssertionHeader, assertionFor(t, alice))
			if _, err := f.auth.Authenticate(t.Context(), r, route); !errors.Is(err, ErrUnauthenticated) {
				t.Errorf("token %q route %d: err = %v, want ErrUnauthenticated", tok, route, err)
			}
		}
	}
	for _, c := range f.rev.Calls() {
		if !slices.Equal(c.Audiences, []string{"kaddie-sessions"}) {
			t.Fatalf("TokenReview audiences = %v, want [kaddie-sessions]", c.Audiences)
		}
	}

	if p, err := f.agentCall(t, "Authorization", bearer(f.agent)); err != nil || p.Caller != CallerAgent || p.Human != nil {
		t.Errorf("kaddie-agent token: %+v, %v", p, err)
	}
	p, err := f.human(t, "Authorization", bearer(f.ui), AssertionHeader, assertionFor(t, alice))
	if err != nil || p.Caller != CallerUI || p.Human == nil || p.Human.Username != alice.Username {
		t.Errorf("kaddie-ui token with assertion: %+v, %v", p, err)
	}
}

func TestHT14_AssertionMisuseIsRejectedAndCounted(t *testing.T) {
	one := func(t *testing.T) []string { return []string{assertionFor(t, alice)} }
	none := func(*testing.T) []string { return nil }
	agent := func(f *authFixture) string { return f.agent }
	ui := func(f *authFixture) string { return f.ui }
	cases := []struct {
		name       string
		route      RouteClass
		token      func(*authFixture) string
		assertion  func(*testing.T) []string
		want       error
		method     string
		wantReason string
	}{
		{"assertion from kaddie-agent on a human route", RouteHuman, agent, one, ErrForbidden, MethodAssertion, "assertion_from_kaddie-agent"},
		{"assertion from kaddie-agent on an agent route", RouteAgent, agent, one, ErrForbidden, MethodAssertion, "assertion_from_kaddie-agent"},
		{"human operation from kaddie-ui without an assertion", RouteHuman, ui, none, ErrUnauthenticated, MethodAssertion, "assertion_missing"},
		{"agent operation from kaddie-ui", RouteAgent, ui, none, ErrForbidden, MethodToken, "agent_route_called_by_kaddie-ui"},
		{"agent operation from kaddie-ui with an assertion", RouteAgent, ui, one, ErrForbidden, MethodToken, "agent_route_called_by_kaddie-ui"},
		{"human operation from kaddie-agent", RouteHuman, agent, none, ErrForbidden, MethodToken, "human_route_called_by_kaddie-agent"},
		{"kaddie-ui token with another audience", RouteHuman, func(f *authFixture) string {
			f.rev.Tokens["ui-default-audience"] = TokenStatus{}
			return "ui-default-audience"
		}, one, ErrUnauthenticated, MethodToken, "token_not_authenticated"},
		{"two assertions", RouteHuman, ui, func(t *testing.T) []string { return append(one(t), one(t)...) }, ErrUnauthenticated, MethodAssertion, "assertion_repeated"},
		{"malformed assertion", RouteHuman, ui, func(*testing.T) []string { return []string{"not-an-assertion!"} }, ErrUnauthenticated, MethodAssertion, "assertion_invalid"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t)
			headers := []string{"Authorization", bearer(tc.token(f))}
			for _, a := range tc.assertion(t) {
				headers = append(headers, AssertionHeader, a)
			}
			_, err := f.auth.Authenticate(t.Context(), request(t, "/v1/x", headers...), tc.route)
			if !errors.Is(err, tc.want) {
				t.Fatalf("err = %v, want %v", err, tc.want)
			}
			if !strings.HasSuffix(err.Error(), ": "+tc.wantReason) {
				t.Errorf("err = %q, want reason %q", err, tc.wantReason)
			}
			wantCount(t, f.m, tc.method, OutcomeRejected, 1)
			if !strings.Contains(f.log.String(), `"event":"auth.rejected"`) || !strings.Contains(f.log.String(), `"audit":true`) {
				t.Errorf("no auth.rejected audit event in %s", f.log)
			}
		})
	}
}

func TestAuthenticate_OneCredentialOnly(t *testing.T) {
	f := newAuthFixture(t)
	good := bearer(f.agent)
	cases := map[string]*http.Request{
		"no credential":          request(t, "/v1/agent/claim"),
		"second Authorization":   request(t, "/v1/agent/claim", "Authorization", good, "Authorization", good),
		"query access_token":     request(t, "/v1/agent/claim?access_token="+f.agent, "Authorization", good),
		"query token alone":      request(t, "/v1/agent/claim?x=1&token="+f.agent),
		"basic auth":             request(t, "/v1/agent/claim", "Authorization", "Basic YTpi"),
		"bearer and cookie":      request(t, "/v1/agent/claim", "Authorization", good, "Cookie", "session=1"),
		"proxy authorization":    request(t, "/v1/agent/claim", "Authorization", good, "Proxy-Authorization", "Basic YTpi"),
		"two tokens in a header": request(t, "/v1/agent/claim", "Authorization", good+", "+good),
		"empty bearer":           request(t, "/v1/agent/claim", "Authorization", "Bearer "),
		"scheme only":            request(t, "/v1/agent/claim", "Authorization", "Bearer"),
	}
	for name, r := range cases {
		if _, err := f.auth.Authenticate(t.Context(), r, RouteAgent); !errors.Is(err, ErrUnauthenticated) {
			t.Errorf("%s: err = %v, want ErrUnauthenticated", name, err)
		}
	}
	if n := len(f.rev.Calls()); n != 0 {
		t.Errorf("TokenReview called %d times for requests with the wrong credentials, want 0", n)
	}
	wantCount(t, f.m, MethodToken, OutcomeRejected, len(cases))

	r := httptest.NewRequest(http.MethodGet, "/v1/agent/claim", nil)
	r.Header.Set("Authorization", "bearer "+f.agent)
	if _, err := f.auth.Authenticate(t.Context(), r, RouteAgent); err != nil {
		t.Errorf("lowercase scheme: %v", err)
	}
}

func TestAuthenticate_ReviewFailureNeverFailsOpen(t *testing.T) {
	f := newAuthFixture(t)
	f.rev.Err = errors.New("apiserver down")
	if _, err := f.agentCall(t, "Authorization", bearer(f.agent)); !errors.Is(err, ErrAuthorizerUnavailable) {
		t.Fatalf("err = %v, want ErrAuthorizerUnavailable", err)
	}
	wantCount(t, f.m, MethodToken, OutcomeUnavailable, 1)

	f.rev.Err = nil
	if _, err := f.agentCall(t, "Authorization", bearer(f.agent)); err != nil {
		t.Errorf("after recovery: %v (a failed review must not be cached)", err)
	}
}

func TestTokenReview_SuccessCacheBoundedByConfigAndTokenLife(t *testing.T) {
	cases := []struct {
		name        string
		exp         time.Duration
		hitAt, miss time.Duration
	}{
		{"config TTL is shorter", time.Hour, 59 * time.Second, 61 * time.Second},
		{"token expires first", 20 * time.Second, 19 * time.Second, 21 * time.Second},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			f := newAuthFixture(t)
			tok := jwtExp("short", t0.Add(tc.exp))
			f.rev.Tokens[tok] = status(AgentUsername)
			call := func() error { _, err := f.agentCall(t, "Authorization", bearer(tok)); return err }

			if err := call(); err != nil {
				t.Fatal(err)
			}
			f.clk.Advance(tc.hitAt)
			if err := call(); err != nil {
				t.Fatal(err)
			}
			if n := len(f.rev.Calls()); n != 1 {
				t.Errorf("reviews after a hit = %d, want 1", n)
			}
			f.clk.Advance(tc.miss - tc.hitAt)
			f.rev.Tokens[tok] = TokenStatus{}
			if err := call(); !errors.Is(err, ErrUnauthenticated) {
				t.Errorf("after the cache lifetime: err = %v, want a fresh review that rejects", err)
			}
		})
	}
}

func TestTokenReview_UncacheableTokensAreReviewedEveryTime(t *testing.T) {
	f := newAuthFixture(t)
	for name, tok := range map[string]string{
		"already expired": jwtExp("old", t0.Add(-time.Second)),
		"opaque":          "opaque-token",
		"bad payload":     "a.!!.c",
		"no exp":          "e30.e30.c",
	} {
		f.rev.Tokens[tok] = status(AgentUsername)
		before := len(f.rev.Calls())
		for range 2 {
			if _, err := f.agentCall(t, "Authorization", bearer(tok)); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
		}
		if got := len(f.rev.Calls()) - before; got != 2 {
			t.Errorf("%s: %d reviews for 2 requests, want 2", name, got)
		}
	}
}

func TestTokenReview_FailuresCachedForFiveSeconds(t *testing.T) {
	f := newAuthFixture(t)
	tok := jwtExp("bad", t0.Add(time.Hour))
	call := func() error { _, err := f.agentCall(t, "Authorization", bearer(tok)); return err }

	for range 3 {
		if err := call(); !errors.Is(err, ErrUnauthenticated) {
			t.Fatalf("err = %v", err)
		}
	}
	if n := len(f.rev.Calls()); n != 1 {
		t.Fatalf("reviews for 3 requests within the failure TTL = %d, want 1", n)
	}
	wantCount(t, f.m, MethodToken, OutcomeRejected, 3)

	f.rev.Tokens[tok] = status(AgentUsername)
	f.clk.Advance(4 * time.Second)
	if err := call(); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("4 s later: err = %v, want the cached failure", err)
	}
	f.clk.Advance(2 * time.Second)
	if err := call(); err != nil {
		t.Errorf("6 s later: err = %v, want a fresh review that accepts", err)
	}
}

func TestAuthenticate_CachedTokenStillChecksRouteAndAssertion(t *testing.T) {
	f := newAuthFixture(t)
	if _, err := f.human(t, "Authorization", bearer(f.ui), AssertionHeader, assertionFor(t, alice)); err != nil {
		t.Fatal(err)
	}
	if _, err := f.agentCall(t, "Authorization", bearer(f.ui)); !errors.Is(err, ErrForbidden) {
		t.Errorf("cached kaddie-ui token on an agent route: err = %v", err)
	}
	if _, err := f.human(t, "Authorization", bearer(f.ui)); !errors.Is(err, ErrUnauthenticated) {
		t.Errorf("cached kaddie-ui token without an assertion: err = %v", err)
	}
}

func TestAuthenticate_AuditNeverLogsSecrets(t *testing.T) {
	f := newAuthFixture(t)
	asrt := assertionFor(t, alice)
	f.rev.Tokens["bad-token-value"] = TokenStatus{}
	_, _ = f.agentCall(t, "Authorization", bearer("bad-token-value"))
	_, _ = f.agentCall(t, "Authorization", bearer(f.agent), AssertionHeader, asrt)
	_, _ = f.human(t, "Authorization", bearer(f.ui), AssertionHeader, "garbage-assertion")
	f.rev.Err = errors.New("dial tcp 10.0.0.1: secret-detail")
	_, _ = f.agentCall(t, "Authorization", bearer(jwtExp("fresh", t0.Add(time.Hour))))

	logs := f.log.String()
	if logs == "" {
		t.Fatal("nothing was audited")
	}
	for _, secret := range []string{"bad-token-value", f.agent, f.ui, asrt, "garbage-assertion", "secret-detail", alice.Username} {
		if strings.Contains(logs, secret) {
			t.Errorf("audit log leaks %q:\n%s", secret, logs)
		}
	}
}

func TestMetrics_RegisterOnAnyRegistry(t *testing.T) {
	m := NewMetrics()
	reg := prometheus.NewRegistry()
	if err := m.Register(reg); err != nil {
		t.Fatal(err)
	}
	if err := m.Register(prometheus.NewRegistry()); err != nil {
		t.Errorf("second registry: %v", err)
	}
	if err := m.Register(reg); err == nil {
		t.Error("registering twice on one registry should fail")
	}
}

func TestTT10_ToolsAudienceAcceptsOnlyTheAgentForThatAudience(t *testing.T) {
	rev := &FakeTokenReviewer{Tokens: map[string]TokenStatus{
		"agent-tools":    {Authenticated: true, Username: AgentUsername, Audiences: []string{ToolsAudience}},
		"agent-sessions": status(AgentUsername),
		"ui-tools":       {Authenticated: true, Username: UIUsername, Audiences: []string{ToolsAudience}},
		"other-sa-tools": {Authenticated: true, Username: "system:serviceaccount:kaddie-system:kaddie-ui2", Audiences: []string{ToolsAudience}},
	}}
	a := NewAuthenticator(AuthenticatorConfig{Reviewer: rev, Audience: ToolsAudience, TTL: time.Minute, Now: newClock().Now})
	call := func(tok string) error {
		_, err := a.Authenticate(t.Context(), request(t, "/v1/catalog", "Authorization", bearer(tok)), RouteAgent)
		return err
	}
	if err := call("agent-tools"); err != nil {
		t.Fatalf("agent token for kaddie-tools: %v", err)
	}
	for _, tok := range []string{"agent-sessions", "ui-tools", "other-sa-tools"} {
		if err := call(tok); err == nil {
			t.Errorf("token %q was accepted", tok)
		}
	}
	for tok, want := range map[string]error{"ui-tools": nil, "agent-tools": ErrForbidden, "other-sa-tools": ErrUnauthenticated, "agent-sessions": ErrUnauthenticated} {
		got, err := a.Authenticate(t.Context(), request(t, "/v1/ui/catalog", "Authorization", bearer(tok)), RouteUI)
		if !errors.Is(err, want) || (err == nil && got.Caller != CallerUI) {
			t.Errorf("token %q on kaddie-ui's route: %+v, %v, want %v", tok, got, err, want)
		}
	}
	for _, c := range rev.Calls() {
		if !slices.Equal(c.Audiences, []string{ToolsAudience}) {
			t.Fatalf("TokenReview audiences = %v, want [kaddie-tools]", c.Audiences)
		}
	}
}
