package journal

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

func (j *Journal) appendLocked(ctx context.Context, e *entry, key string, drafts []session.Draft) (Result, error) {
	if r, ok := e.keys.get(key); ok && key != "" {
		r.Replayed = true
		return r, nil
	}
	if j.fenced.Load() {
		return Result{}, ErrLostLeadership
	}
	if err := e.broken(); err != nil {
		return Result{}, err
	}
	if e.pending != nil {
		return Result{}, fmt.Errorf("%w: session %s is unsynced until its next transaction", ErrStoreUnavailable, e.id)
	}
	if len(drafts) == 0 {
		return Result{}, fmt.Errorf("%w: no records", session.ErrInvalidRecord)
	}

	records, lines, tail, err := session.Seal(e.id, e.tail, j.cfg.Now(), drafts)
	if err != nil {
		return Result{}, err
	}
	if err := j.checkSizes(e, lines); err != nil {
		return Result{}, err
	}
	trial := cloneSummary(e.sum)
	for i, r := range records {
		if err := trial.Apply(r, len(lines[i])); err != nil {
			return Result{}, err
		}
	}

	err = j.timed("append", func() error {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), j.cfg.AppendTimeout)
		defer cancel()
		return j.store.Append(c, sessionstore.SessionID(e.id), e.tail.Seq, lines)
	})
	switch {
	case err == nil:
		return j.commit(e, records, tail, trial, key), nil
	case errors.Is(err, sessionstore.ErrConflict):
		return Result{}, j.fence(err)
	case errors.Is(err, sessionstore.ErrLineTooLarge):
		return Result{}, fmt.Errorf("%w: %w", ErrTooLarge, err)
	case errors.Is(err, sessionstore.ErrSessionTooLarge):
		return Result{}, fmt.Errorf("%w: %w", ErrSessionTooLarge, err)
	case errors.Is(err, sessionstore.ErrImmutable):
		return Result{}, err
	}
	e.pending = &pending{lines: lines, records: records, tail: tail, trial: trial, key: key}
	j.cfg.Metrics.unsynced(1)
	j.log.Warn("journal: append outcome unknown, session unsynced", "session", e.id, "error", err)
	return Result{}, fmt.Errorf("%w: append: %w", ErrStoreUnavailable, err)
}

func (e *entry) broken() error {
	if e.stuck {
		return fmt.Errorf("%w: session %s does not verify up to the store tail", session.ErrIntegrity, e.id)
	}
	return nil
}

func (j *Journal) checkSizes(e *entry, lines [][]byte) error {
	caps := j.store.Capabilities()
	total := e.sum.Counts.Bytes
	for _, l := range lines {
		if caps.MaxLineBytes > 0 && int64(len(l)) > caps.MaxLineBytes {
			return fmt.Errorf("%w: %d bytes, limit %d", ErrTooLarge, len(l), caps.MaxLineBytes)
		}
		total += int64(len(l))
	}
	if caps.MaxSessionBytes > 0 && total > caps.MaxSessionBytes {
		return fmt.Errorf("%w: %d bytes, limit %d", ErrSessionTooLarge, total, caps.MaxSessionBytes)
	}
	return nil
}

func (j *Journal) fence(cause error) error {
	err := fmt.Errorf("%w: %w", ErrLostLeadership, cause)
	j.fenced.Store(true)
	j.conflict.Do(func() {
		j.log.Error("journal: store reports another writer, stopping")
		if j.cfg.OnConflict != nil {
			j.cfg.OnConflict(err)
		}
	})
	return err
}

func (j *Journal) commit(e *entry, records []session.Record, tail session.Tail, trial session.Summary, key string) Result {
	owed := records[0].Seq == 1 || (trial.Unfinished() && !e.sum.Unfinished())
	e.sum = trial
	e.tail = tail
	res := Result{FirstSeq: records[0].Seq, LastSeq: records[len(records)-1].Seq}
	e.keys.put(key, res)
	e.publishLocked(j, true)
	if owed {
		e.sumMu.Lock()
		e.owed = e.ver
		e.sumMu.Unlock()
	}
	j.notify(Commit{Session: e.id, Records: records, Summary: cloneSummary(e.sum)})
	return res
}

func (j *Journal) resync(ctx context.Context, e *entry) error {
	p := e.pending
	var stored [][]byte
	err := j.timed("read", func() error {
		c, cancel := context.WithTimeout(context.WithoutCancel(ctx), storeTimeout)
		defer cancel()
		it, err := j.store.Read(c, sessionstore.SessionID(e.id), e.tail.Seq)
		if err != nil {
			return err
		}
		defer it.Close()
		for it.Next() {
			if len(stored) > len(p.lines) {
				break
			}
			stored = append(stored, bytes.Clone(it.Line()))
		}
		return it.Err()
	})
	if err != nil {
		return fmt.Errorf("%w: resync: %w", ErrStoreUnavailable, err)
	}

	switch {
	case len(stored) == 0:
		e.pending = nil
		j.cfg.Metrics.unsynced(-1)
		return nil
	case len(stored) != len(p.lines) || !equalLines(stored, p.lines):
		return j.fence(sessionstore.ErrConflict)
	}
	e.pending = nil
	j.cfg.Metrics.unsynced(-1)
	j.commit(e, p.records, p.tail, p.trial, p.key)
	return nil
}

func equalLines(a, b [][]byte) bool {
	for i := range a {
		if !bytes.Equal(a[i], b[i]) {
			return false
		}
	}
	return true
}
