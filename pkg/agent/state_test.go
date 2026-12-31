package agent

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/session"
)

// readProposeArgs asks to read one type, and readSpec is the spec of the
// proposal that comes of it.
const (
	readProposeArgs = `{"requests":[{"verb":"patch","apiVersion":"rbac.authorization.k8s.io/v1","resource":"clusterroles","name":"kaddie-agent-read","patchType":"application/json-patch+json","body":"[{\"op\":\"add\",\"path\":\"/rules/-\",\"value\":{\"apiGroups\":[\"batch\"],\"resources\":[\"jobs\"],\"verbs\":[\"get\",\"list\",\"watch\"]}}]"}],"justification":"scale it up"}`
	readSpec        = `{"type":"Api","api":` + readProposeArgs + `}`
)

func TestApplyFoldsCountersAttributionCaseFileAndProposals(t *testing.T) {
	st := NewState("ses_1", "run_2")
	seq := uint64(0)
	add := func(run, typ string, data any) {
		seq++
		st = Apply(st, rec(seq, run, typ, data))
	}
	add("", session.TypeSessionStarted, session.SessionStarted{Source: session.SourceHuman, RequestedBy: "alice"})
	add("", session.TypeMessage, session.Message{Text: "hi"})
	// an earlier run
	add("run_1", session.TypeLLMTurn, session.LLMTurn{ToolCalls: []session.ToolCallRef{{ID: "a", Name: "get_resource", Arguments: json.RawMessage(`{}`)}}})
	add("run_1", session.TypeToolCall, session.ToolCallData{CallID: "a", Tool: "get_resource", Namespaces: []string{"zeta", "alpha"}, ClusterWide: true})
	add("run_1", session.TypeToolResult, session.ToolResultData{CallID: "a", Outcome: session.ToolOutcomeOk})
	add("run_1", session.TypeCaseFile, session.CaseFileData{Version: 3, Document: json.RawMessage(`{"findings":[]}`)})
	add("run_1", session.TypeProposalCreated, session.ProposalCreatedData{Name: "p-1", Spec: json.RawMessage(`{"type":"Api"}`)})
	add("run_1", session.TypeContextAssembled, session.ContextAssembledData{})
	// this run
	add("run_2", session.TypeLLMTurn, session.LLMTurn{InputTokens: 10, OutputTokens: 2, ToolCalls: []session.ToolCallRef{
		{ID: "b", Name: "propose", Arguments: json.RawMessage(readProposeArgs)}, {ID: "c", Name: "propose", Arguments: json.RawMessage(`{}`)},
	}})
	add("run_2", session.TypeToolCall, session.ToolCallData{CallID: "b", Tool: "propose", Namespaces: []string{"beta"}})
	add("run_2", session.TypeProposalCreated, session.ProposalCreatedData{Name: "p-2", Spec: json.RawMessage(readSpec)})
	add("run_2", session.TypeToolResult, session.ToolResultData{CallID: "b", Outcome: session.ToolOutcomeOk, Content: "made"})
	add("run_2", session.TypeToolCall, session.ToolCallData{CallID: "c", Tool: "propose"})
	add("run_2", session.TypeProposalCreated, session.ProposalCreatedData{Name: "p-3", Spec: json.RawMessage(`{"type":"Api"}`)})
	add("run_2", session.TypeToolResult, session.ToolResultData{CallID: "c", Outcome: session.ToolOutcomeOk})
	// recorded by reconciliation, with no call announcing it
	add("run_2", session.TypeProposalCreated, session.ProposalCreatedData{Name: "p-4", Spec: json.RawMessage(readSpec)})
	add("run_2", session.TypeBudgetHit, session.BudgetHitData{Budget: "maxTurns", Limit: 20})

	want := Counters{Turns: 1, ToolCalls: 2, InputTokens: 10, Proposals: 1, ReadProposals: 2}
	if st.Counters != want {
		t.Errorf("counters = %+v, want %+v", st.Counters, want)
	}
	if !reflect.DeepEqual(st.Namespaces, []string{"alpha", "beta", "zeta"}) || !st.ClusterWide {
		t.Errorf("namespaces = %v clusterWide = %v", st.Namespaces, st.ClusterWide)
	}
	if st.CaseFile == nil || st.CaseFile.Version != 3 {
		t.Errorf("case file = %+v", st.CaseFile)
	}
	if len(st.Created) != 4 || len(st.Inputs) != 1 || st.Started == nil || st.BudgetHit == nil || st.BudgetHit.Budget != "maxTurns" {
		t.Errorf("created %d inputs %d started %v budget %v", len(st.Created), len(st.Inputs), st.Started, st.BudgetHit)
	}
	if st.Assembled != nil {
		t.Error("an earlier run's context_assembled became this run's")
	}
	for _, r := range st.Earlier {
		if r.Run != "run_1" {
			t.Errorf("Earlier holds a record of %s", r.Run)
		}
		if r.Type == session.TypeContextAssembled || r.Type == session.TypeCaseFile {
			t.Errorf("Earlier holds a %s", r.Type)
		}
	}
	if len(st.Earlier) != 4 {
		t.Errorf("Earlier holds %d records, want 4", len(st.Earlier))
	}
	ex := st.Turns[0].Calls[0]
	if ex.Call == nil || ex.Result == nil || ex.Result.Content != "made" {
		t.Errorf("call b = %+v", ex)
	}
}

func TestApplySkipsRecordsThatDoNotParse(t *testing.T) {
	st := NewState("ses_1", "run_1")
	bad := session.Record{Seq: 1, Run: "run_1", Actor: Actor, Type: session.TypeLLMTurn, TS: t0.Format(tsLayout), Data: json.RawMessage(`[1]`)}
	st = Apply(st, bad)
	if st.Counters.Turns != 0 || len(st.Turns) != 0 || st.LastSeq != 1 {
		t.Errorf("state = %+v", st)
	}
}

func TestElapsedCountsOnlyTimeSpentRunning(t *testing.T) {
	at := func(d time.Duration) string { return t0.Add(d).Format(tsLayout) }
	mk := func(seq uint64, ts, typ string, data any, actor string) session.Record {
		b, _ := json.Marshal(data)
		return session.Record{Seq: seq, TS: ts, Run: "run_1", Actor: actor, Type: typ, Data: b}
	}
	st := NewState("ses_1", "run_1")
	st = Apply(st, mk(1, at(0), session.TypeRunClaimed, session.RunClaimed{Attempt: 1}, "kaddie-sessions"))
	st = Apply(st, mk(2, at(5*time.Minute), session.TypeLLMTurn, session.LLMTurn{}, Actor))
	// the lease was lost; the agent was down for an hour
	st = Apply(st, mk(3, at(65*time.Minute), session.TypeRunClaimed, session.RunClaimed{Attempt: 2}, "kaddie-sessions"))
	if got := st.Elapsed(t0.Add(67 * time.Minute)); got != 7*time.Minute {
		t.Errorf("elapsed = %s, want 7m (5m of attempt 1 and 2m of attempt 2)", got)
	}
	if st.Attempt != 2 {
		t.Errorf("attempt = %d", st.Attempt)
	}
}

func TestProposalBudgetsCountFromRecordsAndGateTheRelay(t *testing.T) {
	b := DefaultBudgets()
	c := Counters{Proposals: 2, ReadProposals: 9}
	if !b.ProposalAllowed(c, false) || !b.ProposalAllowed(c, true) {
		t.Error("a proposal under both limits was refused")
	}
	c = Counters{Proposals: 3, ReadProposals: 10}
	if b.ProposalAllowed(c, false) || b.ProposalAllowed(c, true) {
		t.Error("a proposal at the limit was allowed")
	}
	if !b.ProposalAllowed(Counters{Proposals: 3}, true) {
		t.Error("read proposals are counted separately from proposals")
	}
}

func TestEstimateTokensFollowsDesignL4(t *testing.T) {
	st := NewState("s", "r")
	if got := EstimateTokens(st, Static{}); got <= 0 {
		t.Errorf("first estimate = %d", got)
	}
	st = Apply(st, rec(1, "r", session.TypeLLMTurn, session.LLMTurn{InputTokens: 1000, OutputTokens: 200}))
	if got := EstimateTokens(st, Static{}); got != 1200 {
		t.Errorf("estimate after a turn = %d, want 1200", got)
	}
	st = Apply(st, rec(2, "r", session.TypeToolResult, session.ToolResultData{CallID: "x", Content: strings.Repeat("x", 300)}))
	got := EstimateTokens(st, Static{})
	if got < 1300 || got > 1300+60 {
		t.Errorf("estimate after 300+ appended bytes = %d, want about 1300", got)
	}
}

// A tool search_tools loaded since the last call joins the tools array of
// the next one, so the estimate counts its definition.
func TestEstimateTokensCountsToolsLoadedSinceTheLastCall(t *testing.T) {
	big := llm.ToolDef{Name: "g__big", Description: "d", InputSchema: json.RawMessage(`{"type":"object","description":"` + strings.Repeat("s", 2998) + `"}`)}
	s := Static{Deferred: map[string]llm.ToolDef{"g__big": big}}
	st := NewState("s", "r")
	st = Apply(st, rec(1, "r", session.TypeLLMTurn, session.LLMTurn{InputTokens: 1000, OutputTokens: 200}))
	st = Apply(st, rec(2, "r", session.TypeToolResult, session.ToolResultData{CallID: "x", Loaded: []string{"g__big"}}))
	if got := EstimateTokens(st, s); got < 1200+1000 {
		t.Errorf("estimate after loading a 3000-byte tool = %d, want at least 2200", got)
	}
	st = Apply(st, rec(3, "r", session.TypeLLMTurn, session.LLMTurn{InputTokens: 3000, OutputTokens: 10}))
	if got := EstimateTokens(st, s); got != 3010 {
		t.Errorf("estimate once a call offered the tool = %d, want the call's 3010", got)
	}
}

func TestApplyFoldsCompactionsIntoWhatRenderShows(t *testing.T) {
	st := NewState("ses_1", "run_1")
	st = Apply(st, rec(1, "run_1", session.TypeLLMTurn, session.LLMTurn{AssistantText: "TURN-A", InputTokens: 100, ToolCalls: []session.ToolCallRef{{ID: "a", Name: "get_resource", Arguments: json.RawMessage(`{}`)}}}))
	st = Apply(st, rec(2, "run_1", session.TypeToolCall, session.ToolCallData{CallID: "a", Tool: "get_resource"}))
	st = Apply(st, rec(3, "run_1", session.TypeToolResult, session.ToolResultData{CallID: "a", Tool: "get_resource", Outcome: session.ToolOutcomeOk, Content: "twelve bytes"}))
	st = Apply(st, rec(4, "run_1", session.TypeLLMTurn, session.LLMTurn{AssistantText: "TURN-B", InputTokens: 200}))

	st = Apply(st, rec(5, "run_1", session.TypeCompaction, session.CompactionData{Kind: session.CompactionCleared, ClearedToolResults: []uint64{3}, TokensBefore: 900, TokensAfter: 400}))
	got := Render(st, Static{Context: DefaultContext()}).Messages
	if res := got[2].Blocks[0].ToolResult; res == nil || res.Content != "<cleared: get_resource, 12 bytes; re-run the tool for current state>" {
		t.Errorf("a cleared result renders as %+v", got[2].Blocks[0])
	}
	if EstimateTokens(st, Static{}) != 400 {
		t.Errorf("the estimate after clearing is %d, want what the compaction left (400)", EstimateTokens(st, Static{}))
	}

	st = Apply(st, rec(6, "run_1", session.TypeCompaction, session.CompactionData{Kind: session.CompactionSummarized, CoversSeq: &[2]uint64{1, 3}, Summary: "SUM", TokensAfter: 50, InputTokens: 7000}))
	req := Render(st, Static{Context: DefaultContext()})
	if len(req.Messages) != 2 || req.Messages[1].Blocks[0].Text == nil || *req.Messages[1].Blocks[0].Text != "TURN-B" {
		t.Fatalf("messages after the summary = %+v", req.Messages)
	}
	if first := req.Messages[0].Blocks; !strings.Contains(*first[len(first)-1].Text, `kind="summary" fromSeq="1" toSeq="3">`+"\nSUM\n") {
		t.Errorf("the summary is not in a data block of the first message: %q", *first[len(first)-1].Text)
	}
	if st.Counters.Compactions != 1 || st.Counters.InputTokens != 7300 || st.Counters.Turns != 2 {
		t.Errorf("counters = %+v", st.Counters)
	}
}

func TestApplyStillLoadsAContextAssembledRecordWithAStoredCatalogHash(t *testing.T) {
	st := NewState("ses_1", "run_1")
	data := json.RawMessage(`{"promptVersion":"v1","promptHash":"sha256:p","headerHash":"sha256:h","caseFileVersion":2,"tailFromSeq":1,"tailToSeq":4,"tokenEstimate":4200,"catalogHash":"sha256:old"}`)
	st = Apply(st, session.Record{Seq: 1, Run: "run_1", Actor: Actor, Type: session.TypeContextAssembled, TS: t0.Format(tsLayout), Data: data})
	if st.Assembled == nil || st.Assembled.PromptHash != "sha256:p" || st.Assembled.CaseFileVersion != 2 || st.Assembled.TokenEstimate != 4200 {
		t.Errorf("assembled = %+v", st.Assembled)
	}
}
