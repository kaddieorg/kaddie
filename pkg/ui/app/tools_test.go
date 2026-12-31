package app_test

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
)

const uiToolsToken = "projected-token-for-kaddie-tools"

func toolsRoutes() map[string]string {
	return map[string]string{"/api/tools": "/v1/ui/catalog", "/api/repositories": "/v1/ui/repositories"}
}

func wantError(t *testing.T, resp *reply, body string, status int, code, message string) {
	t.Helper()
	var e envelope
	if err := json.Unmarshal([]byte(body), &e); err != nil || resp.StatusCode != status || e.Error.Code != code || e.Error.Message != message {
		t.Errorf("answer = %d %s, want %d %s %q", resp.StatusCode, body, status, code, message)
	}
}

func TestToolsProxy_SendsItsOwnTokenAndNothingOfTheViewers(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := append(r.viewer(), "Cookie: a=b", "X-Stray: 1", "Kaddie-Assertion: forged")
	r.Kube.allowConfig(viewerToken)
	for route, upstream := range toolsRoutes() {
		for _, token := range []string{uiToolsToken, uiToolsToken + "-rotated"} {
			writeFile(t, r.ToolsTokenFile, token)
			r.Tools.log = &requestLog{}
			resp, body := r.Do("GET", route+"?q=1", "", auth...)
			if resp.StatusCode != http.StatusOK || body != `{"servedAt":"`+upstream+`"}` || !strings.HasPrefix(resp.Header.Get("Content-Type"), "application/json") {
				t.Fatalf("%s = %d %s", route, resp.StatusCode, body)
			}
			got := r.Tools.log.all()
			if len(got) != 1 || got[0].Method != "GET" || got[0].Path != upstream || got[0].Query != "" || got[0].Header.Get("Authorization") != "Bearer "+token {
				t.Fatalf("%s: kaddie-tools saw %+v", route, got)
			}
			for _, h := range []string{"Cookie", "X-Stray", "Kaddie-Assertion"} {
				if got[0].Header.Get(h) != "" {
					t.Errorf("%s: browser header %s reached kaddie-tools", route, h)
				}
			}
			if strings.Contains(flatten(got), viewerToken) {
				t.Errorf("%s: the viewer's token reached kaddie-tools", route)
			}
		}
	}
	if strings.Contains(flatten(r.Sessions.log.all()), uiToolsToken) || strings.Contains(r.Logs.String(), uiToolsToken) {
		t.Error("the token for kaddie-tools reached kaddie-sessions or the log")
	}
}

func TestToolsProxy_AViewerWhoMayNotReadSREConfigIsRefused(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	writeFile(t, r.ToolsTokenFile, uiToolsToken)
	for route := range toolsRoutes() {
		resp, body := r.Do("GET", route, "", auth...)
		wantError(t, resp, body, http.StatusForbidden, "Forbidden", "You are not allowed to get sreconfigs/default.")
		if resp, body := r.Do("GET", route, "", "Authorization: Bearer unknown"); resp.StatusCode != http.StatusUnauthorized {
			t.Errorf("%s with a token that isn't valid = %d %s", route, resp.StatusCode, body)
		}
	}
	if n := r.Tools.log.count(); n != 0 {
		t.Errorf("kaddie-tools got %d requests for refused viewers", n)
	}
}

func TestToolsProxy_KaddieToolsDownIsABadGateway(t *testing.T) {
	r := newRig(t, rigOpts{})
	auth := r.viewer()
	r.Kube.allowConfig(viewerToken)
	for route := range toolsRoutes() {
		resp, body := r.Do("GET", route, "", auth...)
		wantError(t, resp, body, http.StatusBadGateway, "UpstreamError", "The token kaddie-ui calls kaddie-tools with is unavailable.")
	}
	writeFile(t, r.ToolsTokenFile, uiToolsToken)
	for route := range toolsRoutes() {
		r.Tools.status.Store(http.StatusServiceUnavailable)
		resp, body := r.Do("GET", route, "", auth...)
		wantError(t, resp, body, http.StatusBadGateway, "UpstreamError", "kaddie-tools answered with HTTP 503.")
	}
	r.Tools.down.down.Store(true)
	for route := range toolsRoutes() {
		resp, body := r.Do("GET", route, "", auth...)
		wantError(t, resp, body, http.StatusBadGateway, "UpstreamError", "kaddie-tools could not be reached.")
	}
}
