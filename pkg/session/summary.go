package session

import (
	"fmt"
	"slices"
	"strings"
	"time"
)

const (
	// MaxSummaryObjects caps Summary.Objects (harness §4.5).
	MaxSummaryObjects = 200
	// TriggerRunDays is how many UTC days of triggerRunsByDay a summary keeps.
	TriggerRunDays = 2
)

// Summary is the per-session document of Session Store §6.3. It is a pure
// fold over the session's records: Apply one record at a time, or Rebuild from
// the stored lines. Field names are the document's, plus LastInputSeq, the seq
// of the latest message or signal.
type Summary struct {
	V                int         `json:"v"`
	ID               string      `json:"id"`
	CreatedAt        string      `json:"createdAt"`
	LastActivityAt   string      `json:"lastActivityAt"`
	Source           Source      `json:"source"`
	RequestedBy      string      `json:"requestedBy"`
	Trigger          string      `json:"trigger,omitempty"`
	TriggerInstance  string      `json:"triggerInstance,omitempty"`
	Fire             int         `json:"fire,omitempty"`
	Title            string      `json:"title"`
	Counts           Counts      `json:"counts"`
	Participants     []string    `json:"participants"`
	Namespaces       []string    `json:"namespaces"`
	ClusterWide      bool        `json:"clusterWide"`
	Objects          []ObjectRef `json:"objects"`
	ObjectsTruncated bool        `json:"objectsTruncated"`
	CurrentRun       *CurrentRun `json:"currentRun,omitempty"`
	FollowUpPending  bool        `json:"followUpPending"`
	LastRun          *LastRun    `json:"lastRun,omitempty"`
	Proposals        []string    `json:"proposals"`
	LastSeq          uint64      `json:"lastSeq"`
	LastHash         string      `json:"lastHash"`
	LastInputSeq     uint64      `json:"lastInputSeq"`
	Integrity        Integrity   `json:"integrity"`
}

type Counts struct {
	Runs             int            `json:"runs"`
	Proposals        int            `json:"proposals"`
	Records          uint64         `json:"records"`
	Bytes            int64          `json:"bytes"`
	TriggerRunsByDay map[string]int `json:"triggerRunsByDay"`
}

// CurrentRun is the session's non-terminal run. The fold yields Queued or
// Claimed; the scheduler overlays Running, which no record carries.
type CurrentRun struct {
	ID            string   `json:"id"`
	State         RunState `json:"state"`
	Attempt       int      `json:"attempt"`
	QueuedBy      QueuedBy `json:"queuedBy"`
	QueuedAt      string   `json:"queuedAt"`
	FirstClaimSeq uint64   `json:"firstClaimSeq"`
	// LeaseTokenHash is the hash of the current claim's lease token, empty
	// while the run is queued.
	LeaseTokenHash string `json:"leaseTokenHash,omitempty"`
	// HumanInput is set when a human message arrived after the first claim.
	HumanInput bool `json:"humanInput,omitempty"`
}

type LastRun struct {
	ID      string  `json:"id"`
	Outcome Outcome `json:"outcome"`
	Reason  string  `json:"reason"`
	EndedAt string  `json:"endedAt"`
	Summary string  `json:"summary"`
	// WakeAt is when a run that ended with a wait asked to be woken.
	WakeAt string `json:"wakeAt,omitempty"`
}

// PendingWake is when a waiting session is due to run again. Any new run
// replaces the wake.
func (s Summary) PendingWake() (at time.Time, ok bool) {
	if s.CurrentRun != nil || s.LastRun == nil || s.LastRun.WakeAt == "" {
		return time.Time{}, false
	}
	at, err := time.Parse(tsLayout, s.LastRun.WakeAt)
	return at, err == nil
}

// Unfinished reports whether the scheduler still owes the session work, so
// that a restart must look at it again.
func (s Summary) Unfinished() bool {
	_, waiting := s.PendingWake()
	return s.CurrentRun != nil || s.FollowUpPending || waiting
}

// NewSummary returns the summary of an empty session.
func NewSummary() Summary {
	return Summary{
		V:            SchemaVersion,
		Integrity:    IntegrityOk,
		Participants: []string{},
		Namespaces:   []string{},
		Objects:      []ObjectRef{},
		Proposals:    []string{},
		Counts:       Counts{TriggerRunsByDay: map[string]int{}},
	}
}

// Rebuild verifies lines from seq 1 and folds them into a summary.
func Rebuild(sessionID string, lines [][]byte) (Summary, error) {
	if len(lines) == 0 {
		return Summary{}, fmt.Errorf("%w: session %s has no records", ErrInvalidRecord, sessionID)
	}
	s := NewSummary()
	v := NewVerifier(sessionID, 0, "")
	for _, line := range lines {
		r, err := v.Next(line)
		if err != nil {
			return Summary{}, err
		}
		if err := s.Apply(r, len(line)); err != nil {
			return Summary{}, err
		}
	}
	return s, nil
}

// Apply folds the next record into the summary. lineBytes is the stored size
// of the record's line. A record that is out of sequence, belongs to another
// session, or breaks the record rules is refused and leaves the summary unchanged.
func (s *Summary) Apply(r Record, lineBytes int) error {
	if r.Seq != s.LastSeq+1 {
		return integrityErr(BreakSeqGap, s.LastSeq+1, "got seq %d", r.Seq)
	}
	if r.Seq > 1 {
		if r.Session != s.ID {
			return integrityErr(BreakSessionMismatch, r.Seq, "record belongs to session %q", r.Session)
		}
		if r.Prev != s.LastHash {
			return integrityErr(BreakPrevMismatch, r.Seq, "prev %q, want %q", r.Prev, s.LastHash)
		}
	}
	if (r.Seq == 1) != (r.Type == TypeSessionStarted) {
		return fmt.Errorf("%w: seq %d is type %s; session_started is seq 1 and only seq 1", ErrInvalidRecord, r.Seq, r.Type)
	}

	if err := s.fold(r); err != nil {
		return err
	}
	s.LastSeq = r.Seq
	s.LastHash = r.Hash
	s.LastActivityAt = r.TS
	s.Counts.Records = r.Seq
	s.Counts.Bytes += int64(lineBytes)
	return nil
}

func (s *Summary) fold(r Record) error {
	switch r.Type {
	case TypeSessionStarted:
		d, err := decodeData[SessionStarted](r)
		if err != nil {
			return err
		}
		if err := d.validate(); err != nil {
			return err
		}
		*s = NewSummary()
		s.ID = r.Session
		s.CreatedAt = r.TS
		s.Source, s.RequestedBy = d.Source, d.RequestedBy
		s.Trigger, s.TriggerInstance, s.Fire = d.Trigger, d.TriggerInstance, d.Fire
		s.Title = d.Title

	case TypeMessage:
		if _, err := decodeData[Message](r); err != nil {
			return err
		}
		s.noteInput(r)
		if s.CurrentRun != nil && s.CurrentRun.FirstClaimSeq > 0 && strings.HasPrefix(r.Actor, "human:") {
			s.CurrentRun.HumanInput = true
		}
		if !slices.Contains(s.Participants, r.Actor) {
			s.Participants = append(s.Participants, r.Actor)
		}

	case TypeSignal:
		d, err := decodeData[struct {
			Object *ObjectRef `json:"object"`
		}](r)
		if err != nil {
			return err
		}
		if d.Object != nil {
			if err := d.Object.validate(); err != nil {
				return fmt.Errorf("signal: %w", err)
			}
		}
		s.noteInput(r)
		if d.Object != nil {
			s.addObjects(*d.Object)
		}

	case TypeRunQueued:
		d, err := decodeData[RunQueued](r)
		if err != nil {
			return err
		}
		if err := d.validate(); err != nil {
			return err
		}
		return s.queueRun(r, d)

	case TypeRunClaimed:
		d, err := decodeData[RunClaimed](r)
		if err != nil {
			return err
		}
		if err := d.validate(); err != nil {
			return err
		}
		if err := s.requireRun(r); err != nil {
			return err
		}
		s.CurrentRun.State = RunStateClaimed
		s.CurrentRun.Attempt = d.Attempt
		s.CurrentRun.LeaseTokenHash = d.LeaseTokenHash
		if s.CurrentRun.FirstClaimSeq == 0 {
			s.CurrentRun.FirstClaimSeq = r.Seq
		}

	case TypeRunEnded:
		d, err := decodeData[RunEnded](r)
		if err != nil {
			return err
		}
		if err := d.validate(); err != nil {
			return err
		}
		if err := s.requireRun(r); err != nil {
			return err
		}
		s.LastRun = &LastRun{ID: r.Run, Outcome: d.Outcome, Reason: d.Reason, EndedAt: r.TS, Summary: d.Summary}
		if d.WaitSeconds > 0 {
			ended, err := time.Parse(tsLayout, r.TS)
			if err != nil {
				return fmt.Errorf("%w: seq %d ts %q: %w", ErrInvalidRecord, r.Seq, r.TS, err)
			}
			s.LastRun.WakeAt = ended.Add(time.Duration(d.WaitSeconds) * time.Second).Format(tsLayout)
		}
		s.CurrentRun = nil
		if d.Outcome == OutcomeAborted {
			s.FollowUpPending = false
		}

	case TypeToolCall, TypeProposalCreated:
		f, err := ParseAgentFields(r.Type, r.Data)
		if err != nil {
			return err
		}
		if r.Type == TypeToolCall {
			s.ClusterWide = s.ClusterWide || f.ClusterWide
			for _, ns := range f.Namespaces {
				if !slices.Contains(s.Namespaces, ns) {
					s.Namespaces = append(s.Namespaces, ns)
				}
			}
			slices.Sort(s.Namespaces)
		} else {
			s.Proposals = append(s.Proposals, f.ProposalName)
			s.Counts.Proposals++
		}
		s.addObjects(f.Objects...)
	}
	return nil
}

func (s *Summary) noteInput(r Record) {
	s.LastInputSeq = r.Seq
	if s.CurrentRun != nil && s.CurrentRun.FirstClaimSeq > 0 {
		s.FollowUpPending = true
	}
}

func (s *Summary) requireRun(r Record) error {
	if s.CurrentRun == nil || s.CurrentRun.ID != r.Run {
		return fmt.Errorf("%w: seq %d %s for run %q, which is not the current run", ErrInvalidRecord, r.Seq, r.Type, r.Run)
	}
	return nil
}

func (s *Summary) queueRun(r Record, d RunQueued) error {
	if d.Attempt > 1 {
		if err := s.requireRun(r); err != nil {
			return err
		}
		s.CurrentRun.State = RunStateQueued
		s.CurrentRun.Attempt = d.Attempt
		s.CurrentRun.LeaseTokenHash = ""
		return nil
	}
	if r.Run == "" {
		return fmt.Errorf("%w: seq %d run_queued without a run id", ErrInvalidRecord, r.Seq)
	}
	if s.CurrentRun != nil {
		return fmt.Errorf("%w: seq %d queues run %q while run %q is not finished", ErrInvalidRecord, r.Seq, r.Run, s.CurrentRun.ID)
	}
	s.CurrentRun = &CurrentRun{ID: r.Run, State: RunStateQueued, Attempt: 1, QueuedBy: d.QueuedBy, QueuedAt: r.TS}
	s.FollowUpPending = false
	s.Counts.Runs++
	if d.QueuedBy == QueuedByTrigger {
		s.Counts.TriggerRunsByDay[r.TS[:len("2006-01-02")]]++
		s.pruneTriggerRunDays()
	}
	return nil
}

func (s *Summary) pruneTriggerRunDays() {
	days := s.Counts.TriggerRunsByDay
	if len(days) <= TriggerRunDays {
		return
	}
	keys := make([]string, 0, len(days))
	for d := range days {
		keys = append(keys, d)
	}
	slices.Sort(keys)
	for _, d := range keys[:len(keys)-TriggerRunDays] {
		delete(days, d)
	}
}

func (s *Summary) addObjects(objs ...ObjectRef) {
	for _, o := range objs {
		if slices.Contains(s.Objects, o) {
			continue
		}
		if len(s.Objects) >= MaxSummaryObjects {
			s.ObjectsTruncated = true
			continue
		}
		s.Objects = append(s.Objects, o)
	}
}
