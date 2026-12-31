package agent

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// withPropose adds the propose tool to kaddie-tools' catalog.
func withPropose(cat api.Catalog) api.Catalog { return withProposalTool(cat, ToolPropose) }

func withProposalTool(cat api.Catalog, tool string) api.Catalog {
	cat.Tools = append(cat.Tools, api.ToolDef{
		WireName: tool, DisplayName: tool, Kind: api.KindBuiltin, Description: "Creates an SREProposal.",
		InputSchema: json.RawMessage(`{"type":"object","properties":{"justification":{"type":"string"}},"required":["justification"]}`),
	})
	return cat
}

const proposeArgs = `{"justification":"scale it up"}`

// acceptProposal is kaddie-tools creating a proposal: the API server holds it,
// and the call returns the result of api.ProposalCreated.
func (h *harness) acceptProposal(name string) api.CallResult {
	h.t.Helper()
	spec := json.RawMessage(fmt.Sprintf(`{"type":"Api","justification":"scale it up","evidence":[{"apiGroup":"apps","kind":"Deployment","namespace":"payments","name":"api"}],"sessionId":"ses_1","runId":%q}`, h.runID))
	h.tools.mu.Lock()
	h.tools.runLive = append(h.tools.runLive, api.ProposalView{
		Name: name, UID: "uid-" + name, CreationTimestamp: t0.Add(time.Duration(len(h.tools.runLive)) * time.Second), Spec: spec,
	})
	h.tools.mu.Unlock()
	body, err := json.Marshal(api.ProposalCreated{
		Name: name, UID: "uid-" + name, Spec: spec,
		Evidence:       []session.ObjectRef{{APIGroup: "apps", Kind: "Deployment", Namespace: "payments", Name: "api"}},
		Message:        "Proposal " + name + " was created. A human now reviews it.",
		HighRiskReason: h.highRiskReason,
	})
	if err != nil {
		h.t.Fatal(err)
	}
	return api.CallResult{Tool: ToolPropose, ContentType: api.ContentTypeProposalCreated, Content: string(body)}
}

// proposing makes every propose call create proposal-1, proposal-2, ...
func (h *harness) proposing() {
	n := 0
	h.tools.catalog = withPropose(testCatalog())
	h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
		if name != ToolPropose {
			return api.CallResult{Tool: name, Content: "ok " + name}, nil
		}
		n++
		return h.acceptProposal(fmt.Sprintf("proposal-%d", n)), nil
	}
}

func proposeCalls(n int) []llm.ToolUse {
	var out []llm.ToolUse
	for i := 1; i <= n; i++ {
		out = append(out, call(fmt.Sprintf("p%d", i), ToolPropose, proposeArgs))
	}
	return out
}

func toolResultByCall(t *testing.T, h *harness, id string) session.ToolResultData {
	t.Helper()
	for _, r := range records[session.ToolResultData](h.conn, session.TypeToolResult) {
		if r.CallID == id {
			return r
		}
	}
	t.Fatalf("no tool_result for call %s", id)
	return session.ToolResultData{}
}

func TestHT10_AgentPart_AFourthProposeInARunIsRefusedAndTheNextRunProposesAgain(t *testing.T) {
	h := newMockHarness(t, nil,
		mcalls("four", 100, 10, proposeCalls(4)...),
		msay("done", 100, 10),
	)
	h.proposing()
	h.mustRun()

	if got := slices.DeleteFunc(h.tools.called(), func(n string) bool { return n != ToolPropose }); len(got) != 3 {
		t.Fatalf("kaddie-tools got %d propose calls, want 3: the fourth is refused before it", len(got))
	}
	created := records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)
	if len(created) != 3 {
		t.Fatalf("proposal_created records = %d, want 3", len(created))
	}
	for i := 1; i <= 3; i++ {
		if res := toolResultByCall(t, h, fmt.Sprintf("p%d", i)); res.Outcome != session.ToolOutcomeOk {
			t.Errorf("call p%d = %+v", i, res)
		}
	}
	fourth := toolResultByCall(t, h, "p4")
	if fourth.Outcome != session.ToolOutcomeRefused || !strings.Contains(fourth.Error, "limit of 3 proposals") || !strings.Contains(fourth.Error, "A later run of this session can propose again") {
		t.Errorf("the fourth call = %+v", fourth)
	}
	if c := foldAll(t, h.conn.all(), "run_1").Counters; c.Proposals != 3 {
		t.Errorf("proposals counted = %d", c.Proposals)
	}
	// The model is told why, as an error result for the fourth call.
	msgs := h.mock().Requests()[1].Messages
	var told *llm.ToolResult
	for _, b := range msgs[len(msgs)-1].Blocks {
		if b.ToolResult != nil && b.ToolResult.ToolUseID == "p4" {
			told = b.ToolResult
		}
	}
	if told == nil || !told.IsError || !strings.Contains(told.Content, "limit of 3 proposals") {
		t.Errorf("the model was told %+v", told)
	}

	// The next run of the session may propose again: the budget is per run.
	h.startRun("run_2", "check again", mcalls("again", 100, 10, call("q1", ToolPropose, proposeArgs)), msay("done", 100, 10))
	h.proposing()
	h.tools.mu.Lock()
	h.tools.runLive = nil
	h.tools.mu.Unlock()
	h.mustRun()
	if end := h.mustEnd(); end.Outcome != session.OutcomeCompleted {
		t.Fatalf("end = %+v", end)
	}
	if res := toolResultByCall(t, h, "q1"); res.Outcome != session.ToolOutcomeOk {
		t.Errorf("the next run's propose = %+v", res)
	}
	if n := len(records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)); n != 4 {
		t.Errorf("the session holds %d proposal copies, want 3 from run 1 and 1 from run 2", n)
	}
}

func TestProposeCapIsPerKindAndAppliesToProposeGitToo(t *testing.T) {
	b := DefaultBudgets()
	mixed := strings.Replace(readProposeArgs, `"requests":[`, `"requests":[{"verb":"delete","apiVersion":"v1","resource":"pods","namespace":"a","name":"x"},`, 1)
	secrets := strings.NewReplacer("batch", "", "jobs", "secrets").Replace(readProposeArgs)
	for _, tc := range []struct {
		tool, args string
		c          Counters
		want       bool
	}{
		{ToolPropose, proposeArgs, Counters{Proposals: 3}, false},
		{ToolProposeGit, proposeArgs, Counters{Proposals: 3}, false},
		{ToolProposeGit, proposeArgs, Counters{Proposals: 2}, true},
		{ToolPropose, readProposeArgs, Counters{Proposals: 3}, true},
		{ToolPropose, readProposeArgs, Counters{ReadProposals: 10}, false},
		{ToolPropose, mixed, Counters{Proposals: 3}, false},
		{ToolPropose, mixed, Counters{Proposals: 2, ReadProposals: 10}, true},
		{ToolPropose, secrets, Counters{Proposals: 3}, false},
	} {
		read := readProposalCall(tc.tool, json.RawMessage(tc.args))
		if !proposalTool(tc.tool) || b.ProposalAllowed(tc.c, read) != tc.want {
			t.Errorf("%s %s with %+v: allowed = %v, want %v", tc.tool, tc.args, tc.c, !tc.want, tc.want)
		}
		if tc.tool == ToolPropose && isReadProposal(json.RawMessage(`{"type":"Api","api":`+tc.args+`}`)) != read {
			t.Errorf("%s: the call and the proposal it creates count against different budgets", tc.args)
		}
	}
	if proposalTool("get_proposal") {
		t.Error("get_proposal creates nothing")
	}
}

func TestReadRequestsThroughProposeHaveTheirOwnBudget(t *testing.T) {
	calls := proposeCalls(4)
	for i := range 11 {
		calls = append(calls, call(fmt.Sprintf("r%d", i+1), ToolPropose, readProposeArgs))
	}
	h := newMockHarness(t, nil, mcalls("", 100, 10, calls...), msay("done", 100, 10))
	h.proposing()
	h.tools.catalog.Tools[len(h.tools.catalog.Tools)-1].InputSchema = json.RawMessage(`{"type":"object","properties":{"requests":{"type":"array"},"justification":{"type":"string"}},"required":["justification"]}`)
	inner := h.tools.handler
	h.tools.handler = func(name string, args json.RawMessage) (api.CallResult, error) {
		res, err := inner(name, args)
		if !readProposalCall(name, args) || err != nil {
			return res, err
		}
		var pc api.ProposalCreated
		if err := json.Unmarshal([]byte(res.Content), &pc); err != nil {
			return res, err
		}
		pc.Spec = json.RawMessage(readSpec)
		b, err := json.Marshal(pc)
		res.Content = string(b)
		return res, err
	}
	h.mustRun()

	if c := foldAll(t, h.conn.all(), "run_1").Counters; c.Proposals != 3 || c.ReadProposals != 10 {
		t.Errorf("counters = %+v, want 3 proposals and 10 read proposals", c)
	}
	for id, limit := range map[string]string{"p4": "limit of 3 proposals", "r11": "limit of 10 read proposals"} {
		if res := toolResultByCall(t, h, id); res.Outcome != session.ToolOutcomeRefused || !strings.Contains(res.Error, limit) {
			t.Errorf("%s = %+v, want %q", id, res, limit)
		}
	}
}

func TestAProposalIsRecordedWithItsCallInOneBatchAndTheModelGetsAShortResult(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("", 100, 10, call("p1", ToolPropose, proposeArgs)), msay("done", 100, 10))
	h.proposing()
	h.mustRun()

	var batch []string
	for _, b := range h.conn.appends {
		if slices.Contains(b, session.TypeProposalCreated) {
			batch = b
		}
	}
	want := []string{session.TypeToolCall, session.TypeProposalCreated, session.TypeToolResult}
	if !slices.Equal(batch, want) {
		t.Fatalf("the batch with the proposal = %v, want %v: a crash must not record a proposal without its call", batch, want)
	}
	pc := records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)[0]
	if pc.Name != "proposal-1" || pc.UID != "uid-proposal-1" || !strings.Contains(string(pc.Spec), `"justification":"scale it up"`) || len(pc.Evidence) != 1 || pc.Evidence[0].Name != "api" {
		t.Errorf("proposal_created = %+v", pc)
	}
	res := toolResultByCall(t, h, "p1")
	var ack proposalAck
	if err := json.Unmarshal([]byte(res.Content), &ack); err != nil || ack.Name != "proposal-1" || !strings.Contains(ack.Message, "A human now reviews it") || strings.Contains(res.Content, "justification") {
		t.Errorf("tool_result = %+v (%v)", res, err)
	}
	if c := foldAll(t, h.conn.all(), "run_1").Counters; c.Proposals != 1 || c.ReadProposals != 0 || c.ToolCalls != 1 {
		t.Errorf("counters = %+v", c)
	}
}

func TestAProposalKaddieToolsRefusesIsAnErrorResultAndDoesNotCountAgainstTheCap(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("", 100, 10, proposeCalls(4)...), msay("done", 100, 10))
	h.proposing()
	inner := h.tools.handler
	h.tools.handler = func(name string, args json.RawMessage) (api.CallResult, error) {
		if name == ToolPropose && len(h.tools.called()) == 1 {
			return api.CallResult{}, api.NewError(api.ReasonDuplicate, "an open proposal already does this")
		}
		return inner(name, args)
	}
	h.mustRun()

	if res := toolResultByCall(t, h, "p1"); res.Outcome != session.ToolOutcomeError || res.Error != "Duplicate: an open proposal already does this" {
		t.Errorf("the refused call = %+v", res)
	}
	if n := len(records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)); n != 3 {
		t.Errorf("proposal_created = %d, want the other 3", n)
	}
	for _, id := range []string{"p2", "p3", "p4"} {
		if res := toolResultByCall(t, h, id); res.Outcome != session.ToolOutcomeOk {
			t.Errorf("%s = %+v: a refusal from kaddie-tools used up a slot", id, res)
		}
	}
}

func TestAProposalCallWithBadArgumentsIsRefusedByTheSchemaNotTheCap(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("", 100, 10, call("p1", ToolPropose, `{"nope":1}`)), msay("done", 100, 10))
	h.proposing()
	h.mustRun()
	if res := toolResultByCall(t, h, "p1"); res.Outcome != session.ToolOutcomeRefused || !strings.Contains(res.Error, "do not match the schema") {
		t.Errorf("result = %+v", res)
	}
	if got := h.tools.called(); len(got) != 0 {
		t.Errorf("kaddie-tools was called with %v", got)
	}
}

func TestAProposeCallInTheWrapUpIsNotRun(t *testing.T) {
	h := newMockHarness(t, func(c *Config) { c.Budgets.MaxTurns = 2 },
		mcalls("one", 100, 10, call("r1", "list_resources", `{"kind":"Pod"}`)),
		mcalls("wrap", 100, 10, call("p1", ToolPropose, proposeArgs)),
	)
	h.proposing()
	h.mustRun()
	if res := toolResultByCall(t, h, "p1"); res.Outcome != session.ToolOutcomeRefused || !strings.Contains(res.Error, "only update_case_file") {
		t.Errorf("result = %+v", res)
	}
	if slices.Contains(h.tools.called(), ToolPropose) {
		t.Error("a proposal was created after the budget was spent")
	}
}

// proposingButLosingTheAnswer is kaddie-tools creating every proposal and the
// answer never reaching the agent: lose returns what the call got instead.
func (h *harness) proposingButLosingTheAnswer(tool string, lose func() error) {
	n := 0
	h.tools.catalog = withProposalTool(testCatalog(), tool)
	h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
		if name != tool {
			return api.CallResult{Tool: name, Content: "ok " + name}, nil
		}
		n++
		h.acceptProposal(fmt.Sprintf("proposal-%d", n))
		return api.CallResult{}, lose()
	}
}

func TestHT10_AProposeWhoseAnswerIsLostIsRecordedFromTheRunsProposalsAndCounts(t *testing.T) {
	for name, lose := range map[string]func() error{
		"a transport failure":                   func() error { return errors.New("tools client: connection reset by peer") },
		"the retry answering Duplicate":         func() error { return api.NewError(api.ReasonDuplicate, "an open proposal already does this") },
		"a response that is not the usual JSON": func() error { return errors.New("tools client: the response is not the expected JSON") },
	} {
		for _, tool := range []string{ToolPropose, ToolProposeGit} {
			t.Run(tool+", "+name, func(t *testing.T) {
				var calls []llm.ToolUse
				for i := 1; i <= 4; i++ {
					calls = append(calls, call(fmt.Sprintf("p%d", i), tool, proposeArgs))
				}
				h := newMockHarness(t, nil, mcalls("four", 100, 10, calls...), msay("done", 100, 10))
				h.proposingButLosingTheAnswer(tool, lose)
				h.mustRun()

				if got := slices.DeleteFunc(h.tools.called(), func(n string) bool { return n != tool }); len(got) != 3 {
					t.Errorf("kaddie-tools got %d propose calls, want 3: the cap holds when answers are lost", len(got))
				}
				created := records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)
				if len(created) != 3 {
					t.Fatalf("proposal_created records = %d, want 3", len(created))
				}
				for i, id := range []string{"p1", "p2", "p3"} {
					res := toolResultByCall(t, h, id)
					var ack proposalAck
					if err := json.Unmarshal([]byte(res.Content), &ack); err != nil || res.Outcome != session.ToolOutcomeOk || ack.Name != fmt.Sprintf("proposal-%d", i+1) || ack.UID != fmt.Sprintf("uid-proposal-%d", i+1) {
						t.Errorf("call %s = %+v (%v), want the proposal it created", id, res, err)
					}
					if created[i].Name != fmt.Sprintf("proposal-%d", i+1) || len(created[i].Evidence) != 1 {
						t.Errorf("proposal_created %d = %+v", i, created[i])
					}
				}
				if res := toolResultByCall(t, h, "p4"); res.Outcome != session.ToolOutcomeRefused || !strings.Contains(res.Error, "limit of 3 proposals") {
					t.Errorf("the fourth call = %+v", res)
				}
				if c := foldAll(t, h.conn.all(), "run_1").Counters; c.Proposals != 3 {
					t.Errorf("proposals counted = %d, want 3", c.Proposals)
				}
			})
		}
	}
}

func TestAProposeCallThatFailsWithNoUnrecordedProposalStaysAnError(t *testing.T) {
	for name, tc := range map[string]struct {
		err      error
		runErr   error
		wantText string
	}{
		"nothing was created":   {err: errors.New("tools client: connection reset by peer"), wantText: "kaddie-tools could not be reached"},
		"the lookup also fails": {err: errors.New("tools client: connection reset by peer"), runErr: errors.New("tools client: down"), wantText: "kaddie-tools could not be reached"},
	} {
		t.Run(name, func(t *testing.T) {
			h := newMockHarness(t, nil, mcalls("", 100, 10, call("p1", ToolPropose, proposeArgs)), msay("done", 100, 10))
			h.tools.catalog = withPropose(testCatalog())
			h.tools.runErr = tc.runErr
			h.tools.handler = func(string, json.RawMessage) (api.CallResult, error) {
				if tc.runErr != nil {
					h.acceptProposal("proposal-1")
				}
				return api.CallResult{}, tc.err
			}
			h.mustRun()
			if res := toolResultByCall(t, h, "p1"); res.Outcome != session.ToolOutcomeError || !strings.Contains(res.Error, tc.wantText) {
				t.Errorf("result = %+v", res)
			}
			if n := len(records[session.ProposalCreatedData](h.conn, session.TypeProposalCreated)); n != 0 {
				t.Errorf("proposal_created records = %d, want none", n)
			}
		})
	}
}

func TestProposalsCreatedWithFindingsAreCountedByTheirFirstReason(t *testing.T) {
	h := newMockHarness(t, nil,
		mcalls("", 100, 10, call("p1", ToolPropose, proposeArgs)),
		mcalls("", 100, 10, call("p2", ToolPropose, proposeArgs)),
		msay("done", 100, 10))
	reg := prometheus.NewRegistry()
	h.metrics = NewMetrics(reg)
	h.proposing()
	h.highRiskReason = "Secret"
	h.mustRun()

	if n := testutil.ToFloat64(h.metrics.ProposalsHighRisk.WithLabelValues("Secret")); n != 2 {
		t.Errorf("kaddie_agent_proposals_high_risk_total{reason=\"Secret\"} = %v, want 2", n)
	}
	if n := testutil.ToFloat64(h.metrics.Proposals.WithLabelValues("Created")); n != 2 {
		t.Errorf("kaddie_agent_proposals_total{outcome=\"Created\"} = %v, want 2", n)
	}
}

func TestGitProposalsAndRepositoryReadsHaveTheirOwnCounters(t *testing.T) {
	h := newMockHarness(t, nil,
		mcalls("", 100, 10, call("r1", "git__read_repo_file", `{}`), call("r2", "get_resource", `{}`)),
		mcalls("", 100, 10, call("p1", ToolPropose, `{}`), call("p2", ToolProposeGit, `{}`), call("p3", ToolProposeGit, `{}`)),
		msay("done", 100, 10))
	h.metrics = NewMetrics(prometheus.NewRegistry())
	tool := func(name, source string) api.ToolDef {
		return api.ToolDef{WireName: name, DisplayName: name, Source: source, InputSchema: json.RawMessage(`{"type":"object"}`)}
	}
	h.tools.catalog.Tools = append(h.tools.catalog.Tools, tool("git__read_repo_file", "git"), tool("get_resource", ""), tool(ToolPropose, ""), tool(ToolProposeGit, ""))
	gitCalls := 0
	h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
		switch name {
		case ToolPropose:
			return h.acceptProposal("proposal-1"), nil
		case ToolProposeGit:
			if gitCalls++; gitCalls > 1 {
				return api.CallResult{}, api.NewError(api.ReasonRiskExplanationRequired, "say why")
			}
			return h.acceptProposal("proposal-2"), nil
		}
		return api.CallResult{Tool: name, Content: "ok"}, nil
	}
	h.mustRun()

	for name, tc := range map[string]struct {
		counter prometheus.Counter
		want    float64
	}{
		"git proposals created": {h.metrics.GitProposals.WithLabelValues("Created"), 1},
		"git proposals refused": {h.metrics.GitProposals.WithLabelValues("Refused"), 1},
		"proposals created":     {h.metrics.Proposals.WithLabelValues("Created"), 2},
		"repository reads":      {h.metrics.RepoReads.WithLabelValues("Ok"), 1},
	} {
		if got := testutil.ToFloat64(tc.counter); got != tc.want {
			t.Errorf("%s = %v, want %v", name, got, tc.want)
		}
	}
}

func TestAProposalCreatedWithoutFindingsIsNotCountedHighRisk(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("", 100, 10, call("p1", ToolPropose, proposeArgs)), msay("done", 100, 10))
	h.metrics = NewMetrics(prometheus.NewRegistry())
	h.proposing()
	h.mustRun()

	if n := testutil.CollectAndCount(h.metrics.ProposalsHighRisk); n != 0 {
		t.Errorf("%d high-risk series for a proposal with no findings, want 0", n)
	}
}
