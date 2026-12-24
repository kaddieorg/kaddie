package main

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/llm/anthropic"
)

// These tests drive the mock with the production adapter, so a change to
// either side that breaks the SSE contract fails here, without a cluster.

func start(t *testing.T, s Script) (*anthropic.Provider, *Mock, *httptest.Server) {
	t.Helper()
	m := NewMock(s)
	api := httptest.NewServer(m.Handler())
	t.Cleanup(api.Close)
	admin := httptest.NewServer(m.AdminHandler())
	t.Cleanup(admin.Close)
	key := filepath.Join(t.TempDir(), "apiKey")
	if err := os.WriteFile(key, []byte("sk-test\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	p, err := anthropic.New(anthropic.Config{Provider: "anthropic", Endpoint: api.URL, Model: "claude-mock", CredentialsFile: key, MaxOutputTokens: 1024, Timeout: 10 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return p, m, admin
}

func user(text string) llm.Request {
	return llm.Request{Messages: []llm.Message{{Role: llm.RoleUser, Blocks: []llm.Block{{Text: &text}}}}}
}

func TestMock_ServesScriptedStepsToTheAnthropicAdapter(t *testing.T) {
	long := strings.Repeat("diagnosis é ", 20)
	p, _, _ := start(t, Script{Steps: []Step{
		{Text: long, ToolUses: []ToolUse{
			{Name: "list_resources", Input: json.RawMessage(`{"kind": "Pod", "namespace": "shop"}`)},
			{ID: "toolu_x", Name: "get_resource", Input: json.RawMessage(`{"kind":"Pod","name":"web-é"}`)},
		}, Usage: Usage{InputTokens: 4000, OutputTokens: 77}},
		{Text: "done"},
	}})

	r1, err := p.Complete(context.Background(), user("why is web down?"))
	if err != nil {
		t.Fatal(err)
	}
	if r1.Text != long || r1.StopReason != "tool_use" || len(r1.ToolCalls) != 2 {
		t.Fatalf("step 1 = %+v", r1)
	}
	a, b := r1.ToolCalls[0], r1.ToolCalls[1]
	if a.ID != "toolu_0_0" || a.Name != "list_resources" || string(a.Arguments) != `{"kind":"Pod","namespace":"shop"}` {
		t.Errorf("call 0 = %+v (%s)", a, a.Arguments)
	}
	if b.ID != "toolu_x" || string(b.Arguments) != `{"kind":"Pod","name":"web-é"}` {
		t.Errorf("call 1 = %+v (%s)", b, b.Arguments)
	}
	if r1.Usage.InputTokens != 4000 || r1.Usage.OutputTokens != 77 {
		t.Errorf("usage = %+v", r1.Usage)
	}

	r2, err := p.Complete(context.Background(), user("again"))
	if err != nil {
		t.Fatal(err)
	}
	if r2.Text != "done" || r2.StopReason != "end_turn" || len(r2.ToolCalls) != 0 || r2.Usage.InputTokens != defaultInputTokens {
		t.Errorf("step 2 = %+v", r2)
	}
}

func TestMock_RecordsRequestsAndAnExhaustedScriptIsANonRetryableError(t *testing.T) {
	p, _, admin := start(t, Script{Steps: []Step{{Text: "only"}}})
	if _, err := p.Complete(context.Background(), user("secret-marker-1")); err != nil {
		t.Fatal(err)
	}
	_, err := p.Complete(context.Background(), user("secret-marker-2"))
	var le *llm.Error
	if err == nil || !strings.Contains(err.Error(), "script is exhausted") {
		t.Fatalf("second call: %v", err)
	}
	if !errors.As(err, &le) || le.Retryable {
		t.Errorf("exhaustion must not be retryable: %v", err)
	}

	st := adminState(t, admin.URL)
	if st.Served != 1 || st.Remaining != 0 || len(st.Requests) != 2 {
		t.Fatalf("state = served %d remaining %d requests %d", st.Served, st.Remaining, len(st.Requests))
	}
	if !st.Requests[0].HasCredential || !strings.Contains(string(st.Requests[0].Body), "secret-marker-1") || !strings.Contains(string(st.Requests[1].Body), "secret-marker-2") {
		t.Errorf("recorded = %+v", st.Requests)
	}
	if st.Requests[0].Path != "/v1/messages" {
		t.Errorf("path = %q", st.Requests[0].Path)
	}
}

func TestMock_AdminPushesAScriptAndResets(t *testing.T) {
	p, _, admin := start(t, Script{})
	put := func(body string) int {
		req, _ := http.NewRequest(http.MethodPut, admin.URL+"/admin/script", strings.NewReader(body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	for name, bad := range map[string]string{
		"not json":       `{`,
		"unknown field":  `{"steps":[],"extra":1}`,
		"empty step":     `{"steps":[{}]}`,
		"non-object arg": `{"steps":[{"toolUses":[{"name":"x","input":[1]}]}]}`,
		"nameless tool":  `{"steps":[{"toolUses":[{"input":{}}]}]}`,
	} {
		if code := put(bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, code)
		}
	}
	if code := put(`{"steps":[{"text":"pushed"}]}`); code != http.StatusNoContent {
		t.Fatalf("push: %d", code)
	}
	if r, err := p.Complete(context.Background(), user("a")); err != nil || r.Text != "pushed" {
		t.Fatalf("after push: %+v, %v", r, err)
	}
	res, err := http.Post(admin.URL+"/admin/reset", "", nil)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if st := adminState(t, admin.URL); st.Served != 0 || len(st.Requests) != 0 || st.Remaining != 1 {
		t.Errorf("after reset: %+v", st)
	}
	if r, err := p.Complete(context.Background(), user("b")); err != nil || r.Text != "pushed" {
		t.Fatalf("after reset: %+v, %v", r, err)
	}
}

func TestParseScript_IsStrict(t *testing.T) {
	if _, err := parseScript([]byte(`{"steps":[{"text":"hi"}]}`)); err != nil {
		t.Fatal(err)
	}
	if _, err := parseScript([]byte(`{"steps":[{"text":"hi","bogus":1}]}`)); err == nil {
		t.Error("an unknown field was accepted")
	}
}

func adminState(t *testing.T, base string) state {
	t.Helper()
	res, err := http.Get(base + "/admin/requests")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var st state
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

func TestMock_DelayMsHoldsTheReplyBack(t *testing.T) {
	p, _, _ := start(t, Script{Steps: []Step{{Text: "slow", DelayMs: 300}}})
	began := time.Now()
	r, err := p.Complete(context.Background(), user("hello"))
	if err != nil {
		t.Fatal(err)
	}
	if took := time.Since(began); took < 300*time.Millisecond || r.Text != "slow" {
		t.Errorf("reply %q after %s, want %q held back at least 300ms", r.Text, took, "slow")
	}
}

// after is a request whose conversation already holds turns assistant
// messages, as an agent's does after that many steps.
func after(first string, turns int) llm.Request {
	r := user(first)
	for range turns {
		said, next := "said", "result"
		r.Messages = append(r.Messages,
			llm.Message{Role: llm.RoleAssistant, Blocks: []llm.Block{{Text: &said}}},
			llm.Message{Role: llm.RoleUser, Blocks: []llm.Block{{Text: &next}}})
	}
	return r
}

func TestMock_RoutesScriptEachConversationApartFromTheSharedScript(t *testing.T) {
	p, _, admin := start(t, Script{})
	put := func(path, body string) int {
		req, _ := http.NewRequest(http.MethodPut, admin.URL+path, strings.NewReader(body))
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		res.Body.Close()
		return res.StatusCode
	}
	for name, bad := range map[string]string{
		"no match":               `{"routes":[{"steps":[{"text":"x"}]}]}`,
		"no steps":               `{"routes":[{"match":"x"}]}`,
		"bad step":               `{"routes":[{"match":"x","steps":[{}]}]}`,
		"repeated step with IDs": `{"routes":[{"match":"x","repeat":true,"steps":[{"toolUses":[{"id":"a","name":"n","input":{}}]}]}]}`,
	} {
		if code := put("/admin/routes", bad); code != http.StatusBadRequest {
			t.Errorf("%s: %d, want 400", name, code)
		}
	}
	routes := `{"routes":[
		{"match":"trigger flood\n","steps":[{"text":"flood step 1"},{"text":"flood step 2"}]},
		{"match":"trigger runaway\n","repeat":true,"steps":[{"toolUses":[{"name":"again","input":{}}]}]}]}`
	if code := put("/admin/routes", routes); code != http.StatusNoContent {
		t.Fatalf("routes: %d", code)
	}
	// A script pushed afterwards keeps the routes.
	if code := put("/admin/script", `{"steps":[{"text":"shared 1"},{"text":"shared 2"}]}`); code != http.StatusNoContent {
		t.Fatalf("script: %d", code)
	}
	say := func(r llm.Request) llm.Response {
		t.Helper()
		resp, err := p.Complete(context.Background(), r)
		if err != nil {
			t.Fatal(err)
		}
		return resp
	}
	flood := "Started by: x (trigger), trigger flood\n"
	// Two conversations of one trigger, interleaved with a human's: each route
	// answer depends only on its own conversation.
	for _, c := range []struct {
		req  llm.Request
		want string
	}{
		{after(flood, 0), "flood step 1"},
		{after("why?", 0), "shared 1"},
		{after(flood, 0), "flood step 1"},
		{after(flood, 1), "flood step 2"},
		{after("why?", 1), "shared 2"},
	} {
		if got := say(c.req).Text; got != c.want {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
	ids := map[string]bool{}
	for turn := range 3 {
		r := say(after("trigger runaway\n", turn))
		if len(r.ToolCalls) != 1 {
			t.Fatalf("turn %d: %+v", turn, r)
		}
		ids[r.ToolCalls[0].ID] = true
	}
	if len(ids) != 3 {
		t.Errorf("the repeated step reused call IDs: %v", ids)
	}
	if _, err := p.Complete(context.Background(), after(flood, 2)); err == nil || !strings.Contains(err.Error(), "is exhausted") {
		t.Errorf("past a route's last step: %v", err)
	}
	if st := adminState(t, admin.URL); st.Served != 2 || st.Remaining != 0 {
		t.Errorf("routed calls moved the shared cursor: served %d remaining %d", st.Served, st.Remaining)
	}
}

// requestWithResults is a turn after two tool calls, as the agent sends it.
func requestWithResults(results ...string) llm.Request {
	ask := "why does the app fail?"
	req := user(ask)
	for i, r := range results {
		id := "toolu_" + string(rune('a'+i))
		req.Messages = append(req.Messages,
			llm.Message{Role: llm.RoleAssistant, Blocks: []llm.Block{{ToolUse: &llm.ToolUse{ID: id, Name: "get_resource", Arguments: json.RawMessage(`{}`)}}}},
			llm.Message{Role: llm.RoleUser, Blocks: []llm.Block{{ToolResult: &llm.ToolResult{ToolUseID: id, Content: r}}}})
	}
	return req
}

func TestMock_EchoRepeatsWhatTheRequestCarried(t *testing.T) {
	p, _, _ := start(t, Script{Steps: []Step{
		{Text: "seen: {{echo}}", Echo: &Echo{From: EchoRequestText, After: "MARK", Runes: 9}},
		{ToolUses: []ToolUse{{Name: "update_case_file", Input: json.RawMessage(`{"document":{"findings":[{"text":"{{echo}}"}]}}`)}},
			Echo: &Echo{From: EchoLastToolResult, After: "MARK", Runes: 200}},
	}})
	req := requestWithResults("first MARK one <tag>", "second MARK \"two\"\n<é>")

	r1, err := p.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	if r1.Text != "seen: MARK one " {
		t.Errorf("echo of the request's text = %q, want the first occurrence cut at 9 runes", r1.Text)
	}
	r2, err := p.Complete(context.Background(), req)
	if err != nil {
		t.Fatal(err)
	}
	var args struct {
		Document struct {
			Findings []struct{ Text string }
		}
	}
	if err := json.Unmarshal(r2.ToolCalls[0].Arguments, &args); err != nil {
		t.Fatal(err)
	}
	if got, want := args.Document.Findings[0].Text, "MARK \"two\"\n<é>"; got != want {
		t.Errorf("echo of the last tool result = %q, want %q", got, want)
	}
}

func TestMock_EchoFailsWhenTheRequestDoesNotCarryTheText(t *testing.T) {
	p, _, _ := start(t, Script{Steps: []Step{
		{Text: "{{echo}}", Echo: &Echo{From: EchoLastToolResult, After: "MARK", Runes: 10}},
	}})
	// The first result carries it; the last one, which is asked for, doesn't.
	_, err := p.Complete(context.Background(), requestWithResults("MARK", "nothing"))
	if err == nil || !strings.Contains(err.Error(), "does not carry") {
		t.Fatalf("err = %v", err)
	}
}

func TestMock_RefusesAnEchoThatCannotWork(t *testing.T) {
	for name, st := range map[string]Step{
		"unknown source": {Text: "{{echo}}", Echo: &Echo{From: "system", After: "a", Runes: 1}},
		"no after":       {Text: "{{echo}}", Echo: &Echo{From: EchoRequestText, Runes: 1}},
		"no length":      {Text: "{{echo}}", Echo: &Echo{From: EchoRequestText, After: "a"}},
		"no mark":        {Text: "plain", Echo: &Echo{From: EchoRequestText, After: "a", Runes: 1}},
	} {
		if err := (Script{Steps: []Step{st}}).validate(); err == nil {
			t.Errorf("%s: accepted", name)
		}
	}
}
