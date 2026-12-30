// Package queue is the run scheduler of kaddie-sessions (Session Store §5
// and §10): the only code that creates, claims, requeues and ends runs. Run
// state is a fold over records held by the journal. The scheduler adds only
// what no record carries: lease expiry and token hash, the agentThreadId,
// the last Append batchSeq, and the FIFO of queued runs.
package queue

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sort"
	"strconv"
	"sync"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
)

const (
	actorSessions = "kaddie-sessions"
	actorAgent    = "kaddie-agent"
	// maxSummaryRunes is the longest EndRun summary (Session Store §6.1).
	maxSummaryRunes = 2000
	dayLayout       = "2006-01-02"
)

// ModeSource reports the kill switch. An error counts as Halted.
type ModeSource interface {
	Halted(ctx context.Context) (bool, error)
}

// Config configures a Scheduler. Zero values take the defaults below; a zero
// MaxTriggerRunsPerDay means no limit.
type Config struct {
	MaxAttempts          int // 3
	LeaseSeconds         int // 60
	MaxConcurrentRuns    int // 4
	MaxTriggerRunsPerDay int
	ClaimMaxWait         time.Duration // 30 s
	DedupeWindow         time.Duration // 10 m
	Now                  func() time.Time
	NewID                func(prefix string) string
	Mode                 ModeSource
	Metrics              *Metrics
	Logger               *slog.Logger
}

func (c *Config) defaults() {
	if c.MaxAttempts <= 0 {
		c.MaxAttempts = 3
	}
	if c.LeaseSeconds <= 0 {
		c.LeaseSeconds = 60
	}
	if c.MaxConcurrentRuns <= 0 {
		c.MaxConcurrentRuns = 10
	}
	if c.ClaimMaxWait <= 0 {
		c.ClaimMaxWait = 30 * time.Second
	}
	if c.DedupeWindow <= 0 {
		c.DedupeWindow = 10 * time.Minute
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.NewID == nil {
		now := c.Now
		c.NewID = func(prefix string) string { return prefix + "_" + newULID(now()) }
	}
	if c.Logger == nil {
		c.Logger = slog.Default()
	}
}

// Input is a message or a signal posted to a session.
type Input struct {
	// Source is Human (a message from User) or Trigger (a signal from Trigger).
	Source session.Source
	User   string
	// Trigger names the firing trigger for a signal.
	Trigger string
	Text    string
	// Signal is the data of the signal record, a JSON object; "object", when
	// present, is the object reference the summary keeps.
	Signal          json.RawMessage
	ClientRequestID string
}

func (in Input) validate() error {
	switch in.Source {
	case session.SourceHuman:
		if in.User == "" || in.Text == "" {
			return fmt.Errorf("%w: a human message needs a user and text", ErrInvalidArgument)
		}
	case session.SourceTrigger:
		if in.Trigger == "" {
			return fmt.Errorf("%w: a signal needs a trigger name", ErrInvalidArgument)
		}
	default:
		return fmt.Errorf("%w: source %q", ErrInvalidArgument, in.Source)
	}
	return nil
}

func (in Input) actor() string {
	if in.Source == session.SourceHuman {
		return "human:" + in.User
	}
	return "trigger:" + in.Trigger
}

func (in Input) queuedBy() session.QueuedBy {
	if in.Source == session.SourceHuman {
		return session.QueuedByHuman
	}
	return session.QueuedByTrigger
}

func (in Input) reason() string {
	if in.Source == session.SourceHuman {
		return session.ReasonMessage
	}
	return session.ReasonSignal
}

func (in Input) draft() (session.Draft, error) {
	if in.Source == session.SourceHuman {
		return session.NewDraft("", in.actor(), session.TypeMessage, session.Message{Text: in.Text, ClientRequestID: in.ClientRequestID})
	}
	data := in.Signal
	if len(data) == 0 {
		data = json.RawMessage(`{}`)
	}
	return session.NewDraft("", in.actor(), session.TypeSignal, data)
}

// StartInput starts a session with its first input.
type StartInput struct {
	Input
	TriggerInstance string
	Fire            int
}

// StartResult answers StartSession. Seq is the first input's seq.
type StartResult struct {
	SessionID, RunID string
	Seq              uint64
	Replayed         bool
}

// PostResult answers PostInput. Seq is the input's seq; RunID is set when a
// run was queued.
type PostResult struct {
	Seq             uint64
	RunQueued       bool
	RunID           string
	FollowUpPending bool
	Replayed        bool
}

// Claim is a run handed to an agent. LeaseToken is returned once.
type Claim struct {
	RunID          string
	SessionID      string
	Attempt        int
	LeaseToken     string
	LeaseSeconds   int
	LeaseExpiresAt time.Time
	SessionSource  session.Source
	QueuedBy       session.QueuedBy
}

// End is what the agent sends with EndRun.
type End struct {
	Outcome session.Outcome
	Reason  string
	Summary string
	// WaitSeconds asks for a new run that long after this one ended.
	WaitSeconds int
}

type run struct {
	id       string
	session  string
	state    session.RunState
	attempt  int
	queuedBy session.QueuedBy
	queuedAt time.Time

	leaseHash   string
	leaseExpiry time.Time

	reserved bool
	fenced   bool
	overlaid bool

	batchKnown bool
	lastBatch  uint64
	lastResult journal.Result

	humanInput bool
}

func (r *run) held() bool {
	return r.state == session.RunStateClaimed || r.state == session.RunStateRunning
}

func runLess(a, b *run) bool {
	if !a.queuedAt.Equal(b.queuedAt) {
		return a.queuedAt.Before(b.queuedAt)
	}
	return a.id < b.id
}

type (
	claimMemo struct {
		claim   Claim
		expires time.Time
	}
	flight struct {
		done  chan struct{}
		claim *Claim
		err   error
	}
	endedMemo struct {
		hash    string
		outcome session.Outcome
		expires time.Time
	}
	startMemo struct {
		sessionID, runID string
		res              *StartResult
		expires          time.Time
	}
	postMemo struct {
		res     PostResult
		expires time.Time
	}
)

// Scheduler decides every run of one leader.
type Scheduler struct {
	cfg Config
	j   *journal.Journal

	mu        sync.Mutex
	runs      map[string]*run
	bySession map[string]*run
	queue     []*run
	wakes     map[string]time.Time // when each waiting session is due
	active    int
	waiters   map[chan struct{}]struct{}
	claims    map[string]claimMemo
	flights   map[string]*flight
	ended     map[string]endedMemo
	starts    map[string]*startMemo
	posts     map[string]postMemo
	trigDay   string
	trigCount int
	trigWait  int
}

func New(cfg Config, j *journal.Journal) *Scheduler {
	cfg.defaults()
	return &Scheduler{
		cfg:       cfg,
		j:         j,
		runs:      map[string]*run{},
		bySession: map[string]*run{},
		wakes:     map[string]time.Time{},
		waiters:   map[chan struct{}]struct{}{},
		claims:    map[string]claimMemo{},
		flights:   map[string]*flight{},
		ended:     map[string]endedMemo{},
		starts:    map[string]*startMemo{},
		posts:     map[string]postMemo{},
	}
}

func (s *Scheduler) halted(ctx context.Context) bool {
	if s.cfg.Mode == nil {
		return false
	}
	h, err := s.cfg.Mode.Halted(ctx)
	if err != nil {
		s.cfg.Logger.Warn("queue: mode unreadable, treating as Halted", "error", err)
		return true
	}
	return h
}

// Wake tells waiting claimers to look again.
func (s *Scheduler) Wake() {
	s.mu.Lock()
	s.wakeLocked()
	s.mu.Unlock()
}

func (s *Scheduler) wakeLocked() {
	for ch := range s.waiters {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	s.cfg.Metrics.gauges(s.active, len(s.queue))
}

func (s *Scheduler) enqueueLocked(r *run) {
	i := sort.Search(len(s.queue), func(i int) bool { return runLess(r, s.queue[i]) })
	s.queue = slices.Insert(s.queue, i, r)
}

func (s *Scheduler) dequeueLocked(r *run) {
	if i := slices.Index(s.queue, r); i >= 0 {
		s.queue = slices.Delete(s.queue, i, i+1)
	}
}

func parseTime(text string) time.Time {
	t, err := time.Parse(time.RFC3339Nano, text)
	if err != nil {
		return time.Time{}
	}
	return t
}

func (s *Scheduler) reconcileLocked(tx *journal.Tx) {
	sum := tx.Summary()
	if at, ok := sum.PendingWake(); ok && tx.Broken() == nil {
		s.wakes[sum.ID] = at
	} else {
		delete(s.wakes, sum.ID)
	}
	r := s.bySession[sum.ID]
	if r != nil && r.reserved {
		return
	}
	cur := sum.CurrentRun
	if tx.Broken() != nil {
		cur = nil
	}
	if r != nil && (cur == nil || cur.ID != r.id) {
		s.dropLocked(r)
		r = nil
	}
	if cur == nil {
		return
	}
	if r == nil {
		s.adoptLocked(sum.ID, cur)
		return
	}
	switch {
	case cur.State == session.RunStateQueued && r.state != session.RunStateQueued:
		s.releaseLeaseLocked(r)
		r.state = session.RunStateQueued
		r.attempt = cur.Attempt
		s.enqueueLocked(r)
	case cur.State != session.RunStateQueued && r.state == session.RunStateQueued:
		s.dequeueLocked(r)
		s.takeUnknownLeaseLocked(r, cur.State)
		r.attempt = cur.Attempt
	}
}

func (s *Scheduler) adoptLocked(sid string, cur *session.CurrentRun) {
	r := &run{
		id: cur.ID, session: sid, state: cur.State, attempt: cur.Attempt,
		queuedBy: cur.QueuedBy, queuedAt: parseTime(cur.QueuedAt),
	}
	s.runs[r.id] = r
	s.bySession[sid] = r
	if cur.State == session.RunStateQueued {
		s.enqueueLocked(r)
		return
	}
	s.takeUnknownLeaseLocked(r, cur.State)
}

func (s *Scheduler) takeUnknownLeaseLocked(r *run, state session.RunState) {
	r.state = state
	r.leaseHash = ""
	r.leaseExpiry = s.cfg.Now().Add(time.Duration(s.cfg.LeaseSeconds) * time.Second)
	r.batchKnown = false
	r.overlaid = state == session.RunStateRunning
	s.active++
}

func (s *Scheduler) releaseLeaseLocked(r *run) {
	if r.held() || r.reserved {
		s.active--
	}
	r.reserved, r.fenced, r.overlaid = false, false, false
	r.leaseHash = ""
	r.batchKnown, r.lastBatch, r.lastResult = true, 0, journal.Result{}
}

func (s *Scheduler) dropLocked(r *run) {
	if s.runs[r.id] != r {
		return
	}
	s.dequeueLocked(r)
	if r.held() || r.reserved {
		s.active--
	}
	delete(s.runs, r.id)
	delete(s.bySession, r.session)
}

func (s *Scheduler) rollTriggerDayLocked() {
	if day := s.cfg.Now().UTC().Format(dayLayout); day != s.trigDay {
		s.trigDay, s.trigCount = day, 0
	}
}

func (s *Scheduler) reserveTrigger(source session.Source) (release func(counted bool), err error) {
	if source != session.SourceTrigger {
		return func(bool) {}, nil
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.rollTriggerDayLocked()
	if s.cfg.MaxTriggerRunsPerDay > 0 && s.trigCount+s.trigWait >= s.cfg.MaxTriggerRunsPerDay {
		return nil, fmt.Errorf("%w: %d trigger runs today", ErrBudget, s.trigCount)
	}
	s.trigWait++
	return func(counted bool) {
		s.mu.Lock()
		s.trigWait--
		if counted {
			s.rollTriggerDayLocked()
			s.trigCount++
		}
		s.mu.Unlock()
	}, nil
}

func (s *Scheduler) prune(now time.Time) {
	for k, m := range s.claims {
		if now.After(m.expires) {
			delete(s.claims, k)
		}
	}
	for k, m := range s.ended {
		if now.After(m.expires) {
			delete(s.ended, k)
		}
	}
	for k, m := range s.starts {
		if now.After(m.expires) {
			delete(s.starts, k)
		}
	}
	for k, m := range s.posts {
		if now.After(m.expires) {
			delete(s.posts, k)
		}
	}
}

func queuedDraft(runID string, q session.RunQueued) (session.Draft, error) {
	return session.NewDraft(runID, actorSessions, session.TypeRunQueued, q)
}

// StartSession writes session_started, the first input and run_queued in one
// append with expectedSeq 0 (§8.1 step 5).
func (s *Scheduler) StartSession(ctx context.Context, in StartInput) (StartResult, error) {
	res, err := s.startSession(ctx, in)
	switch {
	case err != nil:
		s.cfg.Metrics.session(in.Source, sessionRefused)
	case res.Replayed:
		s.cfg.Metrics.session(in.Source, sessionReplayed)
	default:
		s.cfg.Metrics.session(in.Source, sessionStarted)
	}
	return res, err
}

func (s *Scheduler) startSession(ctx context.Context, in StartInput) (StartResult, error) {
	if err := in.validate(); err != nil {
		return StartResult{}, err
	}
	if s.halted(ctx) {
		return StartResult{}, ErrHalted
	}
	memo, done, retry := s.startMemoFor(in.Input)
	if done != nil {
		done.Replayed = true
		return *done, nil
	}
	release, err := s.reserveTrigger(in.Source)
	if err != nil {
		return StartResult{}, err
	}
	counted := false
	defer func() { release(counted) }()

	drafts, err := startDrafts(in, memo.runID)
	if err != nil {
		return StartResult{}, err
	}
	const key = "start"
	var out StartResult
	fn := func(tx *journal.Tx) error {
		res, ok := tx.Result(key)
		if !ok {
			var err error
			if res, err = tx.Append(ctx, key, drafts...); err != nil {
				return err
			}
		}
		counted = !ok || retry
		s.mu.Lock()
		s.reconcileLocked(tx)
		s.wakeLocked()
		s.mu.Unlock()
		out = StartResult{SessionID: memo.sessionID, RunID: memo.runID, Seq: res.FirstSeq + 1, Replayed: res.Replayed}
		return nil
	}
	err = s.j.Do(ctx, memo.sessionID, journal.MustCreate, fn)
	if errors.Is(err, journal.ErrExists) && retry {
		err = s.j.Do(ctx, memo.sessionID, journal.MustExist, fn)
	}
	if err != nil {
		return StartResult{}, err
	}
	s.mu.Lock()
	memo.res = &out
	s.mu.Unlock()
	return out, nil
}

// RememberedStart returns the first response to a StartSession the same
// requester made under in.ClientRequestID, marked Replayed, while it is
// remembered (§7.3). The caller answers a retry with it before spending
// anything on a new start.
func (s *Scheduler) RememberedStart(in Input) (StartResult, bool) {
	if in.ClientRequestID == "" {
		return StartResult{}, false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.prune(s.cfg.Now())
	m, ok := s.starts[requestKey(in)]
	if !ok || m.res == nil {
		return StartResult{}, false
	}
	res := *m.res
	res.Replayed = true
	return res, true
}

func requestKey(in Input) string {
	a := in.actor()
	return strconv.Itoa(len(a)) + ":" + a + in.ClientRequestID
}

func (s *Scheduler) startMemoFor(in Input) (memo *startMemo, done *StartResult, retry bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	now := s.cfg.Now()
	s.prune(now)
	if in.ClientRequestID != "" {
		if m, ok := s.starts[requestKey(in)]; ok {
			if m.res != nil {
				cp := *m.res
				return m, &cp, false
			}
			return m, nil, true
		}
	}
	memo = &startMemo{
		sessionID: s.cfg.NewID("ses"), runID: s.cfg.NewID("run"),
		expires: now.Add(s.cfg.DedupeWindow),
	}
	if in.ClientRequestID != "" {
		s.starts[requestKey(in)] = memo
	}
	return memo, nil, false
}

func startDrafts(in StartInput, rid string) ([]session.Draft, error) {
	started := session.SessionStarted{Source: in.Source, RequestedBy: in.User}
	if in.Source == session.SourceTrigger {
		var sig struct {
			Object *session.ObjectRef `json:"object"`
		}
		_ = json.Unmarshal(in.Signal, &sig)
		started.RequestedBy = in.Trigger
		started.Trigger, started.TriggerInstance, started.Fire = in.Trigger, in.TriggerInstance, in.Fire
		started.Title = session.TriggerTitle(in.Trigger, sig.Object)
	} else {
		started.Title = session.MessageTitle(in.Text)
	}
	d1, err := session.NewDraft("", in.actor(), session.TypeSessionStarted, started)
	if err != nil {
		return nil, err
	}
	d2, err := in.draft()
	if err != nil {
		return nil, err
	}
	d3, err := queuedDraft(rid, session.RunQueued{Attempt: 1, QueuedBy: in.queuedBy(), Reason: session.ReasonStart, InputThroughSeq: 2})
	if err != nil {
		return nil, err
	}
	return []session.Draft{d1, d2, d3}, nil
}

// PostInput stores a message or signal and, when the session has no
// non-terminal run, queues one (§8.2, §10.1). Input during a run only sets
// followUpPending, through the fold, when the run has been claimed.
func (s *Scheduler) PostInput(ctx context.Context, sid string, in Input) (PostResult, error) {
	if err := in.validate(); err != nil {
		return PostResult{}, err
	}
	if s.halted(ctx) {
		return PostResult{}, ErrHalted
	}
	memoKey, key := "", ""
	if in.ClientRequestID != "" {
		key = "in:" + requestKey(in)
		memoKey = sid + "\x00" + key
		s.mu.Lock()
		m, ok := s.posts[memoKey]
		s.mu.Unlock()
		if ok {
			res := m.res
			res.Replayed = true
			return res, nil
		}
	}
	inDraft, err := in.draft()
	if err != nil {
		return PostResult{}, err
	}
	newRun := s.cfg.NewID("run")

	var out PostResult
	err = s.j.Do(ctx, sid, journal.MustExist, func(tx *journal.Tx) error {
		sum := tx.Summary()
		s.mu.Lock()
		s.reconcileLocked(tx)
		s.mu.Unlock()

		if res, ok := tx.Result(key); ok && key != "" {
			after := tx.Summary()
			out = PostResult{Seq: res.FirstSeq, RunQueued: res.LastSeq > res.FirstSeq, FollowUpPending: after.FollowUpPending, Replayed: true}
			if out.RunQueued && after.CurrentRun != nil {
				out.RunID = after.CurrentRun.ID
			}
			return nil
		}

		drafts := []session.Draft{inDraft}
		queueRun := sum.CurrentRun == nil
		counted := false
		if queueRun {
			release, err := s.reserveTrigger(in.Source)
			if err != nil {
				return err
			}
			defer func() { release(counted) }()
			q, err := queuedDraft(newRun, session.RunQueued{
				Attempt: 1, QueuedBy: in.queuedBy(), Reason: in.reason(), InputThroughSeq: sum.LastSeq + 1,
			})
			if err != nil {
				return err
			}
			drafts = append(drafts, q)
		}
		res, err := tx.Append(ctx, key, drafts...)
		if err != nil {
			return err
		}
		counted = queueRun
		after := tx.Summary()
		s.mu.Lock()
		s.reconcileLocked(tx)
		if r := s.bySession[sid]; r != nil && after.FollowUpPending && in.Source == session.SourceHuman {
			r.humanInput = true
		}
		s.wakeLocked()
		s.mu.Unlock()
		out = PostResult{Seq: res.FirstSeq, RunQueued: queueRun, FollowUpPending: after.FollowUpPending}
		if queueRun {
			out.RunID = newRun
		}
		return nil
	})
	if err != nil {
		return PostResult{}, err
	}
	if memoKey != "" {
		s.mu.Lock()
		s.posts[memoKey] = postMemo{res: out, expires: s.cfg.Now().Add(s.cfg.DedupeWindow)}
		s.mu.Unlock()
	}
	return out, nil
}

func (s *Scheduler) followQueuedBy(r *run) session.QueuedBy {
	if r.humanInput {
		return session.QueuedByHuman
	}
	return session.QueuedByTrigger
}

func endDrafts(sum session.Summary, runID, actor string, ended session.RunEnded, halted bool, followID string, followBy session.QueuedBy) ([]session.Draft, bool, error) {
	d, err := session.NewDraft(runID, actor, session.TypeRunEnded, ended)
	if err != nil {
		return nil, false, err
	}
	drafts := []session.Draft{d}
	owed := sum.FollowUpPending && !halted && ended.Outcome != session.OutcomeAborted
	if owed {
		q, err := queuedDraft(followID, session.RunQueued{
			Attempt: 1, QueuedBy: followBy, Reason: session.ReasonFollowUp, InputThroughSeq: sum.LastInputSeq,
		})
		if err != nil {
			return nil, false, err
		}
		drafts = append(drafts, q)
	}
	return drafts, owed, nil
}

func outcomeOf(state session.RunState) session.Outcome {
	switch state {
	case session.RunStateCompleted:
		return session.OutcomeCompleted
	case session.RunStateFailed:
		return session.OutcomeFailed
	}
	return session.OutcomeAborted
}

// DeleteSession removes a session and forgets its run, so the agent's next
// call gets StaleLease.
func (s *Scheduler) DeleteSession(ctx context.Context, sid string) error {
	_, err := s.DeleteSessionIf(ctx, sid, func(session.Summary) bool { return true })
	return err
}

// DeleteSessionIf is DeleteSession when cond holds for the session's current
// summary, checked under the session's write mutex so that no write lands
// between the check and the delete. It reports whether it deleted.
func (s *Scheduler) DeleteSessionIf(ctx context.Context, sid string, cond func(session.Summary) bool) (bool, error) {
	deleted := false
	err := s.j.Do(ctx, sid, journal.MustExist, func(tx *journal.Tx) error {
		if !cond(tx.Summary()) {
			return nil
		}
		if err := tx.Delete(ctx); err != nil {
			return err
		}
		deleted = true
		s.mu.Lock()
		if r := s.bySession[sid]; r != nil {
			s.dropLocked(r)
		}
		delete(s.wakes, sid)
		s.wakeLocked()
		s.mu.Unlock()
		return nil
	})
	return deleted, err
}
