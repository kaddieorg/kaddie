package agent

import (
	"context"
	"encoding/json"
	"errors"
	"reflect"
	"regexp"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/llm/mock"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/prompts"
)

// killed runs the claim with a context that kill() cancels: the agent is gone
// from that point, with whatever it had not yet appended lost.
func (h *harness) killed(ctx context.Context) {
	h.t.Helper()
	err := h.agent().Execute(ctx, h.claimed())
	if !errors.Is(err, context.Canceled) {
		h.t.Fatalf("Execute = %v, want the agent killed", err)
	}
	if h.conn.ended != nil {
		h.t.Fatal("a killed agent ended the run")
	}
}

// reclaim is kaddie-sessions handing the run to a new agent after the lease
// lapsed: the agent was down for gap, and the run is claimed again.
func (h *harness) reclaim(attempt int, gap time.Duration, steps ...mock.Step) {
	h.t.Helper()
	h.advance(gap)
	h.conn.seed(h.t, h.runID, "kaddie-sessions", session.TypeRunQueued, session.RunQueued{Attempt: attempt, QueuedBy: session.QueuedByHuman, Reason: session.ReasonLeaseLost})
	h.conn.seed(h.t, h.runID, "kaddie-sessions", session.TypeRunClaimed, session.RunClaimed{Attempt: attempt, LeaseSeconds: 60, LeaseTokenHash: "sha256:y"})
	h.attempt = attempt
	h.conn.ended = nil
	h.useMock(steps...)
}

// seedTurn writes an llm_turn of the run as an earlier attempt left it.
func seedTurn(t *testing.T, h *harness, text string, wrap bool, calls ...session.ToolCallRef) {
	t.Helper()
	h.conn.seed(t, h.runID, Actor, session.TypeLLMTurn, session.LLMTurn{
		Model: "mock-model", PromptVersion: "v1", PromptHash: "sha256:x", InputTokens: 100, OutputTokens: 10,
		AssistantText: text, ToolCalls: calls, WrapUp: wrap,
	})
}

func ref(id, name, args string) session.ToolCallRef {
	return session.ToolCallRef{ID: id, Name: name, Arguments: json.RawMessage(args)}
}

// resumed is the run_resumed records of the session.
func resumed(h *harness) []session.RunResumedData {
	return records[session.RunResumedData](h.conn, session.TypeRunResumed)
}

func toolCalled(h *harness, name string) int {
	n := 0
	for _, c := range h.tools.called() {
		if c == name {
			n++
		}
	}
	return n
}

func resultText(req llm.Request, id string) (string, bool) {
	for _, m := range req.Messages {
		for _, b := range m.Blocks {
			if b.ToolResult != nil && b.ToolResult.ToolUseID == id {
				return b.ToolResult.Content, true
			}
		}
	}
	return "", false
}

func TestHT32_AKillAfterAReadCallBeforeItsResultIsResumedAndTheCallRunsAgain(t *testing.T) {
	steps1 := []mock.Step{mcalls("looking", 100, 10, call("c1", "get_resource", `{"kind":"Deployment","namespace":"payments","name":"api"}`))}
	steps2 := []mock.Step{msay("api is fine", 120, 12)}
	handler := func(kill func()) func(string, json.RawMessage) (api.CallResult, error) {
		return func(name string, _ json.RawMessage) (api.CallResult, error) {
			kill()
			return api.CallResult{Tool: name, Content: "kind: Deployment", Attribution: api.Attribution{Namespaces: []string{"payments"}}}, nil
		}
	}

	// Attempt 1 dies as the read returns, before its tool_call and tool_result.
	h := newMockHarness(t, nil, steps1...)
	ctx, kill := context.WithCancel(context.Background())
	h.tools.handler = handler(kill)
	h.killed(ctx)
	if n := len(records[session.ToolResultData](h.conn, session.TypeToolResult)); n != 0 {
		t.Fatalf("attempt 1 left %d tool_results", n)
	}

	h.tools.handler = handler(func() {})
	h.reclaim(2, time.Hour, steps2...)
	h.mustRun()

	end := h.mustEnd()
	if end.Outcome != session.OutcomeCompleted || end.Reason != ReasonDone {
		t.Fatalf("end = %+v", end)
	}
	rr := resumed(h)
	if len(rr) != 1 || rr[0].Attempt != 2 || rr[0].Reason != "LeaseLost" || !reflect.DeepEqual(rr[0].ReexecutedToolCalls, []string{"c1"}) ||
		len(rr[0].ReconciledProposals) != 0 || len(rr[0].InterruptedToolCalls) != 0 {
		t.Fatalf("run_resumed = %+v", rr)
	}
	if got := toolCalled(h, "get_resource"); got != 2 {
		t.Errorf("the read ran %d times, want once per attempt", got)
	}
	calls := records[session.ToolCallData](h.conn, session.TypeToolCall)
	if len(calls) != 1 || calls[0].CallID != "c1" || !reflect.DeepEqual(calls[0].Namespaces, []string{"payments"}) {
		t.Errorf("tool_call records = %+v, want the re-executed call recorded as a normal one", calls)
	}
	if res := toolResultByCall(t, h, "c1"); res.Outcome != session.ToolOutcomeOk || res.Content != "kind: Deployment" {
		t.Errorf("tool_result = %+v", res)
	}
	if text, ok := resultText(h.mock().Requests()[0], "c1"); !ok || !strings.Contains(text, "kind: Deployment") {
		t.Errorf("the resumed attempt's first request carries the call's result as %q", text)
	}

	// The counters are the sum of both attempts: what one attempt would have counted.
	ref := newMockHarness(t, nil, append(steps1, steps2...)...)
	ref.tools.handler = handler(func() {})
	ref.mustRun()
	got, want := foldAll(t, h.conn.all(), "run_1").Counters, foldAll(t, ref.conn.all(), "run_1").Counters
	if got != want || got.Turns != 2 || got.ToolCalls != 1 || got.InputTokens != 220 {
		t.Errorf("counters after resume = %+v, one attempt = %+v", got, want)
	}
	sameRequestModuloAttempt(t, h.mock().Requests()[0], ref.mock().Requests()[1])
}

func TestHT32_AKillAfterTheAPIServerAcceptedAProposalGivesItsRecordAndNoDuplicate(t *testing.T) {
	h := newMockHarness(t, nil,
		mcalls("proposing", 100, 10, call("p1", ToolPropose, proposeArgs)),
	)
	h.tools.catalog = withPropose(testCatalog())
	ctx, kill := context.WithCancel(context.Background())
	h.tools.handler = func(string, json.RawMessage) (api.CallResult, error) {
		res := h.acceptProposal("proposal-1")
		kill()
		return res, nil
	}
	h.killed(ctx)
	if n := len(records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)); n != 0 {
		t.Fatalf("attempt 1 recorded %d proposals before dying", n)
	}

	h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
		t.Errorf("kaddie-tools was called with %s: the resumed attempt re-submitted", name)
		return api.CallResult{}, errors.New("unexpected")
	}
	h.reclaim(2, 10*time.Minute, msay("proposed", 120, 12))
	h.mustRun()

	created := records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)
	if len(created) != 1 || created[0].Name != "proposal-1" || created[0].UID != "uid-proposal-1" || len(created[0].Evidence) != 1 ||
		!strings.Contains(string(created[0].Spec), `"runId":"run_1"`) {
		t.Fatalf("proposal_created = %+v", created)
	}
	rr := resumed(h)
	if len(rr) != 1 || !reflect.DeepEqual(rr[0].ReconciledProposals, []string{"proposal-1"}) || len(rr[0].InterruptedToolCalls) != 0 || len(rr[0].ReexecutedToolCalls) != 0 {
		t.Fatalf("run_resumed = %+v", rr)
	}
	res := toolResultByCall(t, h, "p1")
	var ack proposalAck
	if json.Unmarshal([]byte(res.Content), &ack) != nil || res.Outcome != session.ToolOutcomeOk || ack.Name != "proposal-1" {
		t.Errorf("the dangling call's result = %+v, want the proposal", res)
	}
	if text, ok := resultText(h.mock().Requests()[0], "p1"); !ok || !strings.Contains(text, "proposal-1") {
		t.Errorf("the model was shown %q for the call", text)
	}
	if c := foldAll(t, h.conn.all(), "run_1").Counters; c.Proposals != 1 || c.ToolCalls != 1 || c.Turns != 2 {
		t.Errorf("counters = %+v", c)
	}
	// The call, the copy and the result went in one batch.
	var batch []string
	for _, b := range h.conn.appends {
		if slices.Contains(b, session.TypeProposalCreated) {
			batch = b
		}
	}
	if !slices.Equal(batch, []string{session.TypeToolCall, session.TypeProposalCreated, session.TypeToolResult}) {
		t.Errorf("the reconciling batch = %v", batch)
	}
}

func TestResumeRecordsADanglingProposeWithNoProposalAsInterruptedAndNeverResubmits(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("proposing", 100, 10, call("p1", ToolPropose, proposeArgs)))
	h.tools.catalog = withPropose(testCatalog())
	ctx, kill := context.WithCancel(context.Background())
	h.tools.handler = func(string, json.RawMessage) (api.CallResult, error) {
		kill() // the agent dies before kaddie-tools accepts anything
		return api.CallResult{}, errors.New("connection reset")
	}
	h.killed(ctx)
	h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
		t.Errorf("kaddie-tools was called with %s", name)
		return api.CallResult{}, errors.New("unexpected")
	}

	h.reclaim(2, time.Minute, msay("will not propose", 120, 12))
	h.mustRun()

	res := toolResultByCall(t, h, "p1")
	if res.Outcome != session.ToolOutcomeInterrupted || !strings.Contains(res.Error, "no proposal was created") {
		t.Fatalf("result = %+v", res)
	}
	rr := resumed(h)
	if len(rr) != 1 || !reflect.DeepEqual(rr[0].InterruptedToolCalls, []string{"p1"}) || len(rr[0].ReconciledProposals) != 0 {
		t.Fatalf("run_resumed = %+v", rr)
	}
	if n := len(records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)); n != 0 {
		t.Errorf("%d proposals recorded", n)
	}
	text, _ := resultText(h.mock().Requests()[0], "p1")
	if !strings.Contains(text, "Call the proposal tool again if you still want to propose") {
		t.Errorf("the model was told %q", text)
	}
	if c := foldAll(t, h.conn.all(), "run_1").Counters; c.Proposals != 0 || c.ToolCalls != 1 {
		t.Errorf("counters = %+v: the interrupted call is a call, not a proposal", c)
	}
}

func TestResumeReappliesTheCaseFileAfterReconcilingTheProposalItNames(t *testing.T) {
	h := newMockHarness(t, nil, msay("done", 120, 12))
	h.tools.catalog = withPropose(testCatalog())
	seedTurn(t, h, "", false,
		ref("p1", ToolPropose, proposeArgs),
		ref("u1", ToolUpdateCaseFile, `{"document":{"proposals":[{"name":"proposal-1","intent":"scale the api"}],"findings":[{"text":"the api is out of memory"}]}}`),
	)
	h.acceptProposal("proposal-1")
	h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
		t.Errorf("kaddie-tools was called with %s", name)
		return api.CallResult{}, errors.New("unexpected")
	}
	h.attempt = 2
	h.conn.seed(t, "run_1", "kaddie-sessions", session.TypeRunClaimed, session.RunClaimed{Attempt: 2, LeaseSeconds: 60})
	h.mustRun()

	cf := records[session.CaseFileData](h.conn, session.TypeCaseFile)
	if len(cf) != 1 || cf[0].Version != 1 || !strings.Contains(string(cf[0].Document), "proposal-1") {
		t.Fatalf("case_file = %+v: the reconciled proposal was not known when the case file was re-applied", cf)
	}
	res := toolResultByCall(t, h, "u1")
	if res.Outcome != session.ToolOutcomeOk || !strings.Contains(res.Content, "version 1") {
		t.Errorf("update_case_file result = %+v", res)
	}
	rr := resumed(h)
	if len(rr) != 1 || !reflect.DeepEqual(rr[0].ReconciledProposals, []string{"proposal-1"}) || !reflect.DeepEqual(rr[0].ReexecutedToolCalls, []string{"u1"}) {
		t.Errorf("run_resumed = %+v", rr)
	}
}

func TestResumeRecordsAProposalNoOpenCallExplainsFromTheLiveObject(t *testing.T) {
	h := newMockHarness(t, nil, msay("done", 120, 12))
	h.tools.catalog = withPropose(testCatalog())
	seedTurn(t, h, "", false, ref("r1", "list_resources", `{"kind":"Pod"}`))
	h.conn.seed(t, "run_1", Actor, session.TypeToolCall, session.ToolCallData{CallID: "r1", Tool: "list_resources", Arguments: json.RawMessage(`{"kind":"Pod"}`), Namespaces: []string{}, Objects: []session.ObjectRef{}})
	h.conn.seed(t, "run_1", Actor, session.TypeToolResult, session.ToolResultData{CallID: "r1", Tool: "list_resources", Outcome: session.ToolOutcomeOk, Content: "pods"})
	h.acceptProposal("proposal-7")
	h.attempt = 2
	h.conn.seed(t, "run_1", "kaddie-sessions", session.TypeRunClaimed, session.RunClaimed{Attempt: 2, LeaseSeconds: 60})
	h.mustRun()

	created := records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)
	if len(created) != 1 || created[0].Name != "proposal-7" {
		t.Fatalf("proposal_created = %+v", created)
	}
	if rr := resumed(h); len(rr) != 1 || !reflect.DeepEqual(rr[0].ReconciledProposals, []string{"proposal-7"}) || len(rr[0].ReexecutedToolCalls) != 0 {
		t.Errorf("run_resumed = %+v", rr)
	}
	if c := foldAll(t, h.conn.all(), "run_1").Counters; c.Proposals != 1 {
		t.Errorf("counters = %+v", c)
	}
}

func TestAResumeThatFindsEverythingRecordedOnlyWritesRunResumedAndNeverDuplicates(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("proposing", 100, 10, call("p1", ToolPropose, proposeArgs)))
	h.tools.catalog = withPropose(testCatalog())
	ctx, kill := context.WithCancel(context.Background())
	h.tools.handler = func(string, json.RawMessage) (api.CallResult, error) {
		res := h.acceptProposal("proposal-1")
		kill()
		return res, nil
	}
	h.killed(ctx)

	// Attempt 2 reconciles and dies at its first model call; attempt 3 finds it all recorded.
	ctx2, kill2 := context.WithCancel(context.Background())
	h.reclaim(2, time.Minute)
	h.llm = nil
	h.prov = &scripted{steps: []step{{before: kill2, err: context.Canceled}}}
	h.killed(ctx2)
	h.reclaim(3, time.Minute, msay("done", 100, 10))
	h.mustRun()

	if n := len(records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)); n != 1 {
		t.Errorf("proposal_created = %d after three attempts", n)
	}
	rr := resumed(h)
	if len(rr) != 2 || rr[1].Attempt != 3 || len(rr[1].ReconciledProposals) != 0 || len(rr[1].InterruptedToolCalls) != 0 || len(rr[1].ReexecutedToolCalls) != 0 {
		t.Errorf("run_resumed = %+v", rr)
	}
	if res := toolResultByCall(t, h, "p1"); res.Outcome != session.ToolOutcomeOk {
		t.Errorf("p1 = %+v", res)
	}
}

func TestResumeEndsARunWhoseLastTurnAlreadyFinishedIt(t *testing.T) {
	t.Run("a reply without tool calls", func(t *testing.T) {
		h := newMockHarness(t, nil)
		seedTurn(t, h, "The payments api needs more memory.", false)
		h.attempt = 2
		h.conn.seed(t, "run_1", "kaddie-sessions", session.TypeRunClaimed, session.RunClaimed{Attempt: 2, LeaseSeconds: 60})
		h.mustRun()
		end := h.mustEnd()
		if end.Outcome != session.OutcomeCompleted || end.Reason != ReasonDone || end.Summary != "The payments api needs more memory." {
			t.Errorf("end = %+v", end)
		}
		if n := len(h.mock().Requests()); n != 0 {
			t.Errorf("the model was called %d times to say it again", n)
		}
	})
	t.Run("the wrap-up", func(t *testing.T) {
		h := newMockHarness(t, nil)
		seedTurn(t, h, "ok", false, ref("c1", "list_resources", `{"kind":"Pod"}`))
		h.conn.seed(t, "run_1", Actor, session.TypeToolCall, session.ToolCallData{CallID: "c1", Tool: "list_resources", Arguments: json.RawMessage(`{"kind":"Pod"}`), Namespaces: []string{}, Objects: []session.ObjectRef{}})
		h.conn.seed(t, "run_1", Actor, session.TypeToolResult, session.ToolResultData{CallID: "c1", Tool: "list_resources", Outcome: session.ToolOutcomeOk, Content: "pods"})
		h.conn.seed(t, "run_1", Actor, session.TypeBudgetHit, session.BudgetHitData{Budget: BudgetTurns, Limit: 20})
		seedTurn(t, h, "Out of turns; the api is crash looping.", true, ref("c2", "list_resources", `{"kind":"Pod"}`))
		h.attempt = 2
		h.conn.seed(t, "run_1", "kaddie-sessions", session.TypeRunClaimed, session.RunClaimed{Attempt: 2, LeaseSeconds: 60})
		h.mustRun()
		end := h.mustEnd()
		if end.Outcome != session.OutcomeCompleted || end.Reason != ReasonMaxTurns || end.Summary != "Out of turns; the api is crash looping." {
			t.Errorf("end = %+v", end)
		}
		if n := len(h.mock().Requests()); n != 0 || len(h.tools.called()) != 0 {
			t.Errorf("the model was called %d times and tools %v after the wrap-up", n, h.tools.called())
		}
		if res := toolResultByCall(t, h, "c2"); res.Outcome != session.ToolOutcomeRefused {
			t.Errorf("the wrap-up's dangling call = %+v, want it refused as it would have been", res)
		}
	})
}

func TestHT34_AgentPart_HaltedAtReclaimAbortsTheRunWithoutAnLLMCall(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("looking", 100, 10, call("c1", "get_resource", `{"kind":"Pod","name":"a"}`)))
	ctx, kill := context.WithCancel(context.Background())
	h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
		kill()
		return api.CallResult{Tool: name, Content: "x"}, nil
	}
	h.killed(ctx)

	h.tools.handler = nil
	h.tools.setMode("Halted")
	h.reclaim(2, time.Minute, msay("must not be asked", 1, 1))
	h.mustRun()

	end := h.mustEnd()
	if end.Outcome != session.OutcomeAborted || end.Reason != ReasonHalted {
		t.Errorf("end = %+v", end)
	}
	if n := len(h.mock().Requests()); n != 0 {
		t.Errorf("the model saw %d requests at a halted reclaim", n)
	}
	if got := h.tools.called(); len(got) != 1 {
		t.Errorf("tools were called %v: the dangling read ran at a halted reclaim", got)
	}
}

func TestHT34_AgentPart_TimeBetweenAttemptsIsNotCountedButRunningTimeIs(t *testing.T) {
	for _, tc := range []struct {
		name        string
		attempt2    time.Duration
		wantWallHit bool
	}{
		{"15m and 2m of running time in a 20m budget", 2 * time.Minute, false},
		{"15m and 10m of running time in a 20m budget", 10 * time.Minute, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			h := newMockHarness(t, nil,
				mcalls("slow", 100, 10, call("c1", "list_resources", `{"kind":"Pod"}`)),
				mcalls("more", 100, 10, call("c2", "list_resources", `{"kind":"Node"}`)),
			)
			ctx, kill := context.WithCancel(context.Background())
			h.tools.handler = func(name string, args json.RawMessage) (api.CallResult, error) {
				if strings.Contains(string(args), "Node") {
					kill()
				} else {
					h.advance(15 * time.Minute)
				}
				return api.CallResult{Tool: name, Content: "x"}, nil
			}
			h.killed(ctx)

			h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
				h.advance(tc.attempt2)
				return api.CallResult{Tool: name, Content: "x"}, nil
			}
			// The agent was down for two hours: far more than the whole budget.
			h.reclaim(2, 2*time.Hour, msay("all done", 100, 10), msay("wrapped up", 100, 10))
			h.mustRun()

			end := h.mustEnd()
			hit := records[session.BudgetHitData](h.conn, session.TypeBudgetHit)
			if tc.wantWallHit {
				if len(hit) != 1 || hit[0].Budget != BudgetWallClock || end.Reason != ReasonWallClock || end.Outcome != session.OutcomeCompleted {
					t.Errorf("budget_hit = %+v, end = %+v, want the wall clock spent by 25m of running", hit, end)
				}
				return
			}
			if len(hit) != 0 || end.Reason != ReasonDone {
				t.Errorf("budget_hit = %+v, end = %+v: the time between attempts was counted", hit, end)
			}
		})
	}
}

func TestResumedRequestsAreWhatTheRecordsRenderTo(t *testing.T) {
	h := newMockHarness(t, nil,
		mcalls("one", 100, 10, call("c1", "get_resource", `{"kind":"Pod","name":"a"}`)),
		mcalls("two", 100, 10, call("c2", "list_resources", `{"kind":"Pod"}`)),
	)
	ctx, kill := context.WithCancel(context.Background())
	h.tools.handler = func(name string, args json.RawMessage) (api.CallResult, error) {
		if name == "list_resources" {
			kill()
		}
		return api.CallResult{Tool: name, Content: "result of " + name + " " + string(args)}, nil
	}
	h.killed(ctx)
	// The world moved on: the re-executed read sees the current state.
	h.tools.handler = func(name string, args json.RawMessage) (api.CallResult, error) {
		return api.CallResult{Tool: name, Content: "NEWER result of " + name + " " + string(args)}, nil
	}
	h.reclaim(2, time.Hour, mcalls("three", 100, 10, call("c3", "get_resource", `{"kind":"Pod","name":"b"}`)), msay("done", 100, 10))
	h.mustRun()

	reqs := h.mock().Requests()
	all := h.conn.all()
	set, _ := prompts.Load(prompts.DefaultVersion)
	static, err := NewStatic(set, prompts.SourceHuman, Offer{Tools: reqs[0].Tools}, LiveProposals{}, h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	i := 0
	for _, r := range all {
		if r.Type != session.TypeLLMTurn {
			continue
		}
		var attempt2 bool
		for _, c := range all {
			if c.Type == session.TypeRunResumed && c.Seq < r.Seq {
				attempt2 = true
			}
		}
		if !attempt2 {
			continue
		}
		// A fresh process holds nothing: what it sent is a function of the records before the turn.
		if want := Render(foldUntil(t, all, "run_1", r.Seq), static); !reflect.DeepEqual(reqs[i], want) {
			t.Errorf("request %d of attempt 2 is not what the records render to", i+1)
		}
		i++
	}
	if i != len(reqs) || i != 2 {
		t.Fatalf("compared %d of %d requests", i, len(reqs))
	}
	if text, _ := resultText(reqs[0], "c2"); !strings.Contains(text, "NEWER result") {
		t.Errorf("the model saw %q for the re-executed call, want current state", text)
	}
	if text, _ := resultText(reqs[0], "c1"); strings.Contains(text, "NEWER") || !strings.Contains(text, "result of get_resource") {
		t.Errorf("the model saw %q for attempt 1's call, want the recorded result", text)
	}
}

var attemptLine = regexp.MustCompile(`attempt 2`)
var namespacesLine = regexp.MustCompile(`Namespaces read in this session: [^
]*`)
var fenceTag = regexp.MustCompile(`data-[0-9a-f]{12}`)

// sameRequestModuloAttempt fails unless two requests are equal but for the
// header's attempt number and the namespaces line (and so its data-block tag,
// a hash of the content): the resumed attempt pins its header after it re-ran
// the call the first attempt left open, a single attempt pins it before.
func sameRequestModuloAttempt(t *testing.T, got, want llm.Request) {
	t.Helper()
	if !reflect.DeepEqual(got.System, want.System) || !reflect.DeepEqual(got.Tools, want.Tools) || got.MaxOutputTokens != want.MaxOutputTokens {
		t.Error("the static prefix of the resumed request differs from a single attempt's")
	}
	if len(got.Messages) != len(want.Messages) {
		t.Fatalf("messages = %d, want %d", len(got.Messages), len(want.Messages))
	}
	if !reflect.DeepEqual(got.Messages[1:], want.Messages[1:]) {
		t.Errorf("the conversation of the resumed request differs from a single attempt's:\n%+v\n%+v", got.Messages[1:], want.Messages[1:])
	}
	norm := func(s string) string {
		s = namespacesLine.ReplaceAllString(attemptLine.ReplaceAllString(s, "attempt 1"), "namespaces")
		return fenceTag.ReplaceAllString(s, "data-X")
	}
	g, w := got.Messages[0].Blocks, want.Messages[0].Blocks
	if len(g) != len(w) {
		t.Fatalf("first message has %d blocks, want %d", len(g), len(w))
	}
	for i := range g {
		if norm(*g[i].Text) != norm(*w[i].Text) {
			t.Errorf("block %d of the first message differs beyond the attempt number", i)
		}
	}
}

func TestNoRunStateLivesOutsideTheRecords(t *testing.T) {
	// A field or package variable that can hold run state is a place for a
	// cache the model's context could be drawn from; adding one must be a
	// decision, so it fails here until it is listed with the reason it is not
	// run state.
	checkStructs(t, map[string][]string{
		"Run":   {"a", "claim", "ids", "log", "st", "static", "idx", "cat"},
		"Agent": {"cfg", "prompts", "Deps"},
		"Deps":  {"Provider", "Tools", "Claimer", "Memory", "Log", "Metrics", "Now", "RetryDelay", "Resume"},
	})
	checkPackageVars(t, []string{"tailTypes"})
}
