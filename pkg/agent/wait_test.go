package agent

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm/mock"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/prompts"
)

const readAPI = `{"kind":"Deployment","namespace":"payments","name":"api"}`

// storeEnd writes the run_ended record kaddie-sessions makes of the run's end.
func (h *harness) storeEnd() {
	h.t.Helper()
	end := h.mustEnd()
	h.conn.seed(h.t, h.runID, Actor, session.TypeRunEnded, session.RunEnded{
		Outcome: end.Outcome, Reason: end.Reason, Attempt: 1, Summary: end.Summary, WaitSeconds: end.WaitSeconds,
	})
}

// wake starts the session's next run as kaddie-sessions does when a wait ends.
func (h *harness) wake(id string, steps ...mock.Step) {
	h.t.Helper()
	h.conn.seed(h.t, id, "kaddie-sessions", session.TypeRunQueued, session.RunQueued{Attempt: 1, QueuedBy: session.QueuedByTrigger, Reason: session.ReasonWake})
	h.conn.seed(h.t, id, "kaddie-sessions", session.TypeRunClaimed, session.RunClaimed{Attempt: 1, LeaseSeconds: 60, LeaseTokenHash: "sha256:x"})
	h.conn.run, h.runID, h.conn.ended = id, id, nil
	h.useMock(steps...)
}

func (h *harness) result(id string) session.ToolResultData {
	h.t.Helper()
	for _, r := range records[session.ToolResultData](h.conn, session.TypeToolResult) {
		if r.CallID == id {
			return r
		}
	}
	h.t.Fatalf("no result for call %s", id)
	return session.ToolResultData{}
}

func TestHT39_WaitEndsTheRunAfterTheTurnsOtherCalls(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("", 100, 10,
		call("w1", ToolWait, `{"reason":"the rollout of api"}`),
		call("w2", ToolWait, `{"minutes":10,"reason":"something else"}`),
		call("c1", "get_resource", readAPI)))
	h.mustRun()

	want := agentwire.EndRequest{Outcome: session.OutcomeCompleted, Reason: session.ReasonWaiting, Summary: "the rollout of api", WaitSeconds: 300}
	if end := h.mustEnd(); end != want {
		t.Errorf("end = %+v, want %+v", end, want)
	}
	if n := len(h.mock().Requests()); n != 1 {
		t.Errorf("%d model calls, want none after the wait", n)
	}
	if r := h.result("w1"); r.Outcome != session.ToolOutcomeOk || r.Content != "This run ends now. You are woken in this session in 5 minutes." {
		t.Errorf("first wait = %+v", r)
	}
	if r := h.result("w2"); r.Outcome != session.ToolOutcomeError || r.Error != "This run already ends with a wait of 5 minutes. That wait stands." {
		t.Errorf("second wait = %+v", r)
	}
	if r := h.result("c1"); r.Outcome != session.ToolOutcomeOk {
		t.Errorf("the turn's other call = %+v", r)
	}
}

func TestHT39_TheLengthOfAWaitIsBounded(t *testing.T) {
	for name, tc := range map[string]struct {
		maxWait time.Duration
		args    string
		seconds int
	}{
		"the longest":                         {30 * time.Minute, `{"minutes":30,"reason":"r"}`, 1800},
		"too long":                            {30 * time.Minute, `{"minutes":31,"reason":"r"}`, 0},
		"no minutes":                          {30 * time.Minute, `{"minutes":0,"reason":"r"}`, 0},
		"no reason":                           {30 * time.Minute, `{"minutes":5}`, 0},
		"the default under a short limit":     {2 * time.Minute, `{"reason":"r"}`, 120},
		"a number of minutes given as a text": {30 * time.Minute, `{"minutes":"5","reason":"r"}`, 0},
	} {
		t.Run(name, func(t *testing.T) {
			h := newMockHarness(t, func(c *Config) { c.Budgets.MaxWait = tc.maxWait },
				mcalls("", 100, 10, call("w1", ToolWait, tc.args)), msay("stopped", 100, 10))
			h.mustRun()
			if end := h.mustEnd(); end.WaitSeconds != tc.seconds {
				t.Errorf("end = %+v, want a wait of %d s", end, tc.seconds)
			}
		})
	}
}

func TestHT39_TheLimitOfWaitsInARowIsRefusedAndANewInputResetsIt(t *testing.T) {
	waits := func() mock.Step { return mcalls("still rolling out", 100, 10, call("w", ToolWait, `{"reason":"r"}`)) }
	h := newMockHarness(t, func(c *Config) { c.Budgets.MaxWaits = 2 }, waits())
	h.mustRun()
	h.storeEnd()
	h.wake("run_2", waits())
	h.mustRun()
	h.storeEnd()

	h.wake("run_3", mcalls("", 100, 10, call("w3", ToolWait, `{"reason":"r"}`)), msay("I stopped watching", 100, 10))
	h.mustRun()
	if end := h.mustEnd(); end.Reason != ReasonDone || end.WaitSeconds != 0 {
		t.Fatalf("the run past the limit ended %+v", end)
	}
	if r := h.result("w3"); r.Outcome != session.ToolOutcomeError || !strings.HasPrefix(r.Error, "This session has waited 2 times in a row, which is the limit.") {
		t.Fatalf("the wait past the limit = %+v", r)
	}
	h.storeEnd()

	h.startRun("run_4", "keep watching", waits())
	h.mustRun()
	if end := h.mustEnd(); end.WaitSeconds != 300 {
		t.Fatalf("after a new message the run ended %+v, want a wait", end)
	}
}

func TestHT39_NoWaitToolIsOfferedWhenWaitsAreOff(t *testing.T) {
	h := newMockHarness(t, func(c *Config) { c.Budgets.MaxWaits = 0 }, msay("done", 100, 10))
	h.mustRun()
	for _, name := range toolNamesOf(h.mock().Requests()[0].Tools) {
		if name == ToolWait {
			t.Fatal("wait is offered with maxWaits 0")
		}
	}
}

func TestHT39_AWokenRunIsToldWhyItRuns(t *testing.T) {
	set, err := prompts.Load(prompts.DefaultVersion)
	if err != nil {
		t.Fatal(err)
	}
	const cutShort = "A newer input started this run first, so that wait is over."
	h := newMockHarness(t, nil, mcalls("rolling out", 100, 10, call("w1", ToolWait, `{"reason":"r"}`)))
	h.mustRun()
	h.storeEnd()
	h.advance(5*time.Minute + time.Second)
	h.wake("run_2", mcalls("rolling out", 100, 10, call("w2", ToolWait, `{"reason":"r"}`)))
	h.mustRun()

	system, messages := requestTexts(h.mock().Requests()[0])
	if !strings.Contains(strings.Join(system, "\n"), set.Run[prompts.SourceWake]) {
		t.Error("a woken run doesn't get the wake instructions")
	}
	line := "Woken by your own wait: you asked for 5m0s at 2026-12-05T10:00:00Z, and 5m1s passed. Waits in a row so far: 1."
	if text := strings.Join(messages, "\n"); !strings.Contains(text, line) || strings.Contains(text, cutShort) {
		t.Errorf("the woken run's header lacks %q:\n%s", line, text)
	}

	h.storeEnd()
	h.advance(time.Minute)
	h.startRun("run_3", "how is it going?", msay("fine", 100, 10))
	h.mustRun()
	system, messages = requestTexts(h.mock().Requests()[0])
	if !strings.Contains(strings.Join(system, "\n"), set.Run[prompts.SourceHuman]) {
		t.Error("a run started by a message doesn't get the human instructions")
	}
	line = "Your last run was waiting until 2026-12-05T10:10:01Z. " + cutShort
	if text := strings.Join(messages, "\n"); !strings.Contains(text, line) {
		t.Errorf("the header lacks %q:\n%s", line, text)
	}
}

func TestHT39_ARunKilledAfterWaitEndsWithTheSameWait(t *testing.T) {
	h := newMockHarness(t, nil, mcalls("rolling out", 100, 10,
		call("w1", ToolWait, `{"minutes":7,"reason":"r"}`), call("c1", "get_resource", readAPI)))
	ctx, kill := context.WithCancel(context.Background())
	h.tools.handler = func(name string, _ json.RawMessage) (api.CallResult, error) {
		kill()
		return api.CallResult{Tool: name, Content: "ok"}, nil
	}
	h.killed(ctx)

	h.tools.handler = nil
	h.reclaim(2, time.Minute)
	h.mustRun()
	if end := h.mustEnd(); end.Reason != session.ReasonWaiting || end.WaitSeconds != 420 || end.Summary != "rolling out" {
		t.Errorf("the resumed attempt ended %+v", end)
	}
	if n := len(h.mock().Requests()); n != 0 {
		t.Errorf("the resumed attempt made %d model calls", n)
	}
	if r := h.result("c1"); r.Outcome != session.ToolOutcomeOk {
		t.Errorf("the call the kill cut off = %+v", r)
	}
}
