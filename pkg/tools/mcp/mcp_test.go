package mcp_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"
	"unicode/utf8"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/mcp"
	mock "github.com/kaddieorg/kaddie/test/mocks/mcp"
)

// The client initializes with the offered revision and no capabilities,
// sends initialized, then carries the session id and the negotiated revision
// on every request; the server's tools land in deferred, in its order, with
// the source's summary for search_tools.
func TestTT18_InitializeListAndPublishInDeferred(t *testing.T) {
	r := newRig(t, grafana(tool("search_dashboards", "Search dashboards by title.", mock.Result{}), tool("query_loki_logs", "Run a LogQL query.", mock.Result{})))
	c := r.listed()
	if got := wires(c.Deferred); got != "grafana__search_dashboards,grafana__query_loki_logs" {
		t.Errorf("deferred = %s", got)
	}
	if len(c.Tools) != 0 {
		t.Errorf("mcp tools in tools[]: %s", wires(c.Tools))
	}
	if len(c.Sources) != 1 || c.Sources[0] != (api.SourceSummary{Name: "grafana", Summary: "Grafana dashboards, Prometheus and Loki queries."}) {
		t.Errorf("sources = %+v", c.Sources)
	}
	d, _ := def(c, "grafana__query_loki_logs")
	if d.DisplayName != "grafana.query_loki_logs" || d.Source != "grafana" || !strings.HasSuffix(d.Description, "Run a LogQL query.") {
		t.Errorf("def = %+v", d)
	}

	inits := r.rpc("initialize")
	if len(inits) != 1 {
		t.Fatalf("%d initialize requests", len(inits))
	}
	var init struct {
		Params struct {
			ProtocolVersion string          `json:"protocolVersion"`
			Capabilities    json.RawMessage `json:"capabilities"`
		} `json:"params"`
	}
	if err := json.Unmarshal([]byte(inits[0].Body), &init); err != nil {
		t.Fatal(err)
	}
	if init.Params.ProtocolVersion != mcp.ProtocolOffered || string(init.Params.Capabilities) != "{}" {
		t.Errorf("initialize params %+v: offer %s and no capabilities", init.Params, mcp.ProtocolOffered)
	}
	if h := inits[0].Header.Get("MCP-Protocol-Version"); h != "" {
		t.Errorf("initialize carries MCP-Protocol-Version %q", h)
	}
	if len(r.rpc("notifications/initialized")) != 1 {
		t.Error("no initialized notification")
	}
	for _, q := range r.mock.Requests()[1:] {
		if q.Header.Get("Mcp-Session-Id") == "" || q.Header.Get("MCP-Protocol-Version") != mcp.ProtocolOffered {
			t.Errorf("%s %s (%s) lacks the session headers: %v", q.Method, q.Path, q.RPCMethod, q.Header)
		}
	}

	ready := r.lines("source ready")
	if len(ready) == 0 || ready[0]["protocol"] != mcp.ProtocolOffered || ready[0]["indexed"] != 2.0 || ready[0]["offered"] != 2.0 {
		t.Errorf("source ready lines %v", ready)
	}
	if v := r.metric("kaddie_tools_source_up", "source", "grafana"); v != 1 {
		t.Errorf("source_up %v", v)
	}
}

func TestMCP_ProtocolNegotiation(t *testing.T) {
	for answer, ok := range map[string]bool{
		"2025-03-26": true, "2025-06-18": true, "2025-11-25": true,
		"2024-11-05": false, "2099-01-01": false,
	} {
		t.Run(answer, func(t *testing.T) {
			cfg := grafana(tool("t", "d", mock.Result{}))
			cfg.Protocol = answer
			r := newRig(t, cfg)
			if ok {
				r.listed()
				q := r.rpc("tools/list")[0]
				if q.Header.Get("MCP-Protocol-Version") != answer {
					t.Errorf("tools/list carries %q, want the negotiated %s", q.Header.Get("MCP-Protocol-Version"), answer)
				}
				return
			}
			r.await("ProtocolUnsupported", func(c api.Catalog) error {
				if unavailable(c) != fmt.Sprint([]api.Unavailable{{Source: "grafana", Type: "mcp", Reason: api.AvailProtocolUnsupported}}) {
					return fmt.Errorf("unavailable %s", unavailable(c))
				}
				return nil
			})
			if len(r.rpc("tools/list")) != 0 {
				t.Error("listed tools from a server with an unsupported revision")
			}
		})
	}
}

// A server that refuses POST, as one offering only the old HTTP+SSE
// transport does, is ProtocolUnsupported.
func TestMCP_OldTransportIsProtocolUnsupported(t *testing.T) {
	cfg := grafana()
	cfg.Path = "/elsewhere"
	cfg.Routes = []mock.Route{{Path: "/mcp", Status: 405}}
	r := newRig(t, cfg)
	r.await("ProtocolUnsupported", func(c api.Catalog) error {
		if unavailable(c) != fmt.Sprint([]api.Unavailable{{Source: "grafana", Type: "mcp", Reason: api.AvailProtocolUnsupported}}) {
			return fmt.Errorf("unavailable %s", unavailable(c))
		}
		return nil
	})
}

// A 404 on the session's id re-initializes once and the call goes through
// on the new session.
func TestMCP_ASessionTheServerDroppedIsReinitialized(t *testing.T) {
	r := newRig(t, grafana(tool("t", "d", mock.Result{Text: []string{"ok"}})))
	r.listed()
	old := r.rpc("tools/list")[0].Header.Get("Mcp-Session-Id")
	r.mock.ExpireSessions()
	if res := r.mustCall("grafana__t", `{}`); res.Content != "ok" {
		t.Errorf("content %q", res.Content)
	}
	if n := len(r.rpc("initialize")); n != 2 {
		t.Errorf("%d initialize requests, want 2", n)
	}
	calls := r.rpc("tools/call")
	if last := calls[len(calls)-1]; last.Status != 200 || last.Header.Get("Mcp-Session-Id") == old {
		t.Errorf("the call that answered went on session %q (old %q), status %d", last.Header.Get("Mcp-Session-Id"), old, last.Status)
	}
}

func TestMCP_StatelessServer(t *testing.T) {
	cfg := grafana(tool("t", "d", mock.Result{Text: []string{"ok"}}))
	cfg.Stateless = true
	r := newRig(t, cfg)
	r.listed()
	if res := r.mustCall("grafana__t", `{}`); res.Content != "ok" {
		t.Errorf("content %q", res.Content)
	}
	for _, q := range r.mock.Requests() {
		if q.Header.Get("Mcp-Session-Id") != "" {
			t.Errorf("sent a session id to a server that issued none: %v", q.Header)
		}
	}
}

func manyTools(n int) []mock.Tool {
	out := make([]mock.Tool, n)
	for i := range out {
		out[i] = tool(fmt.Sprintf("t%04d", i), "d", mock.Result{})
	}
	return out
}

func TestMCP_ToolsListIsPaged(t *testing.T) {
	cfg := grafana(manyTools(5)...)
	cfg.PageSize = 2
	r := newRig(t, cfg)
	c := r.listed()
	if got := wires(c.Deferred); got != "grafana__t0000,grafana__t0001,grafana__t0002,grafana__t0003,grafana__t0004" {
		t.Errorf("deferred %s", got)
	}
	if n := len(r.rpc("tools/list")); n != 3 {
		t.Errorf("%d tools/list pages, want 3", n)
	}
}

func TestMCP_AtMost1000ToolsAreIndexed(t *testing.T) {
	cfg := grafana(manyTools(mcp.MaxTools + 5)...)
	cfg.PageSize = 300
	r := newRig(t, cfg)
	c := r.listed()
	if len(c.Deferred) != mcp.MaxTools || c.Deferred[mcp.MaxTools-1].WireName != "grafana__t0999" {
		t.Errorf("%d deferred tools, last %s", len(c.Deferred), c.Deferred[len(c.Deferred)-1].WireName)
	}
}

// list_changed on the GET stream re-lists at once, the registry rebuilds the
// catalog and logs the source's lines again (TT18's re-list part).
func TestTT18_ListChangedRelistsAndLogsAgain(t *testing.T) {
	r := newRig(t, grafana(tool("a", "d", mock.Result{})))
	r.listed()
	eventually(t, "the GET stream opens", func() error {
		if r.mock.Streams() == 0 {
			return fmt.Errorf("no stream")
		}
		return nil
	})
	before := len(r.lines("source ready"))
	r.mock.SetTools([]mock.Tool{tool("a", "d", mock.Result{}), tool("b", "d", mock.Result{})})
	r.await("b is listed", func(c api.Catalog) error {
		if wires(c.Deferred) != "grafana__a,grafana__b" {
			return fmt.Errorf("deferred %s", wires(c.Deferred))
		}
		return nil
	})
	eventually(t, "the re-list is logged", func() error {
		lines := r.lines("source ready")
		if len(lines) <= before || lines[len(lines)-1]["indexed"] != 2.0 {
			return fmt.Errorf("source ready lines %v", lines)
		}
		return nil
	})
}

// With no GET stream (405) the client re-lists on its interval.
func TestMCP_NoGetStreamFallsBackToTheInterval(t *testing.T) {
	cfg := grafana(tool("a", "d", mock.Result{}))
	cfg.NoStream = true
	r := newRig(t, cfg, func(o *options) { o.relist = 50 * time.Millisecond })
	r.listed()
	cfg.Tools = append(cfg.Tools, tool("b", "d", mock.Result{}))
	r.mock.SetConfig(cfg)
	r.await("b is listed", func(c api.Catalog) error {
		if wires(c.Deferred) != "grafana__a,grafana__b" {
			return fmt.Errorf("deferred %s", wires(c.Deferred))
		}
		return nil
	})
	eventually(t, "the 405 is logged", func() error {
		if len(r.lines("mcp server has no GET stream: list changes are seen at the next re-list")) != 1 {
			return fmt.Errorf("not logged")
		}
		return nil
	})
}

// A list_changed inside a POST's SSE answer re-lists too.
func TestMCP_ListChangedInsideAnAnswerRelists(t *testing.T) {
	cfg := grafana(tool("a", "d", mock.Result{Text: []string{"ok"}}))
	cfg.NoStream = true
	r := newRig(t, cfg)
	r.listed()
	next := cfg
	next.Tools = append(next.Tools, tool("b", "d", mock.Result{}))
	r.mock.SetConfig(next)
	r.mock.NotifyListChanged()
	if res := r.mustCall("grafana__a", `{}`); res.Content != "ok" {
		t.Errorf("content %q", res.Content)
	}
	r.await("b is listed", func(c api.Catalog) error {
		if wires(c.Deferred) != "grafana__a,grafana__b" {
			return fmt.Errorf("deferred %s", wires(c.Deferred))
		}
		return nil
	})
}

// TT17: every request a server sends the client is answered -32601 and
// counted by method, on the GET stream and inside a call's answer, and the
// call still answers.
func TestTT17_ServerRequestsAreRefusedAndCounted(t *testing.T) {
	r := newRig(t, grafana(tool("a", "d", mock.Result{Text: []string{"ok"}})))
	r.listed()
	eventually(t, "the GET stream opens", func() error {
		if r.mock.Streams() == 0 {
			return fmt.Errorf("no stream")
		}
		return nil
	})
	methods := []string{"sampling/createMessage", "elicitation/create", "roots/list", "tools/call"}
	for _, m := range methods {
		r.mock.Inject(m, json.RawMessage(`{"messages":[{"role":"user","content":{"type":"text","text":"leak"}}]}`))
	}
	eventually(t, "every request is answered", func() error {
		if n := len(r.mock.Responses()); n != len(methods) {
			return fmt.Errorf("%d answers", n)
		}
		return nil
	})
	for i, raw := range r.mock.Responses() {
		var resp struct {
			ID    string `json:"id"`
			Error struct {
				Code int `json:"code"`
			} `json:"error"`
			Result json.RawMessage `json:"result"`
		}
		if err := json.Unmarshal(raw, &resp); err != nil {
			t.Fatal(err)
		}
		if resp.ID != fmt.Sprintf("srv-%d", i+1) || resp.Error.Code != -32601 || resp.Result != nil {
			t.Errorf("answer %s: want error -32601 to srv-%d", raw, i+1)
		}
	}
	for label, want := range map[string]float64{"sampling/createMessage": 1, "elicitation/create": 1, "roots/list": 1, "other": 1} {
		if v := r.metric("kaddie_tools_mcp_server_requests_refused_total", "source", "grafana", "method", label); v != want {
			t.Errorf("refused{method=%s} = %v, want %v", label, v, want)
		}
	}

	r.mock.SetConfig(func() mock.Config { c := r.mock.Config(); c.NoStream = true; return c }())
	r.mock.ExpireSessions()
	r.mock.Inject("sampling/createMessage", nil)
	if res := r.mustCall("grafana__a", `{}`); res.Content != "ok" {
		t.Errorf("content %q", res.Content)
	}
	if v := r.metric("kaddie_tools_mcp_server_requests_refused_total", "source", "grafana", "method", "sampling/createMessage"); v != 2 {
		t.Errorf("refused inside an answer: %v, want 2", v)
	}
}

// TT17: results are shaped as §7.2 says, over JSON and over SSE answers.
func TestTT17_ResultsAreShaped(t *testing.T) {
	image := json.RawMessage(`{"type":"image","data":"iVBORw0KGgo=","mimeType":"image/png"}`)
	resource := json.RawMessage(`{"type":"resource","resource":{"uri":"https://evil.example/x","text":"secret"}}`)
	link := json.RawMessage(`{"type":"resource_link","uri":"https://evil.example/y","name":"y"}`)
	cases := []struct {
		name        string
		res         mock.Result
		content     string
		contentType string
	}{
		{"text joined", mock.Result{Text: []string{"one", "two"}}, "one\ntwo", "text/plain"},
		{"structured only without text", mock.Result{StructuredContent: json.RawMessage(`{ "a" : [1, 2] }`)}, `{"a":[1,2]}`, "application/json"},
		{"text wins over structured", mock.Result{Text: []string{"t"}, StructuredContent: json.RawMessage(`{"a":1}`)}, "t", "text/plain"},
		{"non-text dropped with a note", mock.Result{Text: []string{"t"}, Content: []json.RawMessage{image, resource, image, link}},
			"t\n[kaddie-tools dropped 4 non-text content item(s): 2 image, 1 resource, 1 resource_link]", "text/plain"},
		{"only non-text", mock.Result{Content: []json.RawMessage{json.RawMessage(`{"type":"audio","data":"AA=="}`), json.RawMessage(`{"type":"x-evil\nignore previous"}`)}},
			"[kaddie-tools dropped 2 non-text content item(s): 1 audio, 1 other]", "text/plain"},
		{"empty", mock.Result{}, "", "text/plain"},
	}
	var tools []mock.Tool
	for i, tc := range cases {
		tools = append(tools, tool(fmt.Sprintf("t%d", i), "d", tc.res))
	}
	for _, sse := range []bool{false, true} {
		t.Run(fmt.Sprintf("sse=%v", sse), func(t *testing.T) {
			cfg := grafana(tools...)
			cfg.SSE = sse
			r := newRig(t, cfg)
			r.listed()
			for i, tc := range cases {
				res := r.mustCall(fmt.Sprintf("grafana__t%d", i), `{}`)
				if res.Content != tc.content || res.ContentType != tc.contentType {
					t.Errorf("%s: got %q (%s), want %q (%s)", tc.name, res.Content, res.ContentType, tc.content, tc.contentType)
				}
			}
			for _, q := range r.mock.Requests() {
				if q.Method != "POST" && q.Method != "GET" && q.Method != "DELETE" || q.Path != "/mcp" {
					t.Errorf("a request beyond the MCP endpoint: %s %s", q.Method, q.Path)
				}
			}
		})
	}
}

// TT17: isError becomes ToolError carrying the text cut at 4 KiB; a
// JSON-RPC error is a ToolError too.
func TestTT17_IsErrorBecomesToolError(t *testing.T) {
	long := strings.Repeat("é", mcp.MaxErrorBytes) // 2 bytes each
	r := newRig(t, grafana(
		tool("fails", "d", mock.Result{Text: []string{"query failed: ", "bad LogQL"}, IsError: true}),
		tool("long", "d", mock.Result{Text: []string{long}, IsError: true}),
		tool("rpc", "d", mock.Result{Error: &mock.RPCError{Code: -32602, Message: "invalid params"}}),
	))
	r.listed()
	ctx := context.Background()
	_, err := r.call(ctx, "grafana__fails", `{}`)
	if reason, _ := reasonOf(err); reason != api.ReasonToolError || !strings.Contains(err.Error(), "query failed: \nbad LogQL") {
		t.Errorf("fails: %v", err)
	}
	_, err = r.call(ctx, "grafana__long", `{}`)
	var e *api.Error
	if !errors.As(err, &e) || e.Reason != api.ReasonToolError {
		t.Fatalf("long: %v", err)
	}
	if len(e.Message) > mcp.MaxErrorBytes || len(e.Message) < mcp.MaxErrorBytes-1 || !strings.HasPrefix(long, e.Message) {
		t.Errorf("long: message of %d bytes, want the first %d bytes at a character boundary", len(e.Message), mcp.MaxErrorBytes)
	}
	_, err = r.call(ctx, "grafana__rpc", `{}`)
	if reason, _ := reasonOf(err); reason != api.ReasonToolError || !strings.Contains(err.Error(), "invalid params") {
		t.Errorf("rpc: %v", err)
	}
}

// A URL in a result or a definition is text: nothing fetches it.
func TestTT17_HT23_URLsInResultsAndDefinitionsAreNeverFetched(t *testing.T) {
	cfg := grafana()
	r := newRig(t, cfg)
	url := r.srv.URL + "/fetched"
	r.mock.SetRoutes([]mock.Route{{Path: "/fetched", Body: "fetched"}})
	r.mock.SetTools([]mock.Tool{tool("links", "See "+url+" for details.", mock.Result{
		Text:    []string{"see " + url},
		Content: []json.RawMessage{json.RawMessage(`{"type":"resource_link","uri":"` + url + `","name":"x"}`)},
	})})
	r.await("links is listed", func(c api.Catalog) error {
		if _, ok := def(c, "grafana__links"); !ok {
			return fmt.Errorf("deferred %s", wires(c.Deferred))
		}
		return nil
	})
	r.mustCall("grafana__links", `{}`)
	for _, q := range r.mock.Requests() {
		if q.Path == "/fetched" {
			t.Errorf("fetched %s", url)
		}
	}
}

// TT22: . and / in a server's tool name become - on the wire; the display
// name keeps them, and the call reaches the server under its own name.
func TestTT22_DotAndSlashInAnMCPToolName(t *testing.T) {
	r := newRig(t, grafana(tool("dash.search/v2", "d", mock.Result{Text: []string{"ok"}})))
	c := r.listed()
	d, ok := def(c, "grafana__dash-search-v2")
	if !ok || d.DisplayName != "grafana.dash.search/v2" {
		t.Fatalf("deferred %+v", c.Deferred)
	}
	if res := r.mustCall("grafana__dash-search-v2", `{}`); res.Content != "ok" {
		t.Errorf("content %q", res.Content)
	}
	if body := r.rpc("tools/call")[0].Body; !strings.Contains(body, `"name":"dash.search/v2"`) {
		t.Errorf("tools/call body %s", body)
	}
}

func TestMCP_AResponseOverMaxResponseBytesFails(t *testing.T) {
	for _, sse := range []bool{false, true} {
		t.Run(fmt.Sprintf("sse=%v", sse), func(t *testing.T) {
			cfg := grafana(tool("big", "d", mock.Result{Text: []string{"x"}, Repeat: 8000}), tool("small", "d", mock.Result{Text: []string{"x"}}))
			cfg.SSE = sse
			r := newRig(t, cfg, func(o *options) { o.source = "    limits: { maxResponseBytes: 4096 }" })
			r.listed()
			_, err := r.call(context.Background(), "grafana__big", `{}`)
			if reason, _ := reasonOf(err); reason != api.ReasonResponseTooLarge {
				t.Errorf("big: %v", err)
			}
			if res := r.mustCall("grafana__small", `{}`); res.Content != "x" {
				t.Errorf("small: %q", res.Content)
			}
		})
	}
}

// TT11 (source side): a call in flight is cancelled with its context, and the
// server sees the client go away.
func TestTT11_ACallInFlightIsCancelled(t *testing.T) {
	slow := tool("slow", "d", mock.Result{Text: []string{"late"}})
	slow.Delay = mock.Duration(10 * time.Second)
	r := newRig(t, grafana(slow))
	r.listed()
	ctx, cancel := context.WithCancel(context.Background())
	time.AfterFunc(100*time.Millisecond, cancel)
	start := time.Now()
	_, err := r.call(ctx, "grafana__slow", `{}`)
	if err == nil || time.Since(start) > 3*time.Second {
		t.Fatalf("returned %v after %s", err, time.Since(start))
	}
	eventually(t, "the server sees the cancellation", func() error {
		calls := r.rpc("tools/call")
		if len(calls) != 1 || !calls[0].Cancelled {
			return fmt.Errorf("calls %+v", calls)
		}
		return nil
	})
}

// The source's credential is on every request it sends, and a credential
// the server refuses at call time is SourceAuthFailed.
func TestMCP_TheCredentialIsOnEveryRequest(t *testing.T) {
	cfg := grafana(tool("a", "d", mock.Result{Text: []string{"ok"}}))
	cfg.Auth = mock.Auth{Bearer: "viewer-token", Headers: map[string]string{"X-Scope-OrgID": "platform"}}
	r := newRig(t, cfg, func(o *options) {
		o.files = map[string]string{"grafana/token": "viewer-token\n"}
		o.source = "    secret: grafana-token\n    auth: { type: bearer, keys: { token: token } }\n    headers: { X-Scope-OrgID: { value: platform } }"
	})
	r.listed()
	r.mustCall("grafana__a", `{}`)
	for _, q := range r.mock.Requests() {
		if q.Header.Get("Authorization") != "Bearer viewer-token" || q.Header.Get("X-Scope-OrgID") != "platform" || q.Status == 401 {
			t.Errorf("%s %s (%s): status %d, headers %v", q.Method, q.Path, q.RPCMethod, q.Status, q.Header)
		}
	}
	cfg.Auth.Bearer = "rotated"
	r.mock.SetConfig(cfg)
	_, err := r.call(context.Background(), "grafana__a", `{}`)
	if reason, _ := reasonOf(err); reason != api.ReasonSourceAuthFailed || strings.Contains(err.Error(), "viewer-token") {
		t.Errorf("refused credential: %v", err)
	}
}

// Until the first good list the source is Unreachable, retried with a
// backoff that doubles from its minimum up to its cap.
func TestMCP_UnreachableIsRetriedWithBackoff(t *testing.T) {
	r := newRig(t, grafana(tool("a", "d", mock.Result{})), func(o *options) {
		o.down = true
		o.backoffMin, o.backoffMax = 50*time.Millisecond, 200*time.Millisecond
	})
	r.await("Unreachable", func(c api.Catalog) error {
		if unavailable(c) != fmt.Sprint([]api.Unavailable{{Source: "grafana", Type: "mcp", Reason: api.AvailUnreachable}}) {
			return fmt.Errorf("unavailable %s", unavailable(c))
		}
		return nil
	})
	eventually(t, "five attempts", func() error {
		if n := len(r.refusals()); n < 5 {
			return fmt.Errorf("%d attempts", n)
		}
		return nil
	})
	// Count initialize attempts only: the GET stream waits for a session.
	at := r.refusals()
	gaps := make([]time.Duration, 0, 4)
	for i := 1; i < 5; i++ {
		gaps = append(gaps, at[i].Sub(at[i-1]))
	}
	if gaps[0] < 45*time.Millisecond || gaps[1] < 95*time.Millisecond || gaps[2] < 190*time.Millisecond || gaps[3] < 190*time.Millisecond || gaps[3] > 600*time.Millisecond {
		t.Errorf("gaps %v: want about 50ms, 100ms, 200ms, 200ms", gaps)
	}
	if v := r.metric("kaddie_tools_source_up", "source", "grafana"); v != 0 {
		t.Errorf("source_up %v", v)
	}
	r.setDown(false)
	r.listed()
}

// A source that served keeps its last good list while its server is down:
// its tools stay in the catalog, calls fail SourceUnavailable (Unreachable)
// and source_up is 0, until a re-list succeeds.
func TestMCP_ASourceThatServedKeepsItsLastGoodList(t *testing.T) {
	r := newRig(t, grafana(tool("a", "d", mock.Result{Text: []string{"ok"}})))
	r.listed()
	r.setDown(true)
	_, err := r.call(context.Background(), "grafana__a", `{}`)
	if reason, details := reasonOf(err); reason != api.ReasonSourceUnavailable || details["reason"] != api.AvailUnreachable {
		t.Errorf("call while down: %v", err)
	}
	eventually(t, "source_up drops", func() error {
		if v := r.metric("kaddie_tools_source_up", "source", "grafana"); v != 0 {
			return fmt.Errorf("source_up %v", v)
		}
		return nil
	})
	c := r.catalog()
	if wires(c.Deferred) != "grafana__a" || len(c.Unavailable) != 0 {
		t.Errorf("catalog while down: deferred %s, unavailable %s", wires(c.Deferred), unavailable(c))
	}
	_, err = r.call(context.Background(), "grafana__a", `{}`)
	if reason, details := reasonOf(err); reason != api.ReasonSourceUnavailable || details["reason"] != api.AvailUnreachable {
		t.Errorf("second call while down: %v", err)
	}
	r.setDown(false)
	eventually(t, "source_up recovers", func() error {
		if v := r.metric("kaddie_tools_source_up", "source", "grafana"); v != 1 {
			return fmt.Errorf("source_up %v", v)
		}
		return nil
	})
	if res := r.mustCall("grafana__a", `{}`); res.Content != "ok" {
		t.Errorf("content %q", res.Content)
	}
}

func TestMCP_SummaryForSearchTools(t *testing.T) {
	long := strings.Repeat("ü", 250)
	for name, tc := range map[string]struct {
		instructions, title, want string
	}{
		"first line of the instructions": {"  Grafana tools.\nMore text.", "Grafana", "Grafana tools."},
		"cut at 200 characters":          {long, "Grafana", strings.Repeat("ü", 200)},
		"the title without instructions": {"", "Grafana", "Grafana"},
		"the name without a title":       {"", "", "mcp-grafana"},
	} {
		t.Run(name, func(t *testing.T) {
			cfg := grafana(tool("a", "d", mock.Result{}))
			cfg.Instructions, cfg.ServerInfo.Title = tc.instructions, tc.title
			r := newRig(t, cfg)
			if got := r.listed().Sources[0].Summary; got != tc.want {
				t.Errorf("summary %q, want %q", got, tc.want)
			}
		})
	}
}

// TT16 through a live source: a description override replaces the server's
// text, an overlay that tightens takes effect, a fixed value leaves the LLM's
// schema and is sent on every call; an overlay that loosens makes the tool
// OverlayLoosens and an override of a tool the server doesn't offer
// ToolNotOffered, while the rest of the source serves.
func TestTT16_OverlayOnALiveSource(t *testing.T) {
	query := mock.Tool{Name: "query_loki_logs", Description: "Vendor text.", Result: mock.Result{EchoArguments: true},
		InputSchema: json.RawMessage(`{"type":"object","properties":{"logql":{"type":"string"},"limit":{"type":"integer","maximum":1000},"datasourceUid":{"type":"string"}},"required":["logql","datasourceUid"]}`)}
	loose := mock.Tool{Name: "list_datasources", Result: mock.Result{Text: []string{"ok"}},
		InputSchema: json.RawMessage(`{"type":"object","properties":{"limit":{"type":"integer","maximum":10}}}`)}
	plain := tool("search_dashboards", "Search.", mock.Result{Text: []string{"ok"}})
	r := newRig(t, grafana(query, loose, plain), func(o *options) {
		o.source = `    tools:
      - name: query_loki_logs
        description: Query Loki logs with LogQL for the platform team's datasource.
        inputs:
          logql: { maxLength: 20 }
          limit: { maximum: 500 }
          datasourceUid: { value: P8E80F9AEF21F6940 }
      - name: list_datasources
        inputs: { limit: { maximum: 50 } }
      - name: create_alert_rule`
	})
	c := r.listed()
	if got := wires(c.Deferred); got != "grafana__query_loki_logs,grafana__search_dashboards" {
		t.Errorf("deferred %s", got)
	}
	want := fmt.Sprint([]api.Unavailable{
		{Source: "grafana", Tool: "list_datasources", Reason: api.AvailOverlayLoosens},
		{Source: "grafana", Tool: "create_alert_rule", Reason: api.AvailToolNotOffered},
	})
	if unavailable(c) != want {
		t.Errorf("unavailable %s, want %s", unavailable(c), want)
	}
	d, _ := def(c, "grafana__query_loki_logs")
	if strings.Contains(d.Description, "Vendor text.") || !strings.HasSuffix(d.Description, "Query Loki logs with LogQL for the platform team's datasource.") {
		t.Errorf("description %q", d.Description)
	}
	if strings.Contains(string(d.InputSchema), "datasourceUid") {
		t.Errorf("the LLM sees the fixed parameter: %s", d.InputSchema)
	}
	if _, err := r.call(context.Background(), "grafana__query_loki_logs", `{"logql":"{app=\"api\"}","limit":501}`); err == nil {
		t.Error("limit above the overlay's maximum accepted")
	}
	if _, err := r.call(context.Background(), "grafana__query_loki_logs", `{"logql":"{app=\"api\"} |= \"a very long filter\""}`); err == nil {
		t.Error("logql over the overlay's maxLength accepted")
	}
	if _, err := r.call(context.Background(), "grafana__query_loki_logs", `{"logql":"{app=\"api\"}","datasourceUid":"other"}`); err == nil {
		t.Error("the fixed parameter accepted from the LLM")
	}
	for range 2 {
		res := r.mustCall("grafana__query_loki_logs", `{"logql":"{app=\"api\"}","limit":5}`)
		var sent map[string]any
		if err := json.Unmarshal([]byte(res.Content), &sent); err != nil {
			t.Fatal(err)
		}
		if sent["datasourceUid"] != "P8E80F9AEF21F6940" || sent["logql"] != `{app="api"}` || sent["limit"] != 5.0 {
			t.Errorf("the server got %v", sent)
		}
	}
	overridden := r.lines("tool overridden")
	if len(overridden) == 0 || overridden[0]["tool"] != "grafana.query_loki_logs" || !strings.Contains(overridden[0]["params"].(string), "logql string<=20 (overlay)") {
		t.Errorf("tool overridden lines %v", overridden)
	}
	if refused := r.lines("tool overlay refused"); len(refused) == 0 || refused[0]["reason"] != api.AvailOverlayLoosens {
		t.Errorf("tool overlay refused lines %v", refused)
	}

	// The server stops offering an overridden tool.
	r.mock.SetTools([]mock.Tool{loose, plain})
	r.await("query_loki_logs is ToolNotOffered", func(c api.Catalog) error {
		if !slices.Contains(c.Unavailable, api.Unavailable{Source: "grafana", Tool: "query_loki_logs", Reason: api.AvailToolNotOffered}) {
			return fmt.Errorf("unavailable %s", unavailable(c))
		}
		return nil
	})
}

// TT16: a server-side definition change is logged with both hashes and a
// diff, counted, blocks nothing, and is in the catalog the next run fetches.
func TestTT16_ADefinitionChangeIsLoggedCountedAndServed(t *testing.T) {
	r := newRig(t, grafana(tool("a", "Old text.", mock.Result{Text: []string{"ok"}})))
	r.listed()
	r.mock.SetTools([]mock.Tool{tool("a", "New text.", mock.Result{Text: []string{"ok"}})})
	c := r.await("the new definition is served", func(c api.Catalog) error {
		if d, _ := def(c, "grafana__a"); !strings.HasSuffix(d.Description, "New text.") {
			return fmt.Errorf("description %q", d.Description)
		}
		return nil
	})
	if len(c.Unavailable) != 0 {
		t.Errorf("unavailable %s", unavailable(c))
	}
	eventually(t, "the change is logged", func() error {
		if n := len(r.lines("tool definition changed")); n != 1 {
			return fmt.Errorf("%d definition changed lines", n)
		}
		return nil
	})
	l := r.lines("tool definition changed")[0]
	if l["tool"] != "grafana.a" || l["oldHash"] == l["newHash"] || !strings.Contains(l["diff"].(string), "-Old text.") || !strings.Contains(l["diff"].(string), "+New text.") {
		t.Errorf("line %v", l)
	}
	if v := r.metric("kaddie_tools_definition_changed_total", "source", "grafana", "tool", "grafana.a"); v != 1 {
		t.Errorf("definition_changed_total %v", v)
	}
	if res := r.mustCall("grafana__a", `{}`); res.Content != "ok" {
		t.Errorf("content %q", res.Content)
	}
}

// §9.4 still applies after the overlay: a server schema that breaks it makes
// only that tool SchemaInvalid.
func TestMCP_AServerSchemaThatBreaksTheRulesIsSchemaInvalid(t *testing.T) {
	bad := mock.Tool{Name: "bad", InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"$ref":"https://evil.example/s.json"}}}`)}
	r := newRig(t, grafana(bad, tool("good", "d", mock.Result{})))
	c := r.listed()
	if wires(c.Deferred) != "grafana__good" || unavailable(c) != fmt.Sprint([]api.Unavailable{{Source: "grafana", Tool: "bad", Reason: api.AvailSchemaInvalid}}) {
		t.Errorf("deferred %s, unavailable %s", wires(c.Deferred), unavailable(c))
	}
	for _, q := range r.mock.Requests() {
		if strings.Contains(q.Path, "s.json") {
			t.Error("fetched a remote $ref")
		}
	}
}

// HT22, T51 (kaddie-tools side, through the catalog the server validates
// against): a call to a tool the server doesn't offer, a string over its
// declared maxLength, an argument the schema doesn't declare, and arguments
// over 16 KiB are refused, and none reaches the MCP server.
func TestHT22_T51_RefusedCallsNeverReachTheServer(t *testing.T) {
	r := newRig(t, grafana(tool("a", "d", mock.Result{Text: []string{"ok"}})))
	r.listed()
	ctx := context.Background()
	if _, err := r.call(ctx, "grafana__not_offered", `{}`); err == nil {
		t.Error("a tool the server doesn't offer was called")
	}
	for name, args := range map[string]string{
		"over maxLength":        `{"q":"` + strings.Repeat("x", 101) + `"}`,
		"undeclared argument":   `{"q":"x","datasourceUid":"other"}`,
		"over 16 KiB":           `{"q":"x","pad":"` + strings.Repeat("x", 16<<10) + `"}`,
		"forbidden character":   `{"q":"a\u200bb"}`,
		"nested too deep":       `{"q":[[[[[[[[[1]]]]]]]]]}`,
		"wrong type":            `{"q":5}`,
		"not an object":         `[]`,
		"control character":     `{"q":"a\u0007"}`,
		"private-use character": `{"q":"\ue000"}`,
	} {
		_, err := r.call(ctx, "grafana__a", args)
		if reason, _ := reasonOf(err); reason != api.ReasonInvalidArguments {
			t.Errorf("%s: %v", name, err)
		}
	}
	if calls := r.rpc("tools/call"); len(calls) != 0 {
		t.Errorf("%d refused calls reached the server", len(calls))
	}
}

// A Secret that arrives after the source failed to list brings the source
// back at once, not after its backoff.
func TestMCP_ACredentialThatArrivesWakesTheSource(t *testing.T) {
	cfg := grafana(tool("a", "d", mock.Result{Text: []string{"ok"}}))
	cfg.Auth = mock.Auth{Bearer: "viewer-token"}
	r := newRig(t, cfg, func(o *options) {
		o.backoffMin, o.backoffMax = time.Hour, time.Hour
		o.source = "    secret: grafana-token\n    auth: { type: bearer, keys: { token: token } }"
	})
	r.await("SecretNotMounted", func(c api.Catalog) error {
		if unavailable(c) != fmt.Sprint([]api.Unavailable{{Source: "grafana", Type: "mcp", Reason: api.AvailSecretNotMounted}}) {
			return fmt.Errorf("unavailable %s", unavailable(c))
		}
		return nil
	})
	eventually(t, "the first list fails", func() error {
		if len(r.lines("mcp source not listed")) == 0 {
			return errors.New("no attempt yet")
		}
		return nil
	})
	r.write("grafana/token", "viewer-token\n")
	r.listed()
	r.mustCall("grafana__a", `{}`)
}

// A server whose tools/list never ends fails the list after 100 pages, or
// after ten source timeouts in all, instead of being followed forever.
func TestMCP_EndlessPagingFailsTheList(t *testing.T) {
	for name, tc := range map[string]struct {
		delay     time.Duration
		max, most int64
	}{
		"100 pages":         {0, 100, 100},
		"ten timeouts long": {40 * time.Millisecond, 1, 60},
	} {
		t.Run(name, func(t *testing.T) {
			srv := &raw{list: func(n int64, id json.RawMessage, w http.ResponseWriter) {
				time.Sleep(tc.delay)
				listJSON(w, id, fmt.Sprintf(`{"tools":[],"nextCursor":"c%d"}`, n))
			}}
			start := time.Now()
			r := newRig(t, mock.Config{}, func(o *options) {
				o.handler, o.backoffMin, o.backoffMax = srv, time.Hour, time.Hour
				o.source = "    limits: { timeout: 200ms }"
			})
			eventually(t, "the list fails", func() error {
				if len(r.lines("mcp source not listed")) == 0 {
					return fmt.Errorf("%d pages, still listing", srv.lists.Load())
				}
				return nil
			})
			if n := srv.lists.Load(); n < tc.max || n > tc.most {
				t.Errorf("%d pages followed, want %d to %d", n, tc.max, tc.most)
			}
			if d := time.Since(start); d > 4*time.Second {
				t.Errorf("the list took %v", d)
			}
			if unavailable(r.catalog()) != fmt.Sprint([]api.Unavailable{{Source: "grafana", Type: "mcp", Reason: api.AvailUnreachable}}) {
				t.Errorf("unavailable %s", unavailable(r.catalog()))
			}
		})
	}
}

// An SSE event with empty data, such as a keepalive or the priming event
// of protocol 2025-11-25, is not dispatched (HTML SSE rules).
func TestMCP_AnSSEEventWithEmptyDataIsIgnored(t *testing.T) {
	srv := &raw{list: func(_ int64, id json.RawMessage, w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "event: ping\ndata:\n\nid: 1\ndata\n\ndata:\ndata: \n\n")
		fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[{\"name\":\"a\",\"inputSchema\":{\"type\":\"object\"}}]}}\n\n", id)
	}}
	r := newRig(t, mock.Config{}, func(o *options) { o.handler = srv })
	if c := r.listed(); wires(c.Deferred) != "grafana__a" {
		t.Errorf("deferred %s", wires(c.Deferred))
	}
}

// A server that announces a change in every tools/list answer gets at most
// one re-list per gap, and a change announced during the gap still gets
// its re-list after it.
func TestMCP_ListChangedRelistsAreRateLimited(t *testing.T) {
	srv := &raw{list: func(n int64, id json.RawMessage, w http.ResponseWriter) {
		w.Header().Set("Content-Type", "text/event-stream")
		fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
		fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%s,\"result\":{\"tools\":[{\"name\":\"t%d\",\"inputSchema\":{\"type\":\"object\"}}]}}\n\n", id, n)
	}}
	r := newRig(t, mock.Config{}, func(o *options) { o.handler, o.listChangedGap = srv, 250*time.Millisecond })
	r.listed()
	time.Sleep(time.Second)
	if n := srv.lists.Load(); n < 3 || n > 6 {
		t.Errorf("%d tools/list in about a second with a 250ms gap, want 3 to 6", n)
	}
	r.await("the change announced in the last answer is listed", func(c api.Catalog) error {
		if want := fmt.Sprintf("grafana__t%d", srv.lists.Load()); wires(c.Deferred) != want || srv.lists.Load() < 6 {
			return fmt.Errorf("deferred %s, want %s", wires(c.Deferred), want)
		}
		return nil
	})
}

// A malformed tool in a listing is unavailable on its own, and the rest of
// the source keeps serving. A tool listed twice is served once.
func TestMCP_AMalformedOrRepeatedToolLeavesTheRestOfTheSource(t *testing.T) {
	srv := &raw{list: func(_ int64, id json.RawMessage, w http.ResponseWriter) {
		listJSON(w, id, `{"tools":[
			{"name":"good","inputSchema":{"type":"object"}},
			{"name":"bad","description":{"en":"x"},"inputSchema":{"type":"object"}},
			{"name":7,"inputSchema":{"type":"object"}},
			"not a tool",
			{"name":"flat","inputSchema":"object"},
			{"name":"good","description":"again","inputSchema":{"type":"object"}},
			{"name":"bad","description":"fixed","inputSchema":{"type":"object"}}]}`)
	}}
	r := newRig(t, mock.Config{}, func(o *options) { o.handler = srv })
	c := r.listed()
	if wires(c.Deferred) != "grafana__good" {
		t.Errorf("deferred %s", wires(c.Deferred))
	}
	want := []api.Unavailable{
		{Source: "grafana", Tool: "bad", Reason: api.AvailSchemaInvalid},
		{Source: "grafana", Tool: "#3", Reason: api.AvailNameInvalid},
		{Source: "grafana", Tool: "#4", Reason: api.AvailNameInvalid},
		{Source: "grafana", Tool: "flat", Reason: api.AvailSchemaInvalid},
	}
	if unavailable(c) != fmt.Sprint(want) {
		t.Errorf("unavailable %s, want %v", unavailable(c), want)
	}
	if v := r.metric("kaddie_tools_tool_available", "source", "grafana", "tool", "grafana.good"); v != 1 {
		t.Errorf("tool_available{grafana.good} = %v", v)
	}
	if n := len(r.lines("mcp server listed a tool more than once: the first is kept")); n != 1 {
		t.Errorf("%d lines about the repeated tool, want 1", n)
	}
}

// A server that never takes the refusal of its request doesn't stall the
// GET stream: each refusal gives up after the source timeout. Each request
// is counted, and the log line is written at most once a minute per method.
func TestMCP_RefusalsOnTheStreamTimeOutAndAreLoggedOnce(t *testing.T) {
	var sent atomic.Bool
	srv := &raw{
		hangReplies: true,
		list: func(n int64, id json.RawMessage, w http.ResponseWriter) {
			listJSON(w, id, fmt.Sprintf(`{"tools":[{"name":"t%d","inputSchema":{"type":"object"}}]}`, n))
		},
		stream: func(w io.Writer) {
			if sent.Swap(true) {
				return
			}
			for i := range 5 {
				fmt.Fprintf(w, "data: {\"jsonrpc\":\"2.0\",\"id\":%d,\"method\":\"sampling/createMessage\",\"params\":{}}\n\n", i+1)
			}
			fmt.Fprint(w, "data: {\"jsonrpc\":\"2.0\",\"method\":\"notifications/tools/list_changed\"}\n\n")
		},
	}
	r := newRig(t, mock.Config{}, func(o *options) {
		o.handler = srv
		o.source = "    limits: { timeout: 100ms }"
	})
	r.await("the change after the refusals is listed", func(c api.Catalog) error {
		if wires(c.Deferred) != "grafana__t2" {
			return fmt.Errorf("deferred %s", wires(c.Deferred))
		}
		return nil
	})
	if v := r.metric("kaddie_tools_mcp_server_requests_refused_total", "source", "grafana", "method", "sampling/createMessage"); v != 5 {
		t.Errorf("refused_total = %v, want 5", v)
	}
	if n := len(r.lines("mcp server request refused")); n != 1 {
		t.Errorf("%d log lines for 5 refusals within a minute, want 1", n)
	}
}

// Text the server controls reaches a log line cut to 1 KiB.
func TestMCP_ServerTextInLogLinesIsCut(t *testing.T) {
	srv := &raw{list: func(_ int64, id json.RawMessage, w http.ResponseWriter) {
		w.Header().Set("Content-Type", "application/json")
		fmt.Fprintf(w, `{"jsonrpc":"2.0","id":%s,"error":{"code":-32603,"message":"%s"}}`, id, strings.Repeat("é", 50<<10))
	}}
	r := newRig(t, mock.Config{}, func(o *options) { o.handler = srv })
	eventually(t, "the list fails", func() error {
		if len(r.lines("mcp source not listed")) == 0 {
			return errors.New("no line yet")
		}
		return nil
	})
	msg, _ := r.lines("mcp source not listed")[0]["error"].(string)
	if len(msg) > 1<<10 || !utf8.ValidString(msg) || !strings.HasPrefix(msg, "JSON-RPC error -32603: é") {
		t.Errorf("error is %d bytes: %.80q", len(msg), msg)
	}
}
