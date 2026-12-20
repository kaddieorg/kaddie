package app_test

import (
	"bufio"
	"context"
	"net/http"
	"strings"
	"testing"
	"time"

	kauthn "github.com/kaddieorg/kaddie/pkg/authn"
)

const viewerToken = "kube-token-of-alice-SENTINEL-7f3a"

func (r *rig) viewer() []string {
	r.Kube.register(viewerToken, alice)
	return []string{"Authorization: Bearer " + viewerToken}
}

func flatten(rs []recorded) string {
	var b strings.Builder
	for _, r := range rs {
		b.WriteString(r.Method + " " + r.Path + "?" + r.Query + "\n")
		for k, v := range r.Header {
			b.WriteString(k + ": " + strings.Join(v, ",") + "\n")
		}
		b.WriteString(r.Body + "\n")
	}
	return b.String()
}

func TestUT2_KubeTokenReachesOnlyTheAPIServerAndSessionsGetOnlyTheAssertion(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	uiToken := r.WriteSessionsToken("kaddie-sessions", "the-ui-token")

	resp, body := r.Do("GET", "/api/k8s/api/v1/namespaces/default/pods?limit=5", "", append(auth, "Accept: application/json", "X-Stray: not-forwarded")...)
	if resp.StatusCode != http.StatusOK || body != `{"ok":true}` {
		t.Fatalf("kube route = %d %s", resp.StatusCode, body)
	}
	got := r.Kube.log.except(reviewPath)
	if len(got) != 1 {
		t.Fatalf("the apiserver saw %d non-review requests, want 1", len(got))
	}
	k := got[0]
	if k.Header.Get("Authorization") != "Bearer "+viewerToken || k.Path != "/api/v1/namespaces/default/pods" || k.Query != "limit=5" {
		t.Errorf("apiserver saw %s %s?%s auth %q", k.Method, k.Path, k.Query, k.Header.Get("Authorization"))
	}
	if !strings.HasPrefix(k.Header.Get("User-Agent"), "kaddie-ui/") {
		t.Errorf("User-Agent = %q, want kaddie-ui/<version>", k.Header.Get("User-Agent"))
	}
	if k.Header.Get("X-Stray") != "" {
		t.Error("an arbitrary browser header was forwarded to the apiserver")
	}
	if strings.Contains(flatten(r.Kube.log.all()), uiToken) {
		t.Error("kaddie-ui's own token reached the kube-apiserver")
	}

	resp, body = r.Do("POST", "/api/sessions?x=1", `{"prompt":"hello"}`, append(auth, "Content-Type: application/json", "Cookie: sid=abc", "X-Stray: not-forwarded")...)
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("sessions route = %d %s", resp.StatusCode, body)
	}
	sreqs := r.Sessions.log.all()
	if len(sreqs) != 1 {
		t.Fatalf("kaddie-sessions saw %d requests, want 1", len(sreqs))
	}
	s := sreqs[0]
	if s.Method != "POST" || s.Path != "/v1/sessions" || s.Query != "x=1" || s.Body != `{"prompt":"hello"}` {
		t.Errorf("kaddie-sessions saw %s %s?%s %q", s.Method, s.Path, s.Query, s.Body)
	}
	if s.Header.Get("Authorization") != "Bearer "+uiToken {
		t.Error("kaddie-sessions was not called with kaddie-ui's own token")
	}
	if strings.Contains(flatten(sreqs), viewerToken) {
		t.Error("the viewer's kube token reached kaddie-sessions")
	}
	for _, h := range []string{"Cookie", "X-Stray"} {
		if s.Header.Get(h) != "" {
			t.Errorf("browser header %s reached kaddie-sessions", h)
		}
	}
	id, err := kauthn.DecodeAssertion(s.Header.Get("Kaddie-Assertion"))
	if err != nil {
		t.Fatalf("assertion: %v", err)
	}
	if id.Username != alice.Username || id.UID != alice.UID || strings.Join(id.Groups, ",") != strings.Join(alice.Groups, ",") ||
		len(id.Extra["authentication.kubernetes.io/credential-id"]) != 1 {
		t.Errorf("assertion carries %+v, want the identity of the review %+v", id, alice)
	}
	if !strings.HasPrefix(s.Header.Get("User-Agent"), "kaddie-ui/") {
		t.Errorf("User-Agent = %q", s.Header.Get("User-Agent"))
	}
	if !strings.Contains(r.MetricsText(), "kaddie_ui_assertions_total 1") {
		t.Error("kaddie_ui_assertions_total is not 1")
	}
}

func TestUT5_ABrowserSentAssertionIsDropped(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	forged, err := kauthn.EncodeAssertion(kauthn.Identity{Username: "system:admin", UID: "0", Groups: []string{"system:masters"}})
	if err != nil {
		t.Fatal(err)
	}
	for _, h := range []string{"Kaddie-Assertion", "kaddie-assertion"} {
		r.Sessions.log = &requestLog{}
		if resp, body := r.Do("GET", "/api/sessions", "", append(auth, h+": "+forged, h+": "+forged)...); resp.StatusCode != http.StatusOK {
			t.Fatalf("sessions route = %d %s", resp.StatusCode, body)
		}
		reqs := r.Sessions.log.all()
		if len(reqs) != 1 || len(reqs[0].Header.Values("Kaddie-Assertion")) != 1 {
			t.Fatalf("kaddie-sessions saw %d requests with assertion headers %v, want 1 request with exactly one", len(reqs), reqs)
		}
		id, err := kauthn.DecodeAssertion(reqs[0].Header.Get("Kaddie-Assertion"))
		if err != nil || id.Username != alice.Username {
			t.Errorf("assertion %+v (%v): the forged one reached kaddie-sessions, or the real one is wrong", id, err)
		}
	}
}

func TestUT5_AnExpiredOrRevokedTokenSendsNothingToSessions(t *testing.T) {
	r := newRig(t, rigOpts{})
	r.Kube.register("revoked-token", alice)
	r.Kube.revoke("revoked-token")
	for name, hdr := range map[string][]string{
		"revoked token":    {"Authorization: Bearer revoked-token"},
		"unknown token":    {"Authorization: Bearer never-valid"},
		"no credential":    nil,
		"not a bearer":     {"Authorization: Basic Zm9vOmJhcg=="},
		"two credentials":  {"Authorization: Bearer a", "Authorization: Bearer b"},
		"empty bearer":     {"Authorization: Bearer "},
		"comma separated":  {"Authorization: Bearer a,b"},
		"lowercase scheme": {"Authorization: bearer revoked-token"},
	} {
		t.Run(name, func(t *testing.T) {
			for _, route := range []struct{ method, path string }{{"GET", "/api/sessions"}, {"POST", "/api/sessions/s1/messages"}, {"GET", "/api/sessions/s1/follow"}} {
				resp, body := r.Do(route.method, route.path, `{"text":"x"}`, hdr...)
				if resp.StatusCode != http.StatusUnauthorized || errCode(body) != "Unauthenticated" {
					t.Errorf("%s %s = %d %s, want 401 Unauthenticated", route.method, route.path, resp.StatusCode, body)
				}
			}
		})
	}
	if n := r.Sessions.log.count(); n != 0 {
		t.Errorf("kaddie-sessions received %d requests, want 0", n)
	}
	if !strings.Contains(r.MetricsText(), "kaddie_ui_assertions_total 0") {
		t.Error("an assertion was counted for a request that sent nothing")
	}
}

func TestUT5_TheReviewIsCachedPerTokenAndWhoamiSharesIt(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	r.Do("GET", "/api/whoami", "", auth...)
	r.Do("GET", "/api/sessions", "", auth...)
	r.Do("GET", "/api/sessions", "", auth...)
	reviews := 0
	for _, q := range r.Kube.log.all() {
		if q.Path == reviewPath {
			reviews++
		}
	}
	if reviews != 1 {
		t.Errorf("%d identity reviews for one token across three requests, want 1", reviews)
	}
	r.Kube.register("second-token", kauthn.Identity{Username: "oidc:bob", Groups: []string{}, Extra: map[string][]string{}})
	r.Do("GET", "/api/whoami", "", "Authorization: Bearer second-token")
	reviews = 0
	for _, q := range r.Kube.log.all() {
		if q.Path == reviewPath {
			reviews++
		}
	}
	if reviews != 2 {
		t.Errorf("%d reviews for two tokens, want 2", reviews)
	}
}

func TestProxy_SessionsProxyPassesStatusAndBodyOfOtherErrorsUnchanged(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	resp, body := r.Do("GET", "/api/sessions/visible-to-nobody", "", auth...)
	if resp.StatusCode != http.StatusForbidden || !strings.Contains(body, `"VisibilityDenied"`) {
		t.Errorf("= %d %s, want kaddie-sessions' own 403 VisibilityDenied", resp.StatusCode, body)
	}
	if !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
		t.Errorf("Content-Type = %q", resp.Header.Get("Content-Type"))
	}
}

func TestProxy_SessionsProxyReachesTheV1RoutesOfEachVerb(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	for _, c := range []struct{ method, path, want string }{
		{"GET", "/api/sessions", "/v1/sessions"},
		{"POST", "/api/sessions", "/v1/sessions"},
		{"GET", "/api/sessions/s1", "/v1/sessions/s1"},
		{"DELETE", "/api/sessions/s1", "/v1/sessions/s1"},
		{"POST", "/api/sessions/s1/messages", "/v1/sessions/s1/messages"},
	} {
		r.Sessions.log = &requestLog{}
		if resp, body := r.Do(c.method, c.path+"?limit=10", `{}`, auth...); resp.StatusCode != http.StatusOK {
			t.Errorf("%s %s = %d %s", c.method, c.path, resp.StatusCode, body)
			continue
		}
		got := r.Sessions.log.all()
		if len(got) != 1 || got[0].Method != c.method || got[0].Path != c.want || got[0].Query != "limit=10" {
			t.Errorf("%s %s reached kaddie-sessions as %+v, want %s %s?limit=10", c.method, c.path, got, c.method, c.want)
		}
	}
}

func TestUT21_TriggerInstanceRoutesReachTheV1RoutesWithTheViewerAssertion(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	uiToken := r.WriteSessionsToken("kaddie-sessions", "the-ui-token")
	for _, c := range []struct{ path, wantPath, wantQuery string }{
		{"/api/triggers/crashloop/instances?firing=true&pageSize=5", "/v1/trigger-instances", "firing=true&pageSize=5&trigger=crashloop"},
		{"/api/triggers/crashloop/instances?trigger=other", "/v1/trigger-instances", "trigger=crashloop"},
		{"/api/triggers/a%2Fb/instances", "/v1/trigger-instances", "trigger=a%2Fb"},
		{"/api/trigger-instances/tri_0123?x=1", "/v1/trigger-instances/tri_0123", "x=1"},
	} {
		r.Sessions.log = &requestLog{}
		if resp, body := r.Do("GET", c.path, "", append(auth, "Cookie: sid=abc")...); resp.StatusCode != http.StatusOK {
			t.Errorf("GET %s = %d %s", c.path, resp.StatusCode, body)
			continue
		}
		got := r.Sessions.log.all()
		if len(got) != 1 || got[0].Path != c.wantPath || got[0].Query != c.wantQuery {
			t.Errorf("GET %s reached kaddie-sessions as %+v, want %s?%s", c.path, got, c.wantPath, c.wantQuery)
			continue
		}
		s := got[0]
		if s.Header.Get("Authorization") != "Bearer "+uiToken || s.Header.Get("Cookie") != "" || strings.Contains(flatten(got), viewerToken) {
			t.Errorf("GET %s forwarded the viewer's credentials or lost kaddie-ui's token", c.path)
		}
		id, err := kauthn.DecodeAssertion(s.Header.Get("Kaddie-Assertion"))
		if err != nil || id.Username != alice.Username {
			t.Errorf("GET %s assertion = %+v, %v; want alice", c.path, id, err)
		}
	}
}

func TestUT21_TriggerInstanceRoutesAreReadOnly(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	for _, c := range []struct{ method, path string }{
		{"POST", "/api/triggers/t/instances"},
		{"DELETE", "/api/trigger-instances/tri_1"},
		{"PUT", "/api/trigger-instances/tri_1"},
		{"GET", "/api/trigger-instances"},
	} {
		r.Sessions.log = &requestLog{}
		resp, _ := r.Do(c.method, c.path, `{}`, auth...)
		if resp.StatusCode == http.StatusOK || len(r.Sessions.log.all()) != 0 {
			t.Errorf("%s %s = %d with %d upstream calls, want a refusal that reaches nothing", c.method, c.path, resp.StatusCode, len(r.Sessions.log.all()))
		}
	}
}

func TestProxy_SessionsProxyReadsTheRotatedToken(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	first := r.WriteSessionsToken("kaddie-sessions", "one")
	r.Do("GET", "/api/sessions", "", auth...)
	second := r.WriteSessionsToken("kaddie-sessions", "two-with-a-longer-marker")
	r.Do("GET", "/api/sessions", "", auth...)
	reqs := r.Sessions.log.all()
	if len(reqs) != 2 || reqs[0].Header.Get("Authorization") != "Bearer "+first || reqs[1].Header.Get("Authorization") != "Bearer "+second {
		t.Errorf("the kubelet's rotated token was not picked up: %v", reqs)
	}
}

func TestProxy_FollowRelayFlushesEachEventPassesLastEventIDAndClosesUpstream(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", r.UI.URL+"/api/sessions/s1/follow", nil)
	req.Header.Set("Authorization", auth[0][len("Authorization: "):])
	req.Header.Set("Last-Event-ID", "41")
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || !strings.HasPrefix(resp.Header.Get("Content-Type"), "text/event-stream") {
		t.Fatalf("follow = %d %s", resp.StatusCode, resp.Header.Get("Content-Type"))
	}
	if reqs := r.Sessions.log.all(); len(reqs) != 1 || reqs[0].Header.Get("Last-Event-ID") != "41" {
		t.Errorf("Last-Event-ID did not reach kaddie-sessions: %v", reqs)
	}

	br := bufio.NewReader(resp.Body)
	readEvent := func() string {
		var ev strings.Builder
		for {
			line, err := br.ReadString('\n')
			if err != nil {
				t.Fatalf("stream ended early: %v (got %q)", err, ev.String())
			}
			ev.WriteString(line)
			if line == "\n" && strings.Contains(ev.String(), "data:") {
				return ev.String()
			}
			if line == "\n" {
				ev.Reset()
			}
		}
	}
	var first string
	withTimeout(t, 3*time.Second, "the first event, which must be flushed before the stream ends", func() { first = readEvent() })
	if !strings.Contains(first, "id: 1") || !strings.Contains(first, `data: {"seq":1}`) {
		t.Errorf("first event = %q", first)
	}
	if !strings.Contains(r.MetricsText(), "kaddie_ui_follow_streams_active 1") {
		t.Error("kaddie_ui_follow_streams_active is not 1 during a follow")
	}
	close(r.Sessions.release)
	var second string
	withTimeout(t, 3*time.Second, "the second event", func() { second = readEvent() })
	if !strings.Contains(second, `data: {"seq":2}`) {
		t.Errorf("second event = %q", second)
	}

	cancel()
	withTimeout(t, 3*time.Second, "kaddie-sessions to see the follow end", func() { <-r.Sessions.followClosed })
	deadline := time.Now().Add(3 * time.Second)
	for !strings.Contains(r.MetricsText(), "kaddie_ui_follow_streams_active 0") {
		if time.Now().After(deadline) {
			t.Fatal("kaddie_ui_follow_streams_active did not return to 0")
		}
		time.Sleep(20 * time.Millisecond)
	}
}

func TestProxy_KubeProxyStreamsWatchEventsAndCopiesStatusAndBodyUnchanged(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	req, _ := http.NewRequestWithContext(ctx, "GET", r.UI.URL+"/api/k8s/api/v1/namespaces/default/pods?watch=true", nil)
	req.Header.Set("Authorization", auth[0][len("Authorization: "):])
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	var line string
	withTimeout(t, 3*time.Second, "the first watch event before the watch ends", func() { line, _ = bufio.NewReader(resp.Body).ReadString('\n') })
	if line != `{"type":"ADDED"}`+"\n" {
		t.Errorf("first watch event = %q", line)
	}
	cancel()

	resp2, body := r.Do("GET", "/api/k8s/api/v1/namespaces/default/pods/teapot", "", auth...)
	if resp2.StatusCode != http.StatusTeapot || body != "short and stout" {
		t.Errorf("upstream 418 became %d %q", resp2.StatusCode, body)
	}
	resp3, body := r.Do("GET", "/api/k8s/api/v1/namespaces/default/pods/forbidden", "", auth...)
	if resp3.StatusCode != http.StatusForbidden || !strings.Contains(body, `"kind":"Status"`) {
		t.Errorf("upstream 403 became %d %s, want the apiserver's Status unchanged", resp3.StatusCode, body)
	}
	if !strings.Contains(r.MetricsText(), `kaddie_ui_rbac_denied_total{resource="pods"} 1`) {
		t.Error("an apiserver 403 is not counted in kaddie_ui_rbac_denied_total")
	}
}

func TestProxy_KubeProxyAnswersUpstreamErrorWhenTheAPIServerIsDown(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	r.Kube.down.down.Store(true)
	resp, body := r.Do("GET", "/api/k8s/api/v1/namespaces", "", auth...)
	if resp.StatusCode != http.StatusBadGateway || errCode(body) != "UpstreamError" {
		t.Errorf("= %d %s, want 502 UpstreamError", resp.StatusCode, body)
	}
}

func TestUT27_CraftedKubeProxyRequestsAreRefusedAndNeverReachTheAPIServer(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	before := r.Kube.log.count()

	crafted := []struct {
		name, method, path string
		headers            []string
	}{
		{"exec", "GET", "/api/k8s/api/v1/namespaces/default/pods/p/exec?command=id", nil},
		{"exec by POST", "POST", "/api/k8s/api/v1/namespaces/default/pods/p/exec?command=id", nil},
		{"attach", "POST", "/api/k8s/api/v1/namespaces/default/pods/p/attach", nil},
		{"portforward", "POST", "/api/k8s/api/v1/namespaces/default/pods/p/portforward", nil},
		{"pod proxy", "GET", "/api/k8s/api/v1/namespaces/default/pods/p/proxy/", nil},
		{"service proxy", "GET", "/api/k8s/api/v1/namespaces/default/services/s/proxy/x", nil},
		{"node proxy", "GET", "/api/k8s/api/v1/nodes/n/proxy/logs", nil},
		{"legacy proxy", "GET", "/api/k8s/api/v1/proxy/namespaces/default/pods/p", nil},
		{"legacy watch", "GET", "/api/k8s/api/v1/watch/pods", nil},
		{"encoded slash", "GET", "/api/k8s/api/v1/namespaces/default/pods/p%2Fexec", nil},
		{"deletecollection pods", "DELETE", "/api/k8s/api/v1/namespaces/default/pods", nil},
		{"deletecollection deployments", "DELETE", "/api/k8s/apis/apps/v1/namespaces/default/deployments", nil},
		{"deletecollection triggers", "DELETE", "/api/k8s/apis/kaddie.org/v1alpha1/sretriggers", nil},
		{"impersonate user", "GET", "/api/k8s/api/v1/namespaces", []string{"Impersonate-User: system:admin"}},
		{"impersonate group", "GET", "/api/k8s/api/v1/namespaces", []string{"impersonate-group: system:masters"}},
		{"impersonate extra", "GET", "/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs", []string{"Impersonate-Extra-Scopes: all"}},
		{"impersonate uid", "POST", "/api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", []string{"Impersonate-Uid: 0"}},
		{"read secrets", "GET", "/api/k8s/api/v1/namespaces/kaddie-system/secrets", nil},
		{"read one secret", "GET", "/api/k8s/api/v1/namespaces/kaddie-system/secrets/kaddie-ca", nil},
		{"read all secrets", "GET", "/api/k8s/api/v1/secrets?watch=true", nil},
		{"write a secret", "POST", "/api/k8s/api/v1/namespaces/default/secrets", nil},
		{"write a pod", "POST", "/api/k8s/api/v1/namespaces/default/pods", nil},
		{"delete a deployment", "DELETE", "/api/k8s/apis/apps/v1/namespaces/default/deployments/web", nil},
		{"patch a deployment", "PATCH", "/api/k8s/apis/apps/v1/namespaces/default/deployments/web", nil},
		{"dry-run a deployment", "PATCH", "/api/k8s/apis/apps/v1/namespaces/default/deployments/web?dryRun=All", nil},
		{"update a configmap", "PUT", "/api/k8s/api/v1/namespaces/default/configmaps/c", nil},
		{"write a webhook config", "POST", "/api/k8s/apis/admissionregistration.k8s.io/v1/validatingwebhookconfigurations", nil},
		{"write a CRD", "POST", "/api/k8s/apis/apiextensions.k8s.io/v1/customresourcedefinitions", nil},
		{"write another clusterrole", "PATCH", "/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterroles/cluster-admin", nil},
		{"create a clusterrole", "POST", "/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterroles", nil},
		{"write a clusterrolebinding", "POST", "/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterrolebindings", nil},
		{"write a proposal's status", "PATCH", "/api/k8s/apis/kaddie.org/v1alpha1/namespaces/kaddie-system/sreproposals/p/status", nil},
		{"write a trigger's status", "PUT", "/api/k8s/apis/kaddie.org/v1alpha1/sretriggers/t/status", nil},
		{"mint a token", "POST", "/api/k8s/api/v1/namespaces/default/serviceaccounts/default/token", nil},
		{"dryRun other than All", "PATCH", "/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs/default?dryRun=Server", nil},
		{"dryRun twice", "PATCH", "/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs/default?dryRun=All&dryRun=", nil},
		{"non-API path", "GET", "/api/k8s/metrics", nil},
		{"version", "GET", "/api/k8s/version", nil},
		{"openapi v2", "GET", "/api/k8s/openapi/v2", nil},
		{"unknown prefix", "GET", "/api/k8s/healthz", nil},
		{"HEAD", "HEAD", "/api/k8s/api/v1/namespaces", nil},
		{"OPTIONS", "OPTIONS", "/api/k8s/api/v1/namespaces", nil},
	}
	for _, c := range crafted {
		t.Run(c.name, func(t *testing.T) {
			resp, body := r.Do(c.method, c.path, `{}`, append(auth, c.headers...)...)
			if c.method == "HEAD" {
				if resp.StatusCode != http.StatusForbidden {
					t.Fatalf("= %d, want 403", resp.StatusCode)
				}
				return
			}
			if resp.StatusCode != http.StatusForbidden || errCode(body) != "NotAllowed" {
				t.Fatalf("= %d %s, want 403 NotAllowed", resp.StatusCode, body)
			}
			if strings.Contains(body, viewerToken) {
				t.Error("the refusal echoes the token")
			}
		})
	}
	if got := r.Kube.log.count() - before; got != 0 {
		t.Errorf("%d crafted requests reached the kube-apiserver: %v", got, r.Kube.log.all()[before:])
	}
	if !strings.Contains(r.MetricsText(), `kaddie_ui_requests_total{outcome="NotAllowed",route="/api/k8s/{path...}",upstream=""}`) {
		t.Errorf("refusals are not counted by outcome in kaddie_ui_requests_total:\n%s", r.MetricsText())
	}
	if !strings.Contains(r.Logs.String(), `"refusal":"ImpersonateHeader"`) || !strings.Contains(r.Logs.String(), `"refusal":"ForbiddenSubresource"`) {
		t.Error("refusals do not log their rule")
	}
}

func TestUT27_AllowedKubeRequestsPassWithTheViewersTokenAndTheirOwnQuery(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	allowed := []struct{ method, path string }{
		{"GET", "/api/k8s/api"},
		{"GET", "/api/k8s/apis"},
		{"GET", "/api/k8s/api/v1"},
		{"GET", "/api/k8s/apis/apps/v1"},
		{"GET", "/api/k8s/openapi/v3"},
		{"GET", "/api/k8s/openapi/v3/apis/apps/v1"},
		{"GET", "/api/k8s/api/v1/namespaces"},
		{"GET", "/api/k8s/api/v1/namespaces/default"},
		{"GET", "/api/k8s/api/v1/namespaces/default/pods?labelSelector=app%3Dweb&limit=500"},
		{"GET", "/api/k8s/api/v1/namespaces/default/pods/p/log?tailLines=100&follow=false"},
		{"GET", "/api/k8s/api/v1/nodes"},
		{"GET", "/api/k8s/apis/apps/v1/namespaces/default/deployments/web/status"},
		{"GET", "/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs/default"},
		{"GET", "/api/k8s/apis/kaddie.org/v1alpha1/namespaces/kaddie-system/sreproposals?limit=100"},
		{"GET", "/api/k8s/apis/kaddie.org/v1alpha1/sretriggers?limit=1"},
		{"POST", "/api/k8s/apis/authorization.k8s.io/v1/selfsubjectaccessreviews"},
		{"POST", "/api/k8s/apis/authorization.k8s.io/v1/selfsubjectrulesreviews"},
		{"PATCH", "/api/k8s/apis/kaddie.org/v1alpha1/sretriggers/t1?dryRun=All&fieldManager=kaddie-ui"},
		{"POST", "/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs?dryRun=All"},
		{"PATCH", "/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterroles/kaddie-agent-read?dryRun=All"},
		{"POST", "/api/k8s/apis/kaddie.org/v1alpha1/sretriggers"},
		{"PUT", "/api/k8s/apis/kaddie.org/v1alpha1/sretriggers/t1"},
		{"PATCH", "/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs/default"},
		{"DELETE", "/api/k8s/apis/kaddie.org/v1alpha1/sretriggers/t1"},
		{"PUT", "/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterroles/kaddie-agent-read"},
		{"PATCH", "/api/k8s/apis/rbac.authorization.k8s.io/v1/clusterroles/kaddie-agent-read"},
	}
	for _, c := range allowed {
		t.Run(c.method+" "+c.path, func(t *testing.T) {
			before := r.Kube.log.count()
			resp, body := r.Do(c.method, c.path, `{"spec":{}}`, append(auth, "Content-Type: application/merge-patch+json")...)
			if resp.StatusCode != http.StatusOK || body != `{"ok":true}` {
				t.Fatalf("= %d %s", resp.StatusCode, body)
			}
			got := r.Kube.log.all()[before:]
			if len(got) != 1 || got[0].Method != c.method || got[0].Header.Get("Authorization") != "Bearer "+viewerToken {
				t.Fatalf("apiserver saw %+v", got)
			}
			wantPath, wantQuery, _ := strings.Cut(strings.TrimPrefix(c.path, "/api/k8s"), "?")
			if got[0].Path != wantPath || got[0].Query != wantQuery {
				t.Errorf("forwarded %s?%s, want %s?%s", got[0].Path, got[0].Query, wantPath, wantQuery)
			}
			if c.method != "GET" && got[0].Body != `{"spec":{}}` {
				t.Errorf("body = %q", got[0].Body)
			}
			if got[0].Header.Get("Content-Type") != "application/merge-patch+json" && c.method != "GET" {
				t.Errorf("Content-Type = %q", got[0].Header.Get("Content-Type"))
			}
		})
	}
}

func TestUT27_TheKubeProxyAsksForACredentialOnlyForAllowedRequests(t *testing.T) {
	r := newRig(t, rigOpts{})
	resp, body := r.Do("GET", "/api/k8s/api/v1/namespaces", "")
	if resp.StatusCode != http.StatusUnauthorized || errCode(body) != "Unauthenticated" {
		t.Errorf("no token = %d %s, want 401", resp.StatusCode, body)
	}
	if r.Kube.log.count() != 0 {
		t.Error("a request without a token reached the apiserver")
	}
	resp, _ = r.Do("GET", "/api/k8s/api/v1/namespaces", "", "Authorization: Bearer unknown")
	if resp.StatusCode != http.StatusUnauthorized {
		t.Errorf("unknown token = %d, want the apiserver's 401", resp.StatusCode)
	}
}

func TestProxy_BodiesAreBoundedAndTheirContentIsNotRewritten(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	big := `{"x":"` + strings.Repeat("a", 3<<20) + `"}`
	before := r.Kube.log.count()
	resp, body := r.Do("POST", "/api/k8s/apis/kaddie.org/v1alpha1/sretriggers", big, auth...)
	if resp.StatusCode != http.StatusRequestEntityTooLarge || errCode(body) != "BadRequest" || r.Kube.log.count() != before {
		t.Errorf("a 3 MiB body = %d %s, want 413 and nothing sent to the apiserver", resp.StatusCode, body)
	}
	exact := `{"b":"é\n","a":[1,2.50]}`
	r.Do("POST", "/api/k8s/apis/kaddie.org/v1alpha1/sretriggers", exact, auth...)
	last := r.Kube.log.all()
	if got := last[len(last)-1].Body; got != exact {
		t.Errorf("body = %q, want it byte for byte", got)
	}
}
