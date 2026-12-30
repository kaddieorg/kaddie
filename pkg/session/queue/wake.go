package queue

import (
	"context"
	"errors"
	"slices"
	"strings"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
)

// dueWakesLocked returns the waiting sessions whose time has come, the
// longest overdue first.
func (s *Scheduler) dueWakesLocked(now time.Time) []string {
	var due []string
	for sid, at := range s.wakes {
		if !at.After(now) {
			due = append(due, sid)
		}
	}
	slices.SortFunc(due, func(a, b string) int {
		if c := s.wakes[a].Compare(s.wakes[b]); c != 0 {
			return c
		}
		return strings.Compare(a, b)
	})
	return due
}

func (s *Scheduler) fireWakes(ctx context.Context, due []string, halted bool) {
	for _, sid := range due {
		err := s.fireWake(ctx, sid, halted)
		switch {
		case err == nil:
		case errors.Is(err, ErrBudget):
			return // the wakes left stay pending until the budget's day rolls over
		case errors.Is(err, journal.ErrStoreUnavailable):
			s.cfg.Logger.Warn("queue: session not woken, will retry", "session", sid, "error", err)
		default:
			s.cfg.Logger.Error("queue: session can't be woken", "session", sid, "error", err)
			s.mu.Lock()
			delete(s.wakes, sid)
			s.mu.Unlock()
		}
	}
}

// fireWake queues the run a waiting session asked for. In Halted it queues and
// aborts that run in one append, so nothing resumes when the mode returns.
func (s *Scheduler) fireWake(ctx context.Context, sid string, halted bool) error {
	runID := s.cfg.NewID("run")
	return s.j.Do(ctx, sid, journal.MustExist, func(tx *journal.Tx) error {
		s.mu.Lock()
		s.reconcileLocked(tx)
		s.mu.Unlock()
		sum := tx.Summary()
		if at, ok := sum.PendingWake(); !ok || at.After(s.cfg.Now()) {
			return nil
		}

		d, err := queuedDraft(runID, session.RunQueued{
			Attempt: 1, QueuedBy: session.QueuedByTrigger, Reason: session.ReasonWake, InputThroughSeq: sum.LastInputSeq,
		})
		if err != nil {
			return err
		}
		drafts := []session.Draft{d}
		counted := false
		if halted {
			ended, _, err := endDrafts(sum, runID, actorSessions,
				session.RunEnded{Outcome: session.OutcomeAborted, Reason: session.ReasonHalted, Attempt: 1}, true, "", "")
			if err != nil {
				return err
			}
			drafts = append(drafts, ended...)
		} else {
			release, err := s.reserveTrigger(session.SourceTrigger)
			if err != nil {
				return err
			}
			defer func() { release(counted) }()
		}
		if _, err := tx.Append(ctx, "", drafts...); err != nil {
			return err
		}
		counted = true

		s.mu.Lock()
		defer s.mu.Unlock()
		s.reconcileLocked(tx)
		if halted {
			s.rollTriggerDayLocked()
			s.trigCount++
			s.cfg.Metrics.run(session.OutcomeAborted, session.ReasonHalted)
		}
		s.wakeLocked()
		return nil
	})
}
