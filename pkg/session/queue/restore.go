package queue

import (
	"context"
	"errors"
	"fmt"
	"sync"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
)

const restoreWorkers = 16

// Restore rebuilds the scheduler from the journal's summaries (§13 steps
// 4-6). It runs once, after journal.Load, before the leader serves.
func (s *Scheduler) Restore(ctx context.Context) error {
	halted := s.halted(ctx)
	today := s.cfg.Now().UTC().Format(dayLayout)
	var ids []string
	trig := 0
	for _, sum := range s.j.Snapshot() {
		if sum.Unfinished() {
			ids = append(ids, sum.ID)
			continue
		}
		trig += sum.Counts.TriggerRunsByDay[today]
	}
	s.mu.Lock()
	s.trigDay, s.trigCount = today, trig
	s.mu.Unlock()

	return s.restoreAll(ctx, ids, halted, today)
}

func (s *Scheduler) restoreAll(ctx context.Context, ids []string, halted bool, today string) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	work := make(chan string)
	var wg sync.WaitGroup
	var once sync.Once
	var first error
	for range restoreWorkers {
		wg.Go(func() {
			for id := range work {
				err := s.j.Do(ctx, id, journal.MustExist, func(tx *journal.Tx) error {
					return s.restoreSession(ctx, tx, halted, today)
				})
				switch {
				case err == nil, errors.Is(err, journal.ErrNotFound):
				case errors.Is(err, session.ErrIntegrity):
					s.cfg.Logger.Error("queue: restore skipped a session that fails verification", "session", id, "error", err)
				default:
					once.Do(func() {
						first = fmt.Errorf("queue: restore session %s: %w", id, err)
						cancel()
					})
				}
			}
		})
	}
feed:
	for _, id := range ids {
		select {
		case work <- id:
		case <-ctx.Done():
			break feed
		}
	}
	close(work)
	wg.Wait()
	if first != nil {
		return first
	}
	s.Wake()
	return nil
}

func (s *Scheduler) restoreSession(ctx context.Context, tx *journal.Tx, halted bool, today string) error {
	sum := tx.Summary()
	cur := sum.CurrentRun
	s.mu.Lock()
	s.trigCount += sum.Counts.TriggerRunsByDay[today]
	s.mu.Unlock()
	if err := tx.Broken(); err != nil {
		return err
	}

	switch {
	case cur == nil:
		s.mu.Lock()
		s.reconcileLocked(tx)
		s.mu.Unlock()
		if !sum.FollowUpPending || halted {
			return nil
		}
		by := session.QueuedByTrigger
		if sum.Source == session.SourceHuman {
			by = session.QueuedByHuman
		}
		d, err := queuedDraft(s.cfg.NewID("run"), session.RunQueued{
			Attempt: 1, QueuedBy: by, Reason: session.ReasonFollowUp, InputThroughSeq: sum.LastInputSeq,
		})
		if err != nil {
			return err
		}
		if _, err := tx.Append(ctx, "", d); err != nil {
			return err
		}
		s.mu.Lock()
		s.reconcileLocked(tx)
		if by == session.QueuedByTrigger {
			s.trigCount++
		}
		s.mu.Unlock()

	case halted:
		drafts, _, err := endDrafts(sum, cur.ID, actorSessions,
			session.RunEnded{Outcome: session.OutcomeAborted, Reason: session.ReasonHalted, Attempt: cur.Attempt}, true, "", "")
		if err != nil {
			return err
		}
		if _, err := tx.Append(ctx, "", drafts...); err != nil {
			return err
		}
		s.mu.Lock()
		s.reconcileLocked(tx)
		s.cfg.Metrics.run(session.OutcomeAborted, session.ReasonHalted)
		s.mu.Unlock()

	case cur.State == session.RunStateQueued:
		s.mu.Lock()
		s.reconcileLocked(tx)
		s.mu.Unlock()

	default:
		s.mu.Lock()
		s.reconcileLocked(tx)
		if r := s.bySession[sum.ID]; r != nil {
			r.leaseHash, r.humanInput = cur.LeaseTokenHash, cur.HumanInput
		}
		s.mu.Unlock()
	}
	return nil
}
