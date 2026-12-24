package mcp_test

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	mock "github.com/kaddieorg/kaddie/test/mocks/mcp"
)

const oauthSecret = "canary-mcp-client-secret"

func oauthServer(o mock.OAuth) mock.Config {
	o.ClientID, o.ClientSecret = "grafana-client", oauthSecret
	c := grafana(tool("query", "Query logs.", mock.Result{Text: []string{"ok"}}))
	c.OAuth = &o
	return c
}

func (r *rig) oauthScript(o mock.OAuth) {
	o.ClientID, o.ClientSecret = "grafana-client", oauthSecret
	r.mock.SetOAuth(o)
}

// oauthRig is the grafana source with auth type oauth2, its token endpoint on
// the same mock.
func oauthRig(t *testing.T, o mock.OAuth) *rig {
	t.Helper()
	cfg := oauthServer(o)
	// The token endpoint's URL is the server's, known only once it listens.
	return newRig(t, cfg, func(opts *options) {
		opts.oauth = true
		opts.files = map[string]string{"grafana/clientId": "grafana-client", "grafana/clientSecret": oauthSecret}
	})
}

// sent are the POSTs of a JSON-RPC method, the refused ones included, which
// rpc leaves out: the mock reads the method only once a request is let in.
func (r *rig) sent(method string) []mock.Request {
	var out []mock.Request
	for _, q := range r.mock.Requests() {
		if strings.Contains(q.Body, `"method":"`+method+`"`) {
			out = append(out, q)
		}
	}
	return out
}

func (r *rig) tokenRequests() int {
	n := 0
	for _, q := range r.mock.Requests() {
		if q.Path == mock.DefaultTokenPath {
			n++
		}
	}
	return n
}

func (r *rig) wantNoToken(err error) {
	r.t.Helper()
	reason, details := reasonOf(err)
	if reason != api.ReasonSourceUnavailable || details["reason"] != api.AvailTokenRequestFailed ||
		!strings.Contains(err.Error(), "kaddie-tools could not get an access token for source grafana from its token endpoint") {
		r.t.Fatalf("err = %v (%v)", err, details)
	}
}

func (r *rig) up() float64 { return r.metric("kaddie_tools_source_up", "source", "grafana") }

func (r *rig) awaitUp(want float64) {
	r.t.Helper()
	eventually(r.t, fmt.Sprintf("source_up %v", want), func() error {
		if got := r.up(); got != want {
			return fmt.Errorf("source_up = %v, catalog unavailable %s", got, unavailable(r.catalog()))
		}
		return nil
	})
}

func TestTT20_AnMCPSourceRefreshesARefusedTokenAndRetries(t *testing.T) {
	r := oauthRig(t, mock.OAuth{ExpiresIn: 3600})
	r.listed()
	// The GET stream opens after the list: were it still to open when the
	// token is revoked, it would be the one to meet the 401.
	eventually(t, "the GET stream opens", func() error {
		if n := r.mock.Streams(); n != 1 {
			return fmt.Errorf("%d streams", n)
		}
		return nil
	})
	r.mustCall("grafana__query", `{}`)
	r.mock.Reset()
	r.mock.RevokeTokens()
	r.mustCall("grafana__query", `{}`)
	calls := r.sent("tools/call")
	if len(calls) != 2 || calls[0].Status != 401 || calls[1].Status != 200 {
		t.Fatalf("tools/call requests %+v", calls)
	}
	// The open GET stream saw no 401 of its own, so one refresh covers it.
	if n := r.tokenRequests(); n != 1 {
		t.Fatalf("%d token requests, want 1", n)
	}

	c := r.mock.Config()
	c.Auth.Headers = map[string]string{"X-Never": "sent"}
	r.mock.SetConfig(c)
	r.mock.Reset()
	_, err := r.call(context.Background(), "grafana__query", `{}`)
	if reason, _ := reasonOf(err); reason != api.ReasonSourceAuthFailed {
		t.Fatalf("err = %v", err)
	}
	if n := len(r.sent("tools/call")); n != 2 {
		t.Fatalf("%d tools/call requests, want 2", n)
	}
}

func TestTT20_AnMCPSourceThatNeverHadATokenIsTokenRequestFailed(t *testing.T) {
	r := oauthRig(t, mock.OAuth{Fail: 500})
	eventually(t, "the endpoint is retried", func() error {
		if n := r.tokenRequests(); n < 3 {
			return fmt.Errorf("%d requests", n)
		}
		return nil
	})
	c := r.catalog()
	if len(c.Unavailable) != 1 || c.Unavailable[0].Reason != api.AvailTokenRequestFailed || len(c.Deferred) != 0 {
		t.Fatalf("catalog %+v", c)
	}
	if n := len(r.sent("initialize")); n != 0 {
		t.Errorf("%d initialize requests with no token", n)
	}
	// No call and no restart: the token arrives, and the source lists well
	// before its own 5 minute interval.
	r.oauthScript(mock.OAuth{})
	r.listed()
	r.awaitUp(1)
	r.mustCall("grafana__query", `{}`)
}

func TestTT20_AnMCPSourceThatWasServingKeepsItsToolsAndSaysWhy(t *testing.T) {
	r := oauthRig(t, mock.OAuth{ExpiresIn: 3600})
	before := r.listed()
	r.awaitUp(1)
	r.oauthScript(mock.OAuth{Fail: 500})
	r.mock.RevokeTokens()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := r.call(ctx, "grafana__query", `{}`)
	r.wantNoToken(err)
	r.awaitUp(0)
	if after := r.catalog(); wires(after.Deferred) != wires(before.Deferred) || len(after.Unavailable) != 0 {
		t.Fatalf("catalog during the outage %+v", after)
	}
	// It wins over Unreachable, even once a re-list has failed.
	_, err = r.call(ctx, "grafana__query", `{}`)
	r.wantNoToken(err)

	r.oauthScript(mock.OAuth{ExpiresIn: 3600})
	r.awaitUp(1)
	r.mustCall("grafana__query", `{}`)
	if s := r.logs.String(); strings.Contains(s, oauthSecret) || strings.Contains(s, "mock-token-") || strings.Contains(s, "do-not-repeat") {
		t.Errorf("the log holds a secret:\n%s", s)
	}
}

// A token endpoint that doesn't answer in time still reads as a token failure
// to the call that waited for it, not as a timeout of the source.
func TestTT20_ACallThatOutwaitsTheTokenEndpointSaysSo(t *testing.T) {
	r := oauthRig(t, mock.OAuth{ExpiresIn: 3600})
	r.listed()
	r.awaitUp(1)
	r.oauthScript(mock.OAuth{Delay: mock.Duration(5 * time.Second)})
	r.mock.RevokeTokens()
	ctx, cancel := context.WithTimeout(context.Background(), 100*time.Millisecond)
	defer cancel()
	_, err := r.call(ctx, "grafana__query", `{}`)
	r.wantNoToken(err)
}

// The GET stream and the DELETE that ends the session go through the same
// credential path as a POST.
func TestTT20_TheMCPStreamAndDeleteCarryTheToken(t *testing.T) {
	r := oauthRig(t, mock.OAuth{ExpiresIn: 3600})
	r.listed()
	eventually(t, "the GET stream opens with a token", func() error {
		if n := r.mock.Streams(); n != 1 {
			return fmt.Errorf("%d streams", n)
		}
		return nil
	})
	r.mock.Reset()
	r.mock.RevokeTokens()
	// Ending the registry sends the DELETE.
	r.stop()
	eventually(t, "a DELETE refused, then accepted with a new token", func() error {
		var statuses []int
		for _, q := range r.mock.Requests() {
			if q.Method == http.MethodDelete {
				statuses = append(statuses, q.Status)
			}
		}
		if fmt.Sprint(statuses) != "[401 200]" {
			return fmt.Errorf("DELETE answered %v", statuses)
		}
		return nil
	})
}
