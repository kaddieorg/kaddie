package session

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strings"
)

type Source string

const (
	SourceHuman   Source = "Human"
	SourceTrigger Source = "Trigger"
)

func (s Source) Valid() bool { return s == SourceHuman || s == SourceTrigger }

type QueuedBy string

const (
	QueuedByHuman   QueuedBy = "Human"
	QueuedByTrigger QueuedBy = "Trigger"
)

func (q QueuedBy) Valid() bool { return q == QueuedByHuman || q == QueuedByTrigger }

type RunState string

const (
	RunStateQueued    RunState = "Queued"
	RunStateClaimed   RunState = "Claimed"
	RunStateRunning   RunState = "Running"
	RunStateCompleted RunState = "Completed"
	RunStateFailed    RunState = "Failed"
	RunStateAborted   RunState = "Aborted"
)

func (s RunState) Valid() bool {
	switch s {
	case RunStateQueued, RunStateClaimed, RunStateRunning, RunStateCompleted, RunStateFailed, RunStateAborted:
		return true
	}
	return false
}

func (s RunState) Terminal() bool {
	return s == RunStateCompleted || s == RunStateFailed || s == RunStateAborted
}

type Outcome string

const (
	OutcomeCompleted Outcome = "Completed"
	OutcomeFailed    Outcome = "Failed"
	OutcomeAborted   Outcome = "Aborted"
)

func (o Outcome) Valid() bool {
	return o == OutcomeCompleted || o == OutcomeFailed || o == OutcomeAborted
}

type Integrity string

const (
	IntegrityOk     Integrity = "Ok"
	IntegrityFailed Integrity = "IntegrityFailed"
)

func (i Integrity) Valid() bool { return i == IntegrityOk || i == IntegrityFailed }

var reasonPattern = regexp.MustCompile(`^[A-Za-z]{1,64}$`)

// ValidReason reports whether reason is a run reason code (Session Store §5.2).
func ValidReason(reason string) bool { return reasonPattern.MatchString(reason) }

// Reason codes kaddie-sessions owns.
const (
	ReasonStart       = "Start"
	ReasonMessage     = "Message"
	ReasonSignal      = "Signal"
	ReasonFollowUp    = "FollowUp"
	ReasonLeaseLost   = "LeaseLost"
	ReasonResumeLimit = "ResumeLimit"
	ReasonHalted      = "Halted"
	ReasonImported    = "Imported"
	// ReasonWaiting ends a run that asked to be woken later; ReasonWake queues
	// the run that follows.
	ReasonWaiting = "Waiting"
	ReasonWake    = "Wake"
)

// MaxWaitSeconds is the longest wait a run_ended record may carry.
const MaxWaitSeconds = 24 * 60 * 60

const maxRunSummaryRunes = 2000

// ObjectRef names a cluster object. Only references are stored, never bodies.
type ObjectRef struct {
	APIGroup  string `json:"apiGroup"`
	Kind      string `json:"kind"`
	Namespace string `json:"namespace"`
	Name      string `json:"name"`
}

func (o ObjectRef) validate() error {
	if o.Kind == "" || o.Name == "" {
		return fmt.Errorf("%w: object reference needs a kind and a name", ErrInvalidRecord)
	}
	return nil
}

// String renders kind/namespace/name, leaving out an empty namespace.
func (o ObjectRef) String() string {
	if o.Namespace == "" {
		return o.Kind + "/" + o.Name
	}
	return o.Kind + "/" + o.Namespace + "/" + o.Name
}

type SessionStarted struct {
	Source          Source `json:"source"`
	RequestedBy     string `json:"requestedBy"`
	Trigger         string `json:"trigger,omitempty"`
	TriggerInstance string `json:"triggerInstance,omitempty"`
	Fire            int    `json:"fire,omitempty"`
	Title           string `json:"title"`
}

type Message struct {
	Text            string `json:"text"`
	ClientRequestID string `json:"clientRequestId,omitempty"`
}

type RunQueued struct {
	Attempt         int      `json:"attempt"`
	QueuedBy        QueuedBy `json:"queuedBy"`
	Reason          string   `json:"reason"`
	InputThroughSeq uint64   `json:"inputThroughSeq"`
}

type RunClaimed struct {
	Attempt        int    `json:"attempt"`
	LeaseSeconds   int    `json:"leaseSeconds"`
	LeaseTokenHash string `json:"leaseTokenHash"`
}

type RunEnded struct {
	Outcome Outcome `json:"outcome"`
	Reason  string  `json:"reason"`
	Attempt int     `json:"attempt"`
	Summary string  `json:"summary"`
	// WaitSeconds is how long after this record the session runs again when
	// nothing else starts a run first. 0 means it does not wait.
	WaitSeconds int `json:"waitSeconds,omitempty"`
}

// MessageTitle is the first 120 runes of the first message.
func MessageTitle(text string) string {
	i := 0
	for n := range text {
		if i == 120 {
			return text[:n]
		}
		i++
	}
	return text
}

// TriggerTitle is "<trigger>: <kind>/<namespace>/<name>" for the signal's
// object, with the namespace left out when empty and just the trigger name when
// the signal names no object.
func TriggerTitle(trigger string, object *ObjectRef) string {
	if object == nil {
		return trigger
	}
	return trigger + ": " + object.String()
}

func decodeData[T any](r Record) (T, error) {
	var v T
	if err := json.Unmarshal(r.Data, &v); err != nil {
		return v, fmt.Errorf("%w: seq %d %s: %w", ErrInvalidRecord, r.Seq, r.Type, err)
	}
	return v, nil
}

func (s SessionStarted) validate() error {
	switch {
	case !s.Source.Valid():
		return fmt.Errorf("%w: session_started source %q", ErrInvalidRecord, s.Source)
	case s.RequestedBy == "":
		return fmt.Errorf("%w: session_started needs requestedBy", ErrInvalidRecord)
	}
	return nil
}

func (q RunQueued) validate() error {
	switch {
	case q.Attempt < 1:
		return fmt.Errorf("%w: run_queued attempt %d", ErrInvalidRecord, q.Attempt)
	case !q.QueuedBy.Valid():
		return fmt.Errorf("%w: run_queued queuedBy %q", ErrInvalidRecord, q.QueuedBy)
	case !ValidReason(q.Reason):
		return fmt.Errorf("%w: run_queued reason %q", ErrInvalidRecord, q.Reason)
	}
	return nil
}

func (c RunClaimed) validate() error {
	if c.Attempt < 1 {
		return fmt.Errorf("%w: run_claimed attempt %d", ErrInvalidRecord, c.Attempt)
	}
	return nil
}

func (e RunEnded) validate() error {
	switch {
	case !e.Outcome.Valid():
		return fmt.Errorf("%w: run_ended outcome %q", ErrInvalidRecord, e.Outcome)
	case !ValidReason(e.Reason):
		return fmt.Errorf("%w: run_ended reason %q", ErrInvalidRecord, e.Reason)
	case e.Attempt < 1:
		return fmt.Errorf("%w: run_ended attempt %d", ErrInvalidRecord, e.Attempt)
	case len([]rune(e.Summary)) > maxRunSummaryRunes:
		return fmt.Errorf("%w: run_ended summary over %d characters", ErrInvalidRecord, maxRunSummaryRunes)
	case e.WaitSeconds < 0 || e.WaitSeconds > MaxWaitSeconds:
		return fmt.Errorf("%w: run_ended waitSeconds %d is not from 0 to %d", ErrInvalidRecord, e.WaitSeconds, MaxWaitSeconds)
	case e.WaitSeconds > 0 && e.Outcome != OutcomeCompleted:
		return fmt.Errorf("%w: run_ended waits with outcome %s", ErrInvalidRecord, e.Outcome)
	}
	return nil
}

// AgentFields holds the only agent-record fields kaddie-sessions reads.
type AgentFields struct {
	Namespaces   []string
	ClusterWide  bool
	Objects      []ObjectRef
	ProposalName string
}

// ParseAgentFields extracts the fields the summary needs from a tool_call or
// proposal_created record; other types yield zero fields. A malformed value is
// ErrInvalidRecord.
func ParseAgentFields(typ string, data json.RawMessage) (AgentFields, error) {
	switch typ {
	case TypeToolCall:
		var d struct {
			Namespaces  []string    `json:"namespaces"`
			ClusterWide bool        `json:"clusterWide"`
			Objects     []ObjectRef `json:"objects"`
		}
		if err := json.Unmarshal(data, &d); err != nil {
			return AgentFields{}, fmt.Errorf("%w: tool_call: %w", ErrInvalidRecord, err)
		}
		for _, ns := range d.Namespaces {
			if strings.TrimSpace(ns) == "" {
				return AgentFields{}, fmt.Errorf("%w: tool_call: empty namespace", ErrInvalidRecord)
			}
		}
		if err := validateObjects(d.Objects); err != nil {
			return AgentFields{}, fmt.Errorf("tool_call: %w", err)
		}
		return AgentFields{Namespaces: d.Namespaces, ClusterWide: d.ClusterWide, Objects: d.Objects}, nil
	case TypeProposalCreated:
		var top struct {
			Name     string      `json:"name"`
			Evidence []ObjectRef `json:"evidence"`
		}
		if err := json.Unmarshal(data, &top); err != nil {
			return AgentFields{}, fmt.Errorf("%w: proposal_created: %w", ErrInvalidRecord, err)
		}
		if top.Name == "" {
			return AgentFields{}, fmt.Errorf("%w: proposal_created needs a name", ErrInvalidRecord)
		}
		if err := validateObjects(top.Evidence); err != nil {
			return AgentFields{}, fmt.Errorf("proposal_created: %w", err)
		}
		return AgentFields{ProposalName: top.Name, Objects: top.Evidence}, nil
	}
	return AgentFields{}, nil
}

func validateObjects(objs []ObjectRef) error {
	for _, o := range objs {
		if err := o.validate(); err != nil {
			return err
		}
	}
	return nil
}
