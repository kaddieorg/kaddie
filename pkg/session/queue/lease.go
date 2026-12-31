package queue

import (
	"context"
	"crypto/subtle"
	"fmt"
	"sort"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
)

func (s *Scheduler) heldLocked(runID, token string) (*run, error) {
	r := s.runs[runID]
	if r == nil || !r.held() || r.reserved || r.fenced || r.leaseHash == "" {
		return nil, ErrStaleLease
	}
	if subtle.ConstantTimeCompare([]byte(hashToken(token)), []byte(r.leaseHash)) != 1 {
		return nil, ErrStaleLease
	}
	return r, nil
}

func (s *Scheduler) renewLocked(r *run) time.Time {
	r.leaseExpiry = s.cfg.Now().Add(time.Duration(s.cfg.LeaseSeconds) * time.Second)
	return r.leaseExpiry
}

// Held checks the lease without renewing it, for ReadRun, and returns the
// run's session.
func (s *Scheduler) Held(runID, token string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r, err := s.heldLocked(runID, token)
	if err != nil {
		return "", err
	}
	return r.session, nil
}

// Heartbeat renews the lease and returns its new expiry. The first call for
// an attempt moves the run from Claimed to Running, which no record carries.
func (s *Scheduler) Heartbeat(ctx context.Context, runID, token string) (time.Time, error) {
	s.mu.Lock()
	r, err := s.heldLocked(runID, token)
	if err != nil {
		s.mu.Unlock()
		return time.Time{}, err
	}
	expiry := s.renewLocked(r)
	if r.state == session.RunStateClaimed {
		tr, err := Next(r.state, EventStart, Facts{})
		if err != nil {
			s.mu.Unlock()
			return time.Time{}, err
		}
		r.state = tr.To
	}
	sid, overlay := r.session, !r.overlaid
	s.mu.Unlock()
	if overlay {
		s.overlayRunning(ctx, sid, runID)
	}
	return expiry, nil
}

func (s *Scheduler) overlayRunning(ctx context.Context, sid, runID string) {
	err := s.j.Do(ctx, sid, journal.MustExist, func(tx *journal.Tx) error {
		if cur := tx.Summary().CurrentRun; cur != nil && cur.ID == runID && cur.State == session.RunStateClaimed {
			tx.SetRunState(session.RunStateRunning)
		}
		s.mu.Lock()
		if r := s.runs[runID]; r != nil {
			r.overlaid = true
		}
		s.mu.Unlock()
		return nil
	})
	if err != nil {
		s.cfg.Logger.Debug("queue: running overlay deferred", "session", sid, "run", runID, "error", err)
	}
}

// Append stores an agent's batch of records for a held run (§8.7). batchSeq
// counts from 1 per attempt: last+1 appends, a repeat of last returns the
// earlier result, anything else is ErrInvalidArgument.
func (s *Scheduler) Append(ctx context.Context, runID, token string, batchSeq uint64, drafts []session.Draft) (journal.Result, error) {
	if batchSeq < 1 || len(drafts) == 0 {
		return journal.Result{}, fmt.Errorf("%w: batchSeq from 1 and at least one record", ErrInvalidArgument)
	}
	for i, d := range drafts {
		if err := session.ValidateAgentDraft(d); err != nil {
			return journal.Result{}, fmt.Errorf("record %d: %w", i, err)
		}
	}
	sid, err := s.Held(runID, token)
	if err != nil {
		return journal.Result{}, err
	}

	var out journal.Result
	err = s.j.Do(ctx, sid, journal.MustExist, func(tx *journal.Tx) error {
		s.mu.Lock()
		s.reconcileLocked(tx)
		r, err := s.heldLocked(runID, token)
		if err != nil {
			s.mu.Unlock()
			return err
		}
		if r.batchKnown && batchSeq == r.lastBatch && r.lastBatch > 0 {
			s.renewLocked(r)
			out = r.lastResult
			out.Replayed = true
			s.mu.Unlock()
			return nil
		}
		if r.batchKnown && batchSeq != r.lastBatch+1 {
			s.mu.Unlock()
			return fmt.Errorf("%w: batchSeq %d after %d", ErrInvalidArgument, batchSeq, r.lastBatch)
		}
		s.renewLocked(r)
		if r.state == session.RunStateClaimed {
			tr, err := Next(r.state, EventStart, Facts{})
			if err != nil {
				s.mu.Unlock()
				return err
			}
			r.state = tr.To
		}
		attempt := r.attempt
		s.mu.Unlock()

		sealed := make([]session.Draft, len(drafts))
		for i, d := range drafts {
			sealed[i] = session.Draft{Run: runID, Actor: actorAgent, Type: d.Type, Data: d.Data}
		}
		key := fmt.Sprintf("batch:%s:%d:%d", runID, attempt, batchSeq)
		res, err := tx.Append(ctx, key, sealed...)
		if err != nil {
			return err
		}
		s.mu.Lock()
		if r.state == session.RunStateRunning && !r.overlaid {
			tx.SetRunState(session.RunStateRunning)
			r.overlaid = true
		}
		r.batchKnown, r.lastBatch, r.lastResult = true, batchSeq, res
		s.mu.Unlock()
		out = res
		return nil
	})
	return out, err
}

// EndRun ends a held run with the agent's outcome (§10.5). run_ended and any
// owed follow-up run_queued are one append. Repeating the same outcome under
// the same lease succeeds.
func (s *Scheduler) EndRun(ctx context.Context, runID, token string, end End) error {
	if len([]rune(end.Summary)) > maxSummaryRunes {
		return fmt.Errorf("%w: summary over %d characters", journal.ErrTooLarge, maxSummaryRunes)
	}
	if _, err := Next(session.RunStateRunning, EventEnd, Facts{Outcome: end.Outcome, Reason: end.Reason}); err != nil {
		return err
	}
	hash := hashToken(token)

	s.mu.Lock()
	if m, ok := s.ended[runID]; ok && m.hash == hash && m.outcome == end.Outcome && !s.cfg.Now().After(m.expires) {
		s.mu.Unlock()
		return nil
	}
	r, err := s.heldLocked(runID, token)
	if err != nil {
		s.mu.Unlock()
		return err
	}
	sid := r.session
	s.mu.Unlock()

	halted := s.halted(ctx)
	followID := s.cfg.NewID("run")
	endKey := "end:" + runID
	return s.j.Do(ctx, sid, journal.MustExist, func(tx *journal.Tx) error {
		sum := tx.Summary()
		s.mu.Lock()
		r, err := s.heldLocked(runID, token)
		if err != nil {
			s.mu.Unlock()
			return err
		}
		if _, ok := tx.Result(endKey); ok {
			s.reconcileLocked(tx)
			s.cfg.Metrics.run(end.Outcome, end.Reason)
			s.rememberEndLocked(runID, hash, end.Outcome)
			s.wakeLocked()
			s.mu.Unlock()
			return nil
		}
		s.reconcileLocked(tx)
		if s.runs[runID] != r {
			s.mu.Unlock()
			return ErrStaleLease
		}
		tr, err := Next(r.state, EventEnd, Facts{Outcome: end.Outcome, Reason: end.Reason})
		if err != nil {
			s.mu.Unlock()
			return err
		}
		r.fenced = true
		attempt, followBy := r.attempt, s.followQueuedBy(r)
		s.mu.Unlock()

		drafts, owed, err := endDrafts(sum, runID, actorAgent,
			session.RunEnded{Outcome: end.Outcome, Reason: tr.Reason, Attempt: attempt, Summary: end.Summary, WaitSeconds: end.WaitSeconds},
			halted, followID, followBy)
		if err == nil {
			_, err = tx.Append(ctx, endKey, drafts...)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		if err != nil {
			r.fenced = false
			return err
		}
		r.fenced = false
		s.reconcileLocked(tx)
		s.cfg.Metrics.run(end.Outcome, tr.Reason)
		s.rememberEndLocked(runID, hash, end.Outcome)
		if owed && followBy == session.QueuedByTrigger {
			s.rollTriggerDayLocked()
			s.trigCount++
		}
		s.wakeLocked()
		return nil
	})
}

func (s *Scheduler) rememberEndLocked(runID, hash string, outcome session.Outcome) {
	s.ended[runID] = endedMemo{hash: hash, outcome: outcome, expires: s.cfg.Now().Add(s.cfg.DedupeWindow)}
}

// Run drives the 1 s sweeper until ctx ends.
func (s *Scheduler) Run(ctx context.Context) {
	t := time.NewTicker(time.Second)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			s.Sweep(ctx)
		}
	}
}

// Sweep expires the leases that have run out (§10.4), wakes the waiting
// sessions that are due and, in Halted, aborts every Queued run (§12.1). Run
// calls it once a second.
func (s *Scheduler) Sweep(ctx context.Context) {
	halted := s.halted(ctx)
	now := s.cfg.Now()
	s.mu.Lock()
	s.prune(now)
	var expired, queued []*run
	for _, r := range s.runs {
		if r.reserved || r.fenced {
			continue
		}
		switch {
		case r.held() && !r.leaseExpiry.After(now):
			expired = append(expired, r)
		case r.state == session.RunStateQueued && halted:
			queued = append(queued, r)
		}
	}
	due := s.dueWakesLocked(now)
	s.mu.Unlock()
	for _, rs := range [][]*run{expired, queued} {
		sort.Slice(rs, func(i, j int) bool { return runLess(rs[i], rs[j]) })
	}
	for _, r := range expired {
		s.expire(ctx, r, halted)
	}
	for _, r := range queued {
		s.abortQueued(ctx, r)
	}
	s.fireWakes(ctx, due, halted)
}

func (s *Scheduler) expire(ctx context.Context, r *run, halted bool) {
	followID := s.cfg.NewID("run")
	err := s.j.Do(ctx, r.session, journal.MustExist, func(tx *journal.Tx) error {
		sum := tx.Summary()
		s.mu.Lock()
		s.reconcileLocked(tx)
		if s.runs[r.id] != r || r.reserved || !r.held() || r.leaseExpiry.After(s.cfg.Now()) {
			s.wakeLocked()
			s.mu.Unlock()
			return nil
		}
		tr, err := Next(r.state, EventExpire, Facts{Attempt: r.attempt, MaxAttempts: s.cfg.MaxAttempts, Halted: halted})
		if err != nil {
			s.mu.Unlock()
			return err
		}
		r.fenced = true
		attempt, queuedBy, followBy := r.attempt, r.queuedBy, s.followQueuedBy(r)
		s.mu.Unlock()

		var (
			drafts []session.Draft
			owed   bool
		)
		if tr.Record == session.TypeRunQueued {
			var d session.Draft
			d, err = queuedDraft(r.id, session.RunQueued{
				Attempt: attempt + 1, QueuedBy: queuedBy, Reason: tr.Reason, InputThroughSeq: sum.LastInputSeq,
			})
			drafts = []session.Draft{d}
		} else {
			drafts, owed, err = endDrafts(sum, r.id, actorSessions,
				session.RunEnded{Outcome: outcomeOf(tr.To), Reason: tr.Reason, Attempt: attempt}, halted, followID, followBy)
		}
		if err == nil {
			_, err = tx.Append(ctx, "", drafts...)
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		r.fenced = false
		if err != nil {
			return err
		}
		s.reconcileLocked(tx)
		if tr.Record == session.TypeRunEnded {
			s.cfg.Metrics.run(outcomeOf(tr.To), tr.Reason)
		}
		if owed && followBy == session.QueuedByTrigger {
			s.rollTriggerDayLocked()
			s.trigCount++
		}
		s.wakeLocked()
		return nil
	})
	if err != nil {
		s.cfg.Logger.Warn("queue: lease expiry not recorded, will retry", "session", r.session, "run", r.id, "error", err)
	}
}

func (s *Scheduler) abortQueued(ctx context.Context, r *run) {
	err := s.j.Do(ctx, r.session, journal.MustExist, func(tx *journal.Tx) error {
		sum := tx.Summary()
		s.mu.Lock()
		s.reconcileLocked(tx)
		if s.runs[r.id] != r || r.reserved || r.state != session.RunStateQueued {
			s.mu.Unlock()
			return nil
		}
		tr, err := Next(r.state, EventHalt, Facts{})
		attempt := r.attempt
		s.mu.Unlock()
		if err != nil {
			return err
		}
		drafts, _, err := endDrafts(sum, r.id, actorSessions,
			session.RunEnded{Outcome: outcomeOf(tr.To), Reason: tr.Reason, Attempt: attempt}, true, "", "")
		if err == nil {
			_, err = tx.Append(ctx, "", drafts...)
		}
		if err != nil {
			return err
		}
		s.mu.Lock()
		s.reconcileLocked(tx)
		s.cfg.Metrics.run(outcomeOf(tr.To), tr.Reason)
		s.wakeLocked()
		s.mu.Unlock()
		return nil
	})
	if err != nil {
		s.cfg.Logger.Warn("queue: halted run not aborted, will retry", "session", r.session, "run", r.id, "error", err)
	}
}
