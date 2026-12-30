package queue_test

import (
	"context"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal/journaltest"
)

const fiveMinutes = 300

func (e *env) endWaiting(c *queue.Claim, seconds int) {
	e.t.Helper()
	err := e.s.EndRun(context.Background(), c.RunID, c.LeaseToken, queue.End{
		Outcome: session.OutcomeCompleted, Reason: session.ReasonWaiting, Summary: "rolling out", WaitSeconds: seconds,
	})
	if err != nil {
		e.t.Fatalf("end with a wait: %v", err)
	}
}

// waiting starts a session whose first run ended with a five minute wait.
func (e *env) waiting() string {
	e.t.Helper()
	sid := e.start("is the rollout done?").SessionID
	e.endWaiting(e.claimSession(sid), fiveMinutes)
	return sid
}

func (e *env) sweepAfter(d time.Duration) {
	e.t.Helper()
	e.clock.Advance(d)
	e.s.Sweep(context.Background())
}

func (e *env) queuedReasons(sid string) []string {
	e.t.Helper()
	var out []string
	for _, r := range e.ofType(sid, session.TypeRunQueued) {
		out = append(out, decode[session.RunQueued](e.t, r).Reason)
	}
	return out
}

func (e *env) wakesOf(sid string) int {
	e.t.Helper()
	n := 0
	for _, reason := range e.queuedReasons(sid) {
		if reason == session.ReasonWake {
			n++
		}
	}
	return n
}

func (e *env) wantWakes(sid string, want int, when string) {
	e.t.Helper()
	if n := e.wakesOf(sid); n != want {
		e.t.Fatalf("%s: %d wakes, want %d (%v)", when, n, want, e.queuedReasons(sid))
	}
}

func TestHT39_AWaitingSessionIsWokenOnceWhenItsTimeComes(t *testing.T) {
	e := newEnv(t)
	sid := e.waiting()

	e.sweepAfter(5*time.Minute - time.Second)
	e.wantWakes(sid, 0, "before the time")
	e.sweepAfter(time.Second)
	e.wantWakes(sid, 1, "at the time")

	recs := e.ofType(sid, session.TypeRunQueued)
	q := decode[session.RunQueued](t, recs[1])
	if q.Attempt != 1 || q.QueuedBy != session.QueuedByTrigger || q.InputThroughSeq != e.summary(sid).LastInputSeq {
		t.Fatalf("run_queued %+v", q)
	}
	e.sweepAfter(time.Second)
	c := e.mustClaim()
	if c.SessionID != sid || c.RunID != recs[1].Run {
		t.Fatalf("claimed %+v, want the woken run", c)
	}
	mustEnd(t, e, c, session.OutcomeCompleted, "Done")
	e.sweepAfter(time.Hour)
	e.wantWakes(sid, 1, "after the woken run")
}

func TestHT39_ANewInputReplacesTheWake(t *testing.T) {
	for name, tc := range map[string]struct {
		input  func(e *env, sid string)
		during bool
		reason string
	}{
		"a message while waiting": {input: func(e *env, sid string) { e.post(sid, "stop watching") }, reason: session.ReasonMessage},
		"a signal while waiting": {input: func(e *env, sid string) {
			if _, err := e.signal(sid); err != nil {
				e.t.Fatal(err)
			}
		}, reason: session.ReasonSignal},
		"a message during the run that waits": {input: func(e *env, sid string) { e.post(sid, "one more thing") }, during: true, reason: session.ReasonFollowUp},
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			sid := e.start("is the rollout done?").SessionID
			c := e.mustClaim()
			if tc.during {
				tc.input(e, sid)
			}
			e.endWaiting(c, fiveMinutes)
			if !tc.during {
				tc.input(e, sid)
			}
			mustEnd(t, e, e.mustClaim(), session.OutcomeCompleted, "Done")

			e.sweepAfter(time.Hour)
			if got := e.queuedReasons(sid); len(got) != 2 || got[1] != tc.reason {
				t.Fatalf("runs queued for %v, want only %s after the start", got, tc.reason)
			}
		})
	}
}

func TestHT39_AWakeDueWhileHaltedIsAborted(t *testing.T) {
	e := newEnv(t, func(c *queue.Config) { c.MaxTriggerRunsPerDay = 2 })
	ctx := context.Background()
	due := e.waiting()
	e.clock.Advance(4 * time.Minute)
	later := e.waiting()

	e.mode.halted.Store(true)
	e.sweepAfter(time.Minute)
	e.wantWakes(due, 1, "due while halted")
	if lr := e.summary(due).LastRun; lr.Outcome != session.OutcomeAborted || lr.Reason != session.ReasonHalted {
		t.Fatalf("the wake due while halted ended %+v", lr)
	}
	e.wantWakes(later, 0, "not due yet")

	e.mode.halted.Store(false)
	e.sweepAfter(4 * time.Minute)
	e.wantWakes(due, 1, "after the mode returned")
	e.wantWakes(later, 1, "due after the mode returned")
	if c := e.mustClaim(); c.SessionID != later {
		t.Fatalf("claimed %s, want %s", c.SessionID, later)
	}
	if _, err := e.s.StartSession(ctx, queue.StartInput{Input: queue.Input{Source: session.SourceTrigger, Trigger: "t"}}); err == nil {
		t.Fatal("the aborted wake did not count toward the daily run budget")
	}
}

func TestHT39_AWakeWaitsForTheNextDayWhenTheRunBudgetIsSpent(t *testing.T) {
	e := newEnv(t, func(c *queue.Config) { c.MaxTriggerRunsPerDay = 1 })
	sid := e.waiting()
	mustEnd(t, e, e.claimSession(e.startTrigger("t").SessionID), session.OutcomeCompleted, "Done")

	e.sweepAfter(time.Hour)
	e.wantWakes(sid, 0, "with the budget spent")
	if _, ok := e.summary(sid).PendingWake(); !ok {
		t.Fatal("the held wake is no longer pending")
	}
	e.sweepAfter(11 * time.Hour) // the clock starts at 12:00 UTC
	e.wantWakes(sid, 1, "after 00:00 UTC")
}

func TestHT39_ADeletedSessionIsNotWoken(t *testing.T) {
	e := newEnv(t)
	sid := e.waiting()
	if err := e.s.DeleteSession(context.Background(), sid); err != nil {
		t.Fatal(err)
	}
	e.sweepAfter(time.Hour)
	if c := e.claim(); c != nil {
		t.Fatalf("a deleted session was woken: %+v", c)
	}
}

func TestHT39_AnAppendWithAnUnknownResultWakesOnce(t *testing.T) {
	for name, fault := range map[string]journaltest.Fault{
		"stored but not acknowledged": journaltest.DropAfterWrite,
		"not stored":                  journaltest.FailBeforeWrite,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			sid := e.waiting()
			e.store.FailAppends(fault, 1)
			e.sweepAfter(5 * time.Minute)
			e.sweepAfter(time.Second)
			e.sweepAfter(time.Second)
			e.wantWakes(sid, 1, "after a retry")
			if c := e.mustClaim(); c.SessionID != sid {
				t.Fatalf("claimed %+v", c)
			}
		})
	}
}
