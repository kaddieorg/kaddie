package agent

import (
	"encoding/json"
	"fmt"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/llm/mock"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/prompts"
)

// compactConfig is a window small enough for a handful of turns to fill: the
// usable window is 18000 tokens, so clearing starts above 10800 and
// summarization above 15300.
func compactConfig(c *Config) {
	c.LLM = LLMConfig{ContextWindowTokens: 20000, MaxOutputTokens: 2000}
	c.Context.KeepRecentToolResults = 1
	c.Context.KeepRecentTurns = 2
	c.Budgets.MaxTurns = 8
}

func pod(n int) llm.ToolUse {
	return call(fmt.Sprintf("c%d", n), "get_resource", fmt.Sprintf(`{"kind":"Pod","name":"p%d"}`, n))
}

func turnText(n int) string { return fmt.Sprintf("TURN-%d ", n) + strings.Repeat("t", 8990) }

// bigResults answers every call with 3000 bytes that name the call.
func bigResults(h *harness) {
	n := 0
	h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
		n++
		return api.CallResult{Tool: name, Content: fmt.Sprintf("RESULT-%d ", n) + strings.Repeat("x", 2990)}, nil
	}
}

const summaryReply = "SUMMARY-SENTINEL pods p1 to p3 were healthy.\u200b"
const summaryStored = "SUMMARY-SENTINEL pods p1 to p3 were healthy."

// clearingAndSummarizationRun scripts a run that fills the window: clearing
// from the fourth turn, one summarization before the sixth.
func clearingAndSummarizationRun(t *testing.T) *harness {
	t.Helper()
	return compactionRun(t, llm.Caps{})
}

func compactionRun(t *testing.T, caps llm.Caps) *harness {
	t.Helper()
	h := newMockHarness(t, compactConfig,
		mcalls(turnText(1), 1000, 3000, pod(1)),
		mcalls(turnText(2), 5000, 3000, pod(2)),
		mcalls(turnText(3), 9000, 3000, pod(3)),
		mcalls(turnText(4), 11000, 3000, pod(4)),
		mcalls(turnText(5), 14000, 3000, pod(5)),
		msay(summaryReply, 17000, 400),
		mcalls(turnText(6), 8000, 3000, pod(6)),
		msay("All pods are healthy.", 11000, 100),
	)
	h.mock().WithCaps(caps)
	bigResults(h)
	seedRecords(t, h, earlierRun("run_0", 1, 2, 1, "earlier payload"))
	h.conn.seed(t, "run_0", Actor, session.TypeCaseFile, session.CaseFileData{Version: 3, Document: json.RawMessage(`{"findings":[{"text":"earlier"}]}`)})
	h.mustRun()
	return h
}

func TestHT27_RecordedPromptsMatchTheContextAndCompactionRecords(t *testing.T) {
	h := clearingAndSummarizationRun(t)
	reqs := h.mock().Requests()
	all := h.conn.all()
	set, _ := prompts.Load(prompts.DefaultVersion)

	ca := records[session.ContextAssembledData](h.conn, session.TypeContextAssembled)
	var cleared, summarized []session.CompactionData
	for _, c := range records[session.CompactionData](h.conn, session.TypeCompaction) {
		if c.Kind == session.CompactionCleared {
			cleared = append(cleared, c)
		} else {
			summarized = append(summarized, c)
		}
	}
	if len(ca) != 1 || len(cleared) == 0 || len(summarized) != 1 {
		t.Fatalf("context_assembled=%d, Cleared=%d, Summarized=%d; the run did not clear and summarize", len(ca), len(cleared), len(summarized))
	}
	if len(reqs) != 8 {
		t.Fatalf("the model got %d requests, want 7 turns and 1 summarization", len(reqs))
	}

	// Every request, turn or summarization, is what the records before it render to.
	static, err := NewStatic(set, prompts.SourceHuman, Offer{Tools: reqs[0].Tools}, LiveProposals{}, h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	next := 0
	for _, r := range all {
		if r.Run != "run_1" {
			continue
		}
		var want llm.Request
		switch r.Type {
		case session.TypeLLMTurn:
			want = Render(foldUntil(t, all, "run_1", r.Seq), static)
		case session.TypeCompaction:
			d, _ := decode[session.CompactionData](r)
			if d.Kind != session.CompactionSummarized {
				continue
			}
			st := foldUntil(t, all, "run_1", r.Seq)
			cut := Cut{From: d.CoversSeq[0], To: d.CoversSeq[1]}
			for _, turn := range st.Turns {
				if turn.Seq <= cut.To {
					cut.Turns++
				}
			}
			want = SummaryRequest(st, static, cut)
		default:
			continue
		}
		if !reflect.DeepEqual(reqs[next], want) {
			t.Errorf("request %d is not what the records before seq %d render to", next+1, r.Seq)
		}
		next++
	}
	if next != len(reqs) {
		t.Errorf("records account for %d of %d requests", next, len(reqs))
	}

	// The prompt hash, recomputed from what the model was sent.
	for i, req := range reqs {
		got, err := PromptHash(set, req.Tools, req.System[1].Text, req.System[2].Text)
		if err != nil || got != ca[0].PromptHash {
			t.Errorf("request %d hashes to %s, context_assembled says %s (%v)", i+1, got, ca[0].PromptHash, err)
		}
	}
	for _, turn := range records[session.LLMTurn](h.conn, session.TypeLLMTurn) {
		if turn.PromptHash != "" && turn.PromptHash != ca[0].PromptHash {
			t.Errorf("an llm_turn carries prompt hash %s", turn.PromptHash)
		}
	}
	for _, d := range append(cleared, summarized...) {
		if d.PromptVersion != "v1" || d.TokensBefore <= 0 || d.TokensAfter >= d.TokensBefore {
			t.Errorf("compaction = %+v", d)
		}
	}

	// The verbatim tail's seq range and the case file's version.
	if ca[0].CaseFileVersion != 3 || ca[0].TailFromSeq == 0 || ca[0].TailToSeq < ca[0].TailFromSeq {
		t.Fatalf("context_assembled = %+v", ca[0])
	}
	for i, req := range reqs {
		first := req.Messages[0].Blocks
		var sawCase, sawTail bool
		for _, b := range first {
			txt := *b.Text
			if m := regexp.MustCompile(`^<data-\w+ kind="case-file" version="(\d+)">`).FindStringSubmatch(txt); m != nil {
				sawCase = true
				if v, _ := strconv.Atoi(m[1]); v != ca[0].CaseFileVersion {
					t.Errorf("request %d carries case file version %d", i+1, v)
				}
			}
			if m := regexp.MustCompile(`^<data-\w+ kind="earlier-records" fromSeq="(\d+)" toSeq="(\d+)">`).FindStringSubmatch(txt); m != nil {
				sawTail = true
				from, _ := strconv.ParseUint(m[1], 10, 64)
				to, _ := strconv.ParseUint(m[2], 10, 64)
				if from != ca[0].TailFromSeq || to != ca[0].TailToSeq {
					t.Errorf("request %d carries the tail %d-%d, context_assembled says %d-%d", i+1, from, to, ca[0].TailFromSeq, ca[0].TailToSeq)
				}
			}
		}
		if !sawCase || !sawTail {
			t.Errorf("request %d lacks the case file or the tail", i+1)
		}
	}

	// Placeholders: each cleared result shows as its placeholder in every later
	// request that still carries its call, and its content is gone.
	results := map[uint64]session.ToolResultData{}
	for _, r := range all {
		if r.Type == session.TypeToolResult {
			results[r.Seq], _ = decode[session.ToolResultData](r)
		}
	}
	idx := 0
	var clearedCalls []string
	for _, r := range all {
		if r.Run != "run_1" {
			continue
		}
		switch r.Type {
		case session.TypeLLMTurn:
			idx++
		case session.TypeCompaction:
			d, _ := decode[session.CompactionData](r)
			if d.Kind == session.CompactionSummarized {
				idx++
				continue
			}
			var newest uint64
			for seq := range results {
				if seq < r.Seq {
					newest = max(newest, seq)
				}
			}
			for _, seq := range d.ClearedToolResults {
				if seq == newest {
					t.Errorf("compaction at seq %d cleared the most recent result %d", r.Seq, seq)
				}
				clearedCalls = append(clearedCalls, results[seq].CallID)
				res := results[seq]
				want := fmt.Sprintf("<cleared: get_resource, %d bytes; re-run the tool for current state>", len(res.Content))
				if got := Placeholder(res.Tool, len(res.Content)); got != want {
					t.Errorf("placeholder = %q, want %q", got, want)
				}
				for j := idx; j < len(reqs); j++ {
					seen, content := resultIn(reqs[j], res.CallID)
					if seen && content != want {
						t.Errorf("request %d shows %s as %.80q, want the placeholder %q", j+1, res.CallID, content, want)
					}
					if seen && strings.Contains(content, "RESULT-") {
						t.Errorf("request %d still carries cleared content", j+1)
					}
				}
			}
		}
	}
	if len(clearedCalls) < 3 {
		t.Errorf("only %d results were cleared", len(clearedCalls))
	}

	// The summary text: stripped of the invisible character, recorded, and in
	// every later request in a summary fence instead of the covered turns.
	sum := summarized[0]
	if sum.Summary != summaryStored || sum.CoversSeq == nil {
		t.Fatalf("summary = %q covering %v", sum.Summary, sum.CoversSeq)
	}
	for i, req := range reqs[6:] {
		_, msgs := requestTexts(req)
		var fenced []string
		for _, m := range msgs {
			_, in := splitFences(t, m)
			fenced = append(fenced, in...)
		}
		if !contains(fenced, sum.Summary) {
			t.Errorf("request %d has no summary fence with the recorded text", 7+i)
		}
		all := strings.Join(msgs, "\n")
		for _, gone := range []string{"TURN-1 ", "TURN-2 ", "TURN-3 "} {
			if strings.Contains(all, gone) {
				t.Errorf("request %d still carries %q, which the summary replaced", 7+i, gone)
			}
		}
		if !strings.Contains(all, "TURN-4 ") || !strings.Contains(all, "TURN-5 ") {
			t.Errorf("request %d lost the turns kept verbatim", 7+i)
		}
	}
}

func TestHT27_TheSummarizationCallHasTheRunsPrefixTheCoveredTurnsAndTheFixedPrompt(t *testing.T) {
	h := clearingAndSummarizationRun(t)
	reqs := h.mock().Requests()
	set, _ := prompts.Load(prompts.DefaultVersion)
	sreq, first := reqs[5], reqs[0]

	if !reflect.DeepEqual(sreq.System, first.System) || !reflect.DeepEqual(sreq.Tools, first.Tools) || sreq.AllowCompaction {
		t.Error("the summarization call changed the static prefix or the tool list")
	}
	last := sreq.Messages[len(sreq.Messages)-1]
	if last.Role != llm.RoleUser || last.Blocks[len(last.Blocks)-1].Text == nil || *last.Blocks[len(last.Blocks)-1].Text != set.Summarize {
		t.Errorf("the call does not end with summarize.txt: %+v", last)
	}
	_, msgs := requestTexts(sreq)
	all := strings.Join(msgs, "\n")
	for _, want := range []string{"TURN-1 ", "TURN-2 ", "TURN-3 "} {
		if !strings.Contains(all, want) {
			t.Errorf("the summarization call lacks covered turn %q", want)
		}
	}
	for _, kept := range []string{"TURN-4 ", "TURN-5 "} {
		if strings.Contains(all, kept) {
			t.Errorf("the summarization call carries %q, a turn the run keeps verbatim", kept)
		}
	}
	// Whole pairs: every call it carries has its result.
	calls, answered := map[string]bool{}, map[string]bool{}
	for _, m := range sreq.Messages {
		for _, b := range m.Blocks {
			if b.ToolUse != nil {
				calls[b.ToolUse.ID] = true
			}
			if b.ToolResult != nil {
				answered[b.ToolResult.ToolUseID] = true
			}
		}
	}
	if !reflect.DeepEqual(calls, answered) || len(calls) != 3 {
		t.Errorf("calls %v, results %v", calls, answered)
	}
}

func TestHT29_SummarizationCallsDoNotCountAsTurnsButCountAsInputTokens(t *testing.T) {
	h := clearingAndSummarizationRun(t)
	st := foldAll(t, h.conn.all(), "run_1")
	var in int64
	for _, turn := range records[session.LLMTurn](h.conn, session.TypeLLMTurn) {
		in += turn.InputTokens
	}
	if st.Counters.Turns != 7 || st.Counters.Compactions != 1 || st.Counters.InputTokens != in+17000 {
		t.Errorf("counters = %+v, want 7 turns, 1 compaction, %d input tokens", st.Counters, in+17000)
	}
	// 8 model calls against a maxTurns of 8: the summarization did not take a turn.
	if hits := records[session.BudgetHitData](h.conn, session.TypeBudgetHit); len(hits) != 0 {
		t.Errorf("budget_hit = %+v", hits)
	}
	if end := h.mustEnd(); end.Reason != ReasonDone {
		t.Errorf("end = %+v", end)
	}
}

// resultIn returns the content of the tool_result for callID in a request, and
// whether the request has the call at all.
func resultIn(req llm.Request, callID string) (seen bool, content string) {
	for _, m := range req.Messages {
		for _, b := range m.Blocks {
			if b.ToolUse != nil && b.ToolUse.ID == callID {
				seen = true
			}
			if b.ToolResult != nil && b.ToolResult.ToolUseID == callID {
				content = b.ToolResult.Content
			}
		}
	}
	return seen, content
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

func TestHT29_ClearingKeepsTheMostRecentResultsAndNeverSplitsACallFromItsResult(t *testing.T) {
	for _, keep := range []int{0, 1, 3, 10} {
		t.Run(fmt.Sprintf("keep %d", keep), func(t *testing.T) {
			st := NewState("ses_1", "run_1")
			seq := uint64(1)
			add := func(typ string, data any) uint64 {
				st = Apply(st, rec(seq, "run_1", typ, data))
				seq++
				return seq - 1
			}
			var tools = []string{"get_resource", "prom.query", "list_resources", "get_resource", "prom.query", "get_resource"}
			var resultSeqs []uint64
			for i, tool := range tools {
				id := fmt.Sprintf("c%d", i)
				add(session.TypeLLMTurn, session.LLMTurn{ToolCalls: []session.ToolCallRef{{ID: id, Name: tool, Arguments: json.RawMessage(`{}`)}}})
				add(session.TypeToolCall, session.ToolCallData{CallID: id, Tool: tool})
				content := strings.Repeat("c", 400)
				resultSeqs = append(resultSeqs, add(session.TypeToolResult, session.ToolResultData{CallID: id, Tool: tool, Outcome: session.ToolOutcomeOk, Content: content, Bytes: len(content)}))
			}
			plan := PlanClearing(st, keep)
			wantCleared := max(0, len(tools)-keep)
			if len(plan.Seqs) != wantCleared {
				t.Fatalf("cleared %d results, want %d", len(plan.Seqs), wantCleared)
			}
			for _, s := range plan.Seqs {
				if !slices.Contains(resultSeqs[:wantCleared], s) {
					t.Errorf("cleared result %d, which is among the %d most recent", s, keep)
				}
			}
			st = Apply(st, rec(seq, "run_1", session.TypeCompaction, session.CompactionData{Kind: session.CompactionCleared, ClearedToolResults: plan.Seqs}))

			req := Render(st, Static{Context: DefaultContext()})
			calls, results := map[string]string{}, map[string]string{}
			for _, m := range req.Messages {
				for _, b := range m.Blocks {
					if b.ToolUse != nil {
						calls[b.ToolUse.ID] = b.ToolUse.Name
					}
					if b.ToolResult != nil {
						results[b.ToolResult.ToolUseID] = b.ToolResult.Content
					}
				}
			}
			if len(calls) != len(tools) || len(results) != len(tools) {
				t.Fatalf("%d calls and %d results rendered, want %d of each: a pair was split", len(calls), len(results), len(tools))
			}
			for i, tool := range tools {
				id := fmt.Sprintf("c%d", i)
				placeholder := Placeholder(tool, 400)
				if i < wantCleared {
					if results[id] != placeholder || !strings.Contains(results[id], tool) {
						t.Errorf("%s = %q, want %q", id, results[id], placeholder)
					}
				} else if !strings.HasPrefix(results[id], "<data-") {
					t.Errorf("%s was cleared although it is among the %d most recent: %.60q", id, keep, results[id])
				}
			}
			if again := PlanClearing(st, keep); len(again.Seqs) != 0 {
				t.Errorf("a second plan clears %v again", again.Seqs)
			}
		})
	}
}

func TestHT29_ClearingStartsAtClearAtOfTheWindowLessTheMaxOutput(t *testing.T) {
	// usable window 8000 tokens, clearAt 0.60: the threshold is 4800.
	const threshold = 4800
	script := func(in int64) *harness {
		h := newMockHarness(t, func(c *Config) {
			c.LLM = LLMConfig{ContextWindowTokens: 10000, MaxOutputTokens: 2000}
			c.Context.KeepRecentToolResults = 1
		}, mcalls("", in, 10, pod(1), pod(2)), msay("done", in, 10))
		h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
			return api.CallResult{Tool: name, Content: strings.Repeat("x", 1500)}, nil
		}
		h.mustRun()
		return h
	}
	// What the second call is estimated at, minus the first turn's reported tokens.
	probe := script(0)
	st := foldUntil(t, probe.conn.all(), "run_1", probe.conn.all()[len(probe.conn.all())-1].Seq)
	extra := EstimateTokens(st, llm.Request{}) - st.lastTurnTokens

	cleared := func(h *harness) int {
		n := 0
		for _, c := range records[session.CompactionData](h.conn, session.TypeCompaction) {
			if c.Kind == session.CompactionCleared {
				n++
			}
		}
		return n
	}
	// in + 10 output + extra == threshold: the context does not exceed clearAt.
	if n := cleared(script(threshold - 10 - extra)); n != 0 {
		t.Errorf("clearing ran at exactly clearAt (%d records)", n)
	}
	h := script(threshold - 10 - extra + 1)
	if n := cleared(h); n != 1 {
		t.Fatalf("clearing did not run one token above clearAt (%d records)", n)
	}
	// keepRecentToolResults is 1: the first of the two results goes, the second stays.
	c := records[session.CompactionData](h.conn, session.TypeCompaction)[0]
	results := records[session.ToolResultData](h.conn, session.TypeToolResult)
	if len(c.ClearedToolResults) != 1 || len(results) != 2 {
		t.Fatalf("compaction = %+v", c)
	}
	if _, shown := resultIn(h.mock().Requests()[1], "c1"); shown != Placeholder("get_resource", 1500) {
		t.Errorf("the model saw %.60q for the cleared result", shown)
	}
	if _, shown := resultIn(h.mock().Requests()[1], "c2"); !strings.HasPrefix(shown, "<data-") {
		t.Errorf("the model saw %.60q for the most recent result", shown)
	}
}

func TestHT29_AFurtherSummarizationBeyondMaxCompactionsEndsFailedContextExhausted(t *testing.T) {
	h := newMockHarness(t, func(c *Config) {
		c.LLM = LLMConfig{ContextWindowTokens: 20000, MaxOutputTokens: 2000}
		c.Context.KeepRecentToolResults = 1
		c.Context.KeepRecentTurns = 1
		c.Context.MaxCompactionsPerRun = 1
	},
		mcalls("one", 8000, 10, pod(1)),
		mcalls("two", 16000, 10, pod(2)),
		msay("SUMMARY of turn one", 16000, 10),
		msay("must never be asked", 100, 10),
	)
	bigResults(h)
	h.mustRun()

	if n := len(h.mock().Requests()); n != 3 {
		t.Fatalf("the model got %d requests, want two turns and one summarization", n)
	}
	end := h.mustEnd()
	if end.Outcome != session.OutcomeFailed || end.Reason != ReasonContextExhausted {
		t.Errorf("end = %+v", end)
	}
	hits := records[session.BudgetHitData](h.conn, session.TypeBudgetHit)
	if len(hits) != 1 || hits[0].Budget != BudgetCompactions || hits[0].Limit != 1 {
		t.Errorf("budget_hit = %+v", hits)
	}
	for _, turn := range records[session.LLMTurn](h.conn, session.TypeLLMTurn) {
		if turn.WrapUp {
			t.Error("a ContextExhausted run got a wrap-up call")
		}
	}
	var summarized int
	for _, c := range records[session.CompactionData](h.conn, session.TypeCompaction) {
		if c.Kind == session.CompactionSummarized {
			summarized++
		}
	}
	if summarized != 1 {
		t.Errorf("summarizations = %d, want exactly maxCompactionsPerRun", summarized)
	}
}

func TestHT29_NothingLeftToSummarizeEndsContextExhaustedToo(t *testing.T) {
	h := newMockHarness(t, compactConfig, mcalls("one", 17500, 10, pod(1)), msay("never", 1, 1))
	bigResults(h)
	h.mustRun()
	end := h.mustEnd()
	hits := records[session.BudgetHitData](h.conn, session.TypeBudgetHit)
	if end.Reason != ReasonContextExhausted || len(hits) != 1 || hits[0].Budget != BudgetContext || len(h.mock().Requests()) != 1 {
		t.Errorf("end = %+v, budget_hit = %+v, requests = %d", end, hits, len(h.mock().Requests()))
	}
}

func TestAnEmptySummaryIsNotStoredAndEndsContextExhausted(t *testing.T) {
	h := newMockHarness(t, func(c *Config) {
		compactConfig(c)
		c.Context.KeepRecentTurns = 1
	}, mcalls("one", 8000, 10, pod(1)), mcalls("two", 16000, 10, pod(2)), msay(" \u200b ", 16000, 10))
	bigResults(h)
	h.mustRun()
	if end := h.mustEnd(); end.Reason != ReasonContextExhausted {
		t.Errorf("end = %+v", end)
	}
	for _, c := range records[session.CompactionData](h.conn, session.TypeCompaction) {
		if c.Kind == session.CompactionSummarized {
			t.Errorf("an empty summary was stored: %+v", c)
		}
	}
}

func TestASummarizationCallThatFailsEndsFailedProviderError(t *testing.T) {
	h := newMockHarness(t, func(c *Config) {
		compactConfig(c)
		c.Context.KeepRecentTurns = 1
	}, mcalls("one", 8000, 10, pod(1)), mcalls("two", 16000, 10, pod(2)), mock.Step{Err: fmt.Errorf("upstream 529")})
	bigResults(h)
	h.mustRun()
	if end := h.mustEnd(); end.Outcome != session.OutcomeFailed || end.Reason != ReasonProviderError {
		t.Errorf("end = %+v", end)
	}
}

func TestSummaryTextIsCutAt16KiBAndStrippedOfInvisibleCharacters(t *testing.T) {
	long := strings.Repeat("é", MaxSummaryBytes) // 2 bytes each
	got := SummaryText("  a\u202eb\x00c\u200bd" + long)
	if !strings.HasPrefix(got, "abcd") || len(got) > MaxSummaryBytes || !strings.HasSuffix(got, "é") {
		t.Errorf("summary = %.30q (%d bytes)", got, len(got))
	}
	if SummaryText("line one\n\tline two") != "line one\n\tline two" {
		t.Error("newlines and tabs were stripped")
	}
}

func TestSummarizePromptIsPartOfTheV1SetAndItsHash(t *testing.T) {
	set, err := prompts.Load(prompts.DefaultVersion)
	if err != nil || !strings.HasPrefix(set.Summarize, "Your context is nearly full.") {
		t.Fatalf("summarize prompt = %.40q, %v", set.Summarize, err)
	}
	st, err := NewStatic(set, prompts.SourceHuman, Offer{}, LiveProposals{}, Config{})
	if err != nil || st.Summarize != set.Summarize {
		t.Errorf("static carries %.40q, %v", st.Summarize, err)
	}
}

func TestHT30_AnOpaquelyCompactingProviderIsNeverAskedAndTheRunUsesTheHarnessCompaction(t *testing.T) {
	h := compactionRun(t, llm.Caps{Compaction: llm.CompactionOpaque})
	for i, req := range h.mock().Requests() {
		if req.AllowCompaction {
			t.Errorf("request %d asked the provider to compact", i+1)
		}
	}
	var kinds []string
	for _, c := range records[session.CompactionData](h.conn, session.TypeCompaction) {
		kinds = append(kinds, c.Kind)
	}
	if end := h.mustEnd(); end.Reason != ReasonDone || !slices.Contains(kinds, session.CompactionCleared) || !slices.Contains(kinds, session.CompactionSummarized) {
		t.Errorf("end = %+v, compactions = %v", end, kinds)
	}
}
