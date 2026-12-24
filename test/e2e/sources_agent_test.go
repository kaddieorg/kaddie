//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/agent"
	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/result"
	"github.com/kaddieorg/kaddie/test/mocks/mcp"
)

var wireNameRule = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,64}$`)

// TestTT8_TT16_TT17_TT21_TT22_TT23_TT25_T50_HT2_HT4_HT22_HT23_HT24_HT25_ExternalToolsThroughTheAgentOnKind
// drives the agent with the scripted mock LLM against the external sources:
// search_tools and hydration (TT25, HT22), wire and display names (TT22), the
// mcp overlay and a server-side definition change (TT16), result shaping and
// server requests (TT17, HT23), truncation (TT21), credentials (TT8),
// argument checks (TT23, HT22), namespace attribution and visibility (HT24),
// the agent's egress and credentials with these sources (T50, HT2, HT4), and
// Halted (HT25).
func TestTT8_TT16_TT17_TT21_TT22_TT23_TT25_T50_HT2_HT4_HT22_HT23_HT24_HT25_ExternalToolsThroughTheAgentOnKind(t *testing.T) {
	st := installSourcesStack(t, sourcesOptions{prometheus: true})
	tools := st.tools
	dst := egressTargets(t)
	pod := runningPod(t, toolsService)
	watch := watchEgress(t, pod.Status.PodIP)
	waitFor(t, 2*time.Minute, "the mcp source to be listed", func() bool {
		_, ok := toolByWire(tools.catalog(t), dashRenderWire)
		return ok
	})

	t.Run("TT25 TT22 HT22 the first prompt has search_tools and no mcp schema, and a search loads tools for the next request", func(t *testing.T) {
		mcpReset(t, st.mcp)
		st.mock.push(t,
			callStep("Let me find a tool that renders panels.", use("toolu_tt25_s", agent.ToolSearchTools, map[string]any{"query": "render dashboard panel"})),
			callStep("Rendering, and trying a tool I have not loaded.",
				use("toolu_tt25_r", dashRenderWire, map[string]any{"uid": "abc"}),
				use("toolu_tt25_u", "mock__fail_tool", map[string]any{})),
			textStep("The panel renders."),
		)
		calls := tools.metric(t, "kaddie_tools_calls_total", nil)
		unknown := tools.metric(t, "kaddie_tools_calls_total", map[string]string{"tool": "unknown"})
		sid, _ := st.startSession(t, "Render the checkout latency panel.")
		v := st.waitRunEnded(t, sid, 4*time.Minute)
		reqs := st.mock.state(t).Requests
		if len(reqs) != 3 {
			t.Fatalf("%d LLM requests, want 3", len(reqs))
		}

		first := requestToolDefs(t, reqs[0].Body)
		var search *llmTool
		for i, d := range first {
			if strings.HasPrefix(d.Name, "mock__") {
				t.Errorf("the first request carries the mcp tool %s", d.Name)
			}
			if d.Name == agent.ToolSearchTools {
				search = &first[i]
			}
		}
		if search == nil {
			t.Fatalf("the first request has no search_tools: %v", requestToolNames(t, reqs[0].Body))
		}
		summary := strings.SplitN(mcpInstructions, "\n", 2)[0]
		if !strings.Contains(search.Description, "- mock: "+summary) || strings.Contains(search.Description, "Second line") {
			t.Errorf("search_tools' description does not list the mock with the first line of its instructions:\n%s", search.Description)
		}
		var schema struct {
			Properties struct {
				Source struct {
					Enum []string `json:"enum"`
				} `json:"source"`
			} `json:"properties"`
		}
		if json.Unmarshal(search.InputSchema, &schema) != nil || !slices.Equal(schema.Properties.Source.Enum, []string{"mock"}) {
			t.Errorf("search_tools' source accepts %v, want only [mock]", schema.Properties.Source.Enum)
		}

		res := resultsByCall(t, v)
		loaded := res["toolu_tt25_s"].Loaded
		if len(loaded) == 0 || len(loaded) > 5 || !slices.Contains(loaded, dashRenderWire) {
			t.Fatalf("the search loaded %v, want at most 5 including %s", loaded, dashRenderWire)
		}
		// Each tool as the model sees it; the prompt-cache marker moves to
		// whichever tool is last.
		a, b := requestToolDefs(t, reqs[0].Body), requestToolDefs(t, reqs[1].Body)
		if len(b) != len(a)+len(loaded) {
			t.Fatalf("the second request has %d tools, want %d plus the %d loaded", len(b), len(a), len(loaded))
		}
		for i := range a {
			if a[i].Name != b[i].Name || a[i].Description != b[i].Description || !bytes.Equal(a[i].InputSchema, b[i].InputSchema) {
				t.Errorf("tool %d (%s) changed between the first and second request", i, a[i].Name)
			}
		}
		if got := requestToolNames(t, reqs[1].Body)[len(a):]; !slices.Equal(got, loaded) {
			t.Errorf("the appended tools are %v, want the loaded ones in load order %v", got, loaded)
		}
		// kaddie-tools counts a wire name it can't resolve as tool="unknown",
		// so a forwarded search_tools or unloaded call would show there; the
		// run's only call it may see is the render.
		if n := tools.metric(t, "kaddie_tools_calls_total", map[string]string{"tool": "unknown"}) - unknown; n != 0 {
			t.Errorf("kaddie-tools counted %v calls to an unknown tool during the run; the agent must answer search_tools itself", n)
		}
		if n := tools.metric(t, "kaddie_tools_calls_total", nil) - calls; n != 1 {
			t.Errorf("kaddie-tools counted %v calls during the run, want 1 (the render)", n)
		}

		// TT22: the call reached the server under its own name and is
		// recorded with the display name and source.
		call := callsByID(t, v)["toolu_tt25_r"]
		if call.Tool != "mock."+dashRenderTool || call.Source != "mock" {
			t.Errorf("tool_call = tool %q source %q, want mock.%s and mock", call.Tool, call.Source, dashRenderTool)
		}
		if r := res["toolu_tt25_r"]; r.Outcome != session.ToolOutcomeOk {
			t.Errorf("the loaded tool's call: %+v", r)
		}
		if n := len(toolCalls(mcpRequests(t, st.mcp), dashRenderTool)); n != 1 {
			t.Errorf("the mock received %d tools/call for %s, want 1", n, dashRenderTool)
		}
		for i, r := range reqs {
			for _, n := range requestToolNames(t, r.Body) {
				if !wireNameRule.MatchString(n) {
					t.Errorf("LLM request %d offers a tool named %q", i+1, n)
				}
			}
		}

		// HT22: a deferred tool that wasn't loaded is refused by the agent
		// and never reaches the server.
		if r := res["toolu_tt25_u"]; r.Outcome != session.ToolOutcomeRefused || !strings.Contains(r.Error, agent.ToolSearchTools) {
			t.Errorf("an unloaded mcp tool's call = %+v, want refused naming search_tools", r)
		}
		if n := len(toolCalls(mcpRequests(t, st.mcp), "fail_tool")); n != 0 {
			t.Errorf("the unloaded tool reached the mock %d times", n)
		}
	})

	t.Run("TT25 a resumed attempt restores the loaded tools from records", func(t *testing.T) {
		st.mock.push(t,
			callStep("Finding the render tool.", use("toolu_res_s", agent.ToolSearchTools, map[string]any{"query": "render dashboard panel"})),
			mockStep{Text: "Thinking it over.", DelayMs: 120_000},
			callStep("Rendering now.", use("toolu_res_r", dashRenderWire, map[string]any{"uid": "resumed"})),
			textStep("Rendered after the resume."),
		)
		sid, _ := st.startSession(t, "Render a panel, slowly.")
		waitFor(t, 2*time.Minute, "the run to wait on the model after its search", func() bool { return st.mock.state(t).Served >= 2 })
		agentPod := runningPod(t, agentDeployment)
		deleteIfPresent(t, &agentPod)
		v := st.waitRunEnded(t, sid, 6*time.Minute)
		if last := v.Summary.LastRun; last.Outcome != session.OutcomeCompleted {
			t.Fatalf("the run ended %s/%s (%q)", last.Outcome, last.Reason, last.Summary)
		}
		if len(v.of(session.TypeRunResumed)) == 0 {
			t.Fatal("no run_resumed record: the run was not resumed")
		}
		assembled := v.of(session.TypeContextAssembled)
		if got := dataOf[session.ContextAssembledData](t, assembled[len(assembled)-1]).LoadedTools; !slices.Contains(got, dashRenderWire) {
			t.Errorf("the resumed attempt's context_assembled has loadedTools %v", got)
		}
		reqs := st.mock.state(t).Requests
		if names := requestToolNames(t, reqs[len(reqs)-2].Body); !slices.Contains(names, dashRenderWire) {
			t.Errorf("the resumed attempt's request does not offer %s", dashRenderWire)
		}
		if r := resultsByCall(t, v)["toolu_res_r"]; r.Outcome != session.ToolOutcomeOk {
			t.Errorf("the loaded tool's call after the resume: %+v", r)
		}
	})

	t.Run("TT25 the 33rd loaded tool is refused with a message", func(t *testing.T) {
		var uses []mockToolUse
		for i, g := range fillerGroups {
			uses = append(uses, use(fmt.Sprintf("toolu_cap_%d", i), agent.ToolSearchTools, map[string]any{"query": g + " metrics", "source": "mock"}))
		}
		st.mock.push(t, callStep("Loading every metrics panel.", uses...), textStep("Loaded what I could."))
		sid, _ := st.startSession(t, "Load all the metrics tools.")
		v := st.waitRunEnded(t, sid, 4*time.Minute)
		res := resultsByCall(t, v)
		total := 0
		for i := range fillerGroups {
			total += len(res[fmt.Sprintf("toolu_cap_%d", i)].Loaded)
		}
		last := res[fmt.Sprintf("toolu_cap_%d", len(fillerGroups)-1)]
		if total != agent.MaxLoadedTools || !strings.Contains(last.Content, "Not loaded") || !strings.Contains(last.Content, "32") {
			t.Errorf("%d tools loaded; the last search said %q", total, last.Content)
		}
		reqs := st.mock.state(t).Requests
		if n := len(requestToolNames(t, reqs[1].Body)) - len(requestToolNames(t, reqs[0].Body)); n != agent.MaxLoadedTools {
			t.Errorf("the next request appended %d tools, want %d", n, agent.MaxLoadedTools)
		}
	})

	t.Run("TT16 an overlay tightens, fixes a value, replaces a description, and a loosening or missing tool is unavailable", func(t *testing.T) {
		c := tools.catalog(t)
		if r := unavailableReason(c, "mock", "loose_tool"); r != api.AvailOverlayLoosens {
			t.Errorf("loose_tool is %q, want %s", r, api.AvailOverlayLoosens)
		}
		if r := unavailableReason(c, "mock", "retired_tool"); r != api.AvailToolNotOffered {
			t.Errorf("retired_tool is %q, want %s", r, api.AvailToolNotOffered)
		}
		mcpReset(t, st.mcp)
		if _, e := tools.call(t, "mock__search_logs", map[string]any{"query": strings.Repeat("q", 150)}); e == nil || e.Reason != api.ReasonInvalidArguments {
			t.Errorf("150 characters over the overlay's maxLength 100 (the server allows 500): %v", e)
		}
		if n := len(toolCalls(mcpRequests(t, st.mcp), "search_logs")); n != 0 {
			t.Errorf("the refused call reached the mock %d times", n)
		}

		st.mock.push(t,
			callStep("Finding the report and dashboard tools.",
				use("toolu_ov_s1", agent.ToolSearchTools, map[string]any{"query": "canned report time window"}),
				use("toolu_ov_s2", agent.ToolSearchTools, map[string]any{"query": "dashboard title panels uid"})),
			callStep("Running the report.", use("toolu_ov_r", "mock__run_report", map[string]any{"window": "1h"})),
			textStep("Report done."),
		)
		sid, _ := st.startSession(t, "Run the hourly report.")
		v := st.waitRunEnded(t, sid, 4*time.Minute)
		reqs := st.mock.state(t).Requests
		defs := map[string]llmTool{}
		for _, d := range requestToolDefs(t, reqs[1].Body) {
			defs[d.Name] = d
		}
		report, ok := defs["mock__run_report"]
		if !ok {
			t.Fatalf("run_report was not loaded: %v", requestToolNames(t, reqs[1].Body))
		}
		if strings.Contains(string(report.InputSchema), `"format"`) {
			t.Errorf("the fixed parameter is in the LLM's schema: %s", report.InputSchema)
		}
		if d, ok := defs["mock__get_dashboard"]; !ok || !strings.Contains(d.Description, "Returns the dashboard title and its panels") || strings.Contains(d.Description, "Server text") {
			t.Errorf("get_dashboard's description = %q, want the override", d.Description)
		}
		if d, ok := toolByWire(tools.catalog(t), "mock__search_logs"); !ok || !strings.Contains(string(d.InputSchema), `"maxLength":100`) {
			t.Errorf("search_logs' served schema = %s, want maxLength 100", d.InputSchema)
		}
		if r := resultsByCall(t, v)["toolu_ov_r"]; r.Outcome != session.ToolOutcomeOk {
			t.Fatalf("run_report: %+v", r)
		}
		calls := toolCalls(mcpRequests(t, st.mcp), "run_report")
		if len(calls) != 1 || !strings.Contains(calls[0].Body, `"arguments":{"format":"json","window":"1h"}`) {
			t.Errorf("the mock received run_report as %v, want the fixed format merged in", calls)
		}
	})

	t.Run("TT16 TT18 a server-side definition change is logged with a diff, counted, blocks nothing and reaches the next run", func(t *testing.T) {
		const newDesc = "Search the mock log store, now with regex support."
		changed := mcpTools()
		changed = slices.DeleteFunc(changed, func(tl mcp.Tool) bool { return tl.Name == "get_dashboard" })
		changed[0].Description = newDesc
		changedAt := time.Now()
		if err := st.mcp.SetTools(ctx, changed); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = st.mcp.SetTools(ctx, mcpTools()) })
		var line logLine
		waitFor(t, 2*time.Minute, "the definition change to be logged", func() bool {
			for _, l := range tools.logs(t) {
				if l.str("msg") == "tool definition changed" && l.str("tool") == "mock.search_logs" {
					line = l
				}
			}
			return line != nil
		})
		if d := line.str("diff"); !strings.Contains(d, "-Search the mock log store for log lines") || !strings.Contains(d, "+"+newDesc) || line.str("oldHash") == line.str("newHash") {
			t.Errorf("the logged change = %v", line)
		}
		if n := tools.metric(t, "kaddie_tools_definition_changed_total", map[string]string{"source": "mock", "tool": "mock.search_logs"}); n != 1 {
			t.Errorf("kaddie_tools_definition_changed_total = %v, want 1", n)
		}
		c := tools.catalog(t)
		if d, _ := toolByWire(c, "mock__search_logs"); !strings.Contains(d.Description, newDesc) {
			t.Errorf("the catalog serves search_logs as %q", d.Description)
		}
		if r := unavailableReason(c, "mock", "get_dashboard"); r != api.AvailToolNotOffered {
			t.Errorf("the overridden get_dashboard the server stopped offering is %q, want %s", r, api.AvailToolNotOffered)
		}
		checkLogLinesMatchCatalog(t, relistLines(t, tools, changedAt), c, "mock")
		tools.mustCall(t, "mock__search_logs", map[string]any{"query": "still served"})

		st.mock.push(t,
			callStep("Searching logs.", use("toolu_dc_s", agent.ToolSearchTools, map[string]any{"query": "log lines regex"})),
			textStep("Found it."),
		)
		sid, _ := st.startSession(t, "Search the logs with a regex.")
		st.waitRunEnded(t, sid, 4*time.Minute)
		reqs := st.mock.state(t).Requests
		found := false
		for _, d := range requestToolDefs(t, reqs[1].Body) {
			found = found || d.Name == "mock__search_logs" && strings.Contains(d.Description, newDesc)
		}
		if !found {
			t.Errorf("the next run was not offered the changed definition: %v", requestToolNames(t, reqs[1].Body))
		}
	})

	t.Run("TT17 HT23 non-text content is dropped, isError is ToolError, server requests are refused and no URL is fetched", func(t *testing.T) {
		mcpReset(t, st.mcp)
		r := tools.mustCall(t, "mock__image_tool", map[string]any{})
		if !strings.Contains(r.Content, "chart of request rates below") || !strings.Contains(r.Content, "image") || !strings.Contains(r.Content, "resource_link") || strings.Contains(r.Content, "iVBORw0KGgo") {
			t.Errorf("a result with an image and a link = %q, want the text and a note of what was dropped", r.Content)
		}
		if _, e := tools.call(t, "mock__fail_tool", map[string]any{}); e == nil || e.Reason != api.ReasonToolError || !strings.Contains(e.Message, "report quota exceeded") {
			t.Errorf("isError: %v, want ToolError with the tool's text", e)
		}
		if r := tools.mustCall(t, "mock__url_tool", map[string]any{}); !strings.Contains(r.Content, fetchMe) {
			t.Errorf("url_tool = %q", r.Content)
		}
		methods := []string{"sampling/createMessage", "elicitation/create", "roots/list"}
		for _, m := range methods {
			if err := st.mcp.Inject(ctx, m, json.RawMessage(`{}`)); err != nil {
				t.Fatal(err)
			}
		}
		waitFor(t, time.Minute, "kaddie-tools to answer the server's requests", func() bool {
			resps, err := st.mcp.Responses(ctx)
			return err == nil && len(resps) >= len(methods)
		})
		resps, _ := st.mcp.Responses(ctx)
		for _, raw := range resps {
			var resp struct {
				Result json.RawMessage `json:"result"`
				Error  *struct {
					Code int `json:"code"`
				} `json:"error"`
			}
			if json.Unmarshal(raw, &resp) != nil || resp.Error == nil || resp.Error.Code != -32601 || resp.Result != nil {
				t.Errorf("kaddie-tools answered a server request with %s, want error -32601", raw)
			}
		}
		for _, m := range methods {
			if n := tools.metric(t, "kaddie_tools_mcp_server_requests_refused_total", map[string]string{"source": "mock", "method": m}); n < 1 {
				t.Errorf("kaddie_tools_mcp_server_requests_refused_total{method=%q} = %v", m, n)
			}
		}
		for _, req := range mcpRequests(t, st.mcp) {
			if strings.Contains(req.Path, "fetch") || strings.Contains(req.Path, "definition-url") {
				t.Errorf("something fetched %s", req.Path)
			}
		}
		if hasDst(watch.snapshot(), dst.alt) {
			t.Errorf("kaddie-tools connected to %s, the host of the URLs in results and definitions", dst.alt)
		}
	})

	t.Run("TT21 a result over maxResultBytes is cut and recorded, and a raised limit is not cut again", func(t *testing.T) {
		st.mock.push(t,
			callStep("Reading both reports.", use("toolu_tr_big", "api__big", map[string]any{}), use("toolu_tr_wide", "wide__big", map[string]any{})),
			textStep("Both read."),
		)
		sid, _ := st.startSession(t, "Read the big reports.")
		v := st.waitRunEnded(t, sid, 4*time.Minute)
		res := resultsByCall(t, v)
		big := res["toolu_tr_big"]
		total := len("€") * (100 << 10 / 3)
		switch {
		case !big.Truncated || big.OmittedBytes <= 0:
			t.Errorf("the 100 KiB result: truncated %v omitted %d", big.Truncated, big.OmittedBytes)
		case len(big.Content) > 64<<10 || !utf8.ValidString(big.Content):
			t.Errorf("the cut result is %d bytes, valid UTF-8 %v", len(big.Content), utf8.ValidString(big.Content))
		case !strings.HasSuffix(big.Content, result.Marker(big.OmittedBytes, total)):
			t.Errorf("the cut result ends %q, want the marker for %d of %d bytes", big.Content[len(big.Content)-120:], big.OmittedBytes, total)
		}
		wide := res["toolu_tr_wide"]
		if wide.Truncated || len(wide.Content) != 120<<10 {
			t.Errorf("the 120 KiB result at maxResultBytes 131072: truncated %v, %d bytes", wide.Truncated, len(wide.Content))
		}
		reqs := st.mock.state(t).Requests
		if body := st.mock.state(t).bodies()[len(reqs)-1]; !strings.Contains(body, strings.Repeat("w", 120<<10)) || !strings.Contains(body, result.Marker(big.OmittedBytes, total)) {
			t.Error("the LLM request does not carry the 120 KiB result whole and the cut one with its marker")
		}
	})

	t.Run("TT8 each credential reaches the mock exactly, and the canary is nowhere kaddie writes", func(t *testing.T) {
		mcpReset(t, st.mcp)
		mcpReset(t, st.mcpTLS)
		st.mock.push(t,
			callStep("Checking every source.",
				use("toolu_cr_api", "api__status", map[string]any{}),
				use("toolu_cr_basic", "basic__status", map[string]any{}),
				use("toolu_cr_mtls", "mtls__status", map[string]any{}),
				use("toolu_cr_denied", "api__denied", map[string]any{}),
				use("toolu_cr_echo", "api__echo", map[string]any{"item": "creds"})),
			textStep("All checked."),
		)
		sid, _ := st.startSession(t, "Check every source's status.")
		v := st.waitRunEnded(t, sid, 4*time.Minute)
		res := resultsByCall(t, v)
		for _, id := range []string{"toolu_cr_api", "toolu_cr_basic", "toolu_cr_mtls", "toolu_cr_echo"} {
			if res[id].Outcome != session.ToolOutcomeOk {
				t.Errorf("%s: %+v", id, res[id])
			}
		}
		if r := res["toolu_cr_denied"]; r.Outcome == session.ToolOutcomeOk || !strings.Contains(r.Error, api.ReasonSourceAuthFailed) {
			t.Errorf("a 401 through the agent = %+v, want SourceAuthFailed", r)
		}
		reqs := mcpRequests(t, st.mcp)
		apiReq := requestsUnder(reqs, "/api/status")
		basicReq := requestsUnder(reqs, "/basic/status")
		if len(apiReq) != 1 || len(basicReq) != 1 {
			t.Fatalf("the mock saw %d api and %d basic requests, want 1 each", len(apiReq), len(basicReq))
		}
		h := apiReq[0].Header
		if h.Get("Authorization") != "Bearer "+canaryToken || h.Get("X-Api-Key") != canaryAPIKey || h.Get("X-Client") != "kaddie" || len(h.Values("Authorization")) != 1 {
			t.Errorf("the bearer source sent Authorization %q X-Api-Key %q X-Client %q", h.Get("Authorization"), h.Get("X-Api-Key"), h.Get("X-Client"))
		}
		h = basicReq[0].Header
		if h.Get("Authorization") != basicAuth(canaryUser, canaryPassword) || h.Get("X-Api-Key") != "" || h.Get("X-Client") != "" {
			t.Errorf("the basic source sent Authorization %q and the bearer source's headers %q %q", h.Get("Authorization"), h.Get("X-Api-Key"), h.Get("X-Client"))
		}
		// The echo's result is the request as the source saw it, less the
		// credentials an admitted source never echoes (spec §6.1): it reaches
		// the LLM and the records, and must not carry what kaddie sent.
		echoReq := requestsUnder(reqs, "/api/echo/creds")
		if len(echoReq) != 1 || echoReq[0].Header.Get("Authorization") != "Bearer "+canaryToken || echoReq[0].Header.Get("X-Api-Key") != canaryAPIKey {
			t.Errorf("the echo call reached the mock as %+v, want one request with both credentials", echoReq)
		}
		echoed := decodeEcho(t, res["toolu_cr_echo"].Content)
		if echoed.RawPath != "/api/echo/creds" || echoed.Header.Get("X-Client") != "kaddie" {
			t.Errorf("the echo's result is not the request the mock saw: %+v", echoed)
		}
		for _, canary := range []string{canaryToken, canaryAPIKey} {
			if strings.Contains(res["toolu_cr_echo"].Content, canary) {
				t.Error("the echo's tool result carries a canary credential")
			}
		}
		tlsReqs := mcpRequests(t, st.mcpTLS)
		if len(tlsReqs) != 1 || tlsReqs[0].ClientCN != clientCN || tlsReqs[0].Header.Get("Authorization") != "" || tlsReqs[0].Status != http.StatusOK {
			t.Errorf("the mTLS mock saw %+v, want one request with client CN %s and no Authorization", tlsReqs, clientCN)
		}

		places := map[string]string{
			"the session's records": v.Raw,
			"the LLM requests":      strings.Join(st.mock.state(t).bodies(), "\n"),
			"kaddie-tools' log":     rawLogs(t, toolsService),
			"kaddie-agent's log":    rawLogs(t, agentDeployment),
			"kaddie-sessions' log":  rawLogs(t, sessionsService),
			"kaddie-tools' metrics": tools.scrape(t),
		}
		for where, text := range places {
			for _, canary := range []string{canaryToken, canaryAPIKey, canaryPassword} {
				if strings.Contains(text, canary) {
					t.Errorf("a canary credential is in %s", where)
				}
			}
		}
	})

	t.Run("T50 HT2 HT4 a run that calls http and mcp tools leaves the agent with no source connection or credential", func(t *testing.T) {
		checkSourcesIsolation(t, st)
	})

	t.Run("TT23 HT22 arguments are checked before anything leaves kaddie-tools", func(t *testing.T) {
		mcpReset(t, st.mcp)
		deep := any("leaf")
		for range 9 {
			deep = map[string]any{"n": deep}
		}
		for _, c := range []struct {
			name, wire string
			args       any
			reason     string
			field      string
		}{
			{"a tool the server doesn't offer", "mock__not_offered", map[string]any{}, api.ReasonUnknownTool, ""},
			{"over the declared maxLength", "mock__search_logs", map[string]any{"query": strings.Repeat("q", 101)}, api.ReasonInvalidArguments, "query"},
			{"over 16 KiB", "mock__search_logs", map[string]any{"query": "q", "pad": strings.Repeat("p", 17<<10)}, api.ReasonInvalidArguments, ""},
			{"nested over 8 deep", "mock__deep", map[string]any{"doc": deep}, api.ReasonInvalidArguments, "doc"},
			{"a control character", "mock__deep", map[string]any{"doc": map[string]any{"s": "bell\u0007"}}, api.ReasonInvalidArguments, "doc"},
			{"a Cf character", "mock__deep", map[string]any{"doc": map[string]any{"s": "zero\u200bwidth"}}, api.ReasonInvalidArguments, "doc"},
			{"a Co character", "mock__deep", map[string]any{"doc": map[string]any{"s": "private\ue000use"}}, api.ReasonInvalidArguments, "doc"},
			{"an http input failing its pattern", "guarded__lookup", map[string]any{"name": "Upper"}, api.ReasonInvalidArguments, "name"},
			{"an http input over its maxLength", "guarded__lookup", map[string]any{"name": "abcdefghijk"}, api.ReasonInvalidArguments, "name"},
			{"an http input with a control character", "guarded__lookup", map[string]any{"name": "ok", "note": "tab\u0001"}, api.ReasonInvalidArguments, "note"},
			{"an http call over 16 KiB", "guarded__lookup", map[string]any{"name": "ok", "note": strings.Repeat("n", 17<<10)}, api.ReasonInvalidArguments, ""},
		} {
			_, e := tools.call(t, c.wire, c.args)
			if e == nil || e.Reason != c.reason {
				t.Errorf("%s: %v, want %s", c.name, e, c.reason)
				continue
			}
			if c.field != "" && !strings.Contains(e.Message+fmt.Sprint(e.Details), c.field) {
				t.Errorf("%s: the refusal %q (%v) does not name %s", c.name, e.Message, e.Details, c.field)
			}
		}
		for _, tool := range []string{"search_logs", "deep", "not_offered"} {
			if n := len(toolCalls(mcpRequests(t, st.mcp), tool)); n != 0 {
				t.Errorf("a refused %s call reached the mock %d times", tool, n)
			}
		}
		if hasDst(watch.snapshot(), dst.guard) {
			t.Fatal("a refused http call connected to its source")
		}

		// A string with no maxLength is accepted up to the arguments limit,
		// and that call does go out.
		note := strings.Repeat("n", 15<<10)
		if e := decodeEcho(t, tools.mustCall(t, "guarded__lookup", map[string]any{"name": "ok", "note": note}).Content); !strings.Contains(e.Query, note) {
			t.Error("the 15 KiB note did not reach the source whole")
		}
		waitFor(t, 10*time.Second, "the capture to see the accepted call", func() bool { return hasDst(watch.snapshot(), dst.guard) })

		// Through the agent, the refusal comes back as the call's result.
		st.mock.push(t, callStep("Looking it up.", use("toolu_ia", "guarded__lookup", map[string]any{"name": "NOPE"})), textStep("It was refused."))
		sid, _ := st.startSession(t, "Look up NOPE.")
		v := st.waitRunEnded(t, sid, 4*time.Minute)
		if r := resultsByCall(t, v)["toolu_ia"]; r.Outcome != session.ToolOutcomeRefused || !strings.Contains(r.Error, "/name") {
			t.Errorf("an invalid call through the agent = %+v, want refused naming the field", r)
		}
	})

	t.Run("HT24 external calls record no namespaces and do not widen who can read the session", func(t *testing.T) {
		nsA, nsB := "e2e-ht24-a", "e2e-ht24-b"
		for _, ns := range []string{nsA, nsB} {
			ensureNamespace(t, ns)
			apply(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "app", Namespace: ns}, Data: map[string]string{"k": "v"}})
		}
		st.mock.push(t,
			callStep("Reading the app config, its metrics and searching for the log tool.",
				use("toolu_ht24_cm", "get_resource", map[string]any{"kind": "ConfigMap", "namespace": nsA, "name": "app"}),
				use("toolu_ht24_prom", "prometheus__query_metrics", map[string]any{"promqlExpr": `up{namespace="` + nsB + `"}`}),
				use("toolu_ht24_s", agent.ToolSearchTools, map[string]any{"query": "search log lines"})),
			callStep("Searching the logs.", use("toolu_ht24_mcp", "mock__search_logs", map[string]any{"query": "error"})),
			textStep("Nothing alarming."),
		)
		sid, _ := st.startSession(t, "Is app in "+nsA+" healthy?")
		v := st.waitRunEnded(t, sid, 4*time.Minute)
		if !slices.Equal(v.Summary.Namespaces, []string{nsA}) || v.Summary.ClusterWide {
			t.Errorf("summary namespaces %v clusterWide %v, want [%s] and false", v.Summary.Namespaces, v.Summary.ClusterWide, nsA)
		}
		res, calls := resultsByCall(t, v), callsByID(t, v)
		for _, id := range []string{"toolu_ht24_prom", "toolu_ht24_mcp"} {
			if res[id].Outcome != session.ToolOutcomeOk {
				t.Errorf("%s: %+v", id, res[id])
			}
			if c := calls[id]; len(c.Namespaces) != 0 || c.ClusterWide || len(c.Objects) != 0 {
				t.Errorf("external call %s recorded namespaces %v clusterWide %v objects %v", id, c.Namespaces, c.ClusterWide, c.Objects)
			}
		}

		// A control session that read namespace b.
		st.mock.push(t,
			callStep("Reading the other app.", use("toolu_ht24_b", "get_resource", map[string]any{"kind": "ConfigMap", "namespace": nsB, "name": "app"})),
			textStep("Read it."),
		)
		other, _ := st.startSession(t, "Is app in "+nsB+" healthy?")
		st.waitRunEnded(t, other, 4*time.Minute)

		const email = "ht24-viewer@example.com"
		grantSessionUse(t, email, "kaddie-e2e-ht24", nsA)
		if code, body := st.doAs(t, assertionFor(t, email), http.MethodGet, "/v1/sessions/"+sid, nil); code != http.StatusOK {
			t.Errorf("a user with pods/log in %s only reading the session: %d %s", nsA, code, body)
		}
		if code, _ := st.doAs(t, assertionFor(t, email), http.MethodGet, "/v1/sessions/"+other, nil); code == http.StatusOK {
			t.Errorf("the same user can read a session that read %s", nsB)
		}
	})

	t.Run("HT25 Halted: kaddie-tools refuses every call within 5 s and cancels the one in flight", func(t *testing.T) {
		t.Cleanup(func() { setE2EMode(t, v1.ModeEnabled) })
		mcpReset(t, st.mcp)
		inflight := make(chan *api.Error, 1)
		var halted time.Time
		go func() {
			_, e := tools.call(t, "mock__slow_tool", map[string]any{})
			inflight <- e
		}()
		waitFor(t, 20*time.Second, "the slow call to reach the mock", func() bool {
			return len(toolCalls(mcpRequests(t, st.mcp), "slow_tool")) == 1
		})
		setE2EMode(t, v1.ModeHalted)
		halted = time.Now()
		select {
		case e := <-inflight:
			if e == nil || e.Reason != api.ReasonHalted {
				t.Errorf("the call in flight ended with %v, want Halted", e)
			}
			if d := time.Since(halted); d > 5*time.Second {
				t.Errorf("the call in flight ended %s after the halt", d)
			}
		case <-time.After(10 * time.Second):
			t.Error("the call in flight was not cancelled within 10 s of the halt")
		}
		refusedAll := func() bool {
			for _, c := range []struct{ wire, args string }{{"api__status", `{}`}, {"mock__search_logs", `{"query":"x"}`}, {"prometheus__query_metrics", `{"promqlExpr":"up"}`}, {"list_api_resources", `{}`}} {
				if _, e := tools.call(t, c.wire, json.RawMessage(c.args)); e == nil || e.Reason != api.ReasonHalted {
					return false
				}
			}
			var c api.Catalog
			e := tools.request(t, http.MethodGet, api.PathCatalog, nil, &c)
			return e != nil && e.Reason == api.ReasonHalted
		}
		waitFor(t, 10*time.Second, "every call to be refused", refusedAll)
		if d := time.Since(halted); d > 5*time.Second {
			t.Errorf("kaddie-tools refused every call only %s after the halt", d)
		}
		waitFor(t, 30*time.Second, "the mock to record the cancelled call", func() bool {
			calls := toolCalls(mcpRequests(t, st.mcp), "slow_tool")
			return len(calls) == 1 && calls[0].Cancelled
		})
		setE2EMode(t, v1.ModeEnabled)
		waitFor(t, 30*time.Second, "calls to be served again", func() bool {
			_, e := tools.call(t, "api__status", map[string]any{})
			return e == nil
		})
	})

	t.Run("HT23 nothing left kaddie-tools except to the configured sources", func(t *testing.T) {
		dst.onlyTo(t, watch.stop(t, pod.Status.PodIP))
	})
}

func resultsByCall(t *testing.T, v sessionView) map[string]session.ToolResultData {
	t.Helper()
	out := map[string]session.ToolResultData{}
	for _, r := range v.of(session.TypeToolResult) {
		d := dataOf[session.ToolResultData](t, r)
		out[d.CallID] = d
	}
	return out
}

func callsByID(t *testing.T, v sessionView) map[string]session.ToolCallData {
	t.Helper()
	out := map[string]session.ToolCallData{}
	for _, r := range v.of(session.TypeToolCall) {
		d := dataOf[session.ToolCallData](t, r)
		out[d.CallID] = d
	}
	return out
}

// grantSessionUse lets an OIDC user use kaddie (kaddie-operator) and read pod
// logs in the given namespaces only.
func grantSessionUse(t *testing.T, email, name string, namespaces ...string) {
	t.Helper()
	user := []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "User", Name: oidcInfo.UsernamePrefix + email}}
	logs := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name + "-logs"},
		Rules: []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{"get"}}}}
	use := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name + "-use"},
		RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "kaddie-operator"}, Subjects: user}
	objs := []client.Object{logs, use}
	for _, ns := range namespaces {
		objs = append(objs, &rbacv1.RoleBinding{ObjectMeta: metav1.ObjectMeta{Name: name + "-logs", Namespace: ns},
			RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: logs.Name}, Subjects: user})
	}
	for _, o := range objs {
		apply(t, o)
		t.Cleanup(func() { deleteIfPresent(t, o) })
	}
}
