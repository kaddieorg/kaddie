package agent

import (
	"encoding/json"
	"slices"
	"sort"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/session"
)

const (
	maxInputsKept  = 1000
	maxEarlierKept = 2000
)

type Input struct {
	Seq   uint64
	TS    string
	Actor string
	Type  string
	Data  json.RawMessage
}

type CallExchange struct {
	ID        string
	Name      string
	Arguments json.RawMessage

	Call      *session.ToolCallData
	CallSeq   uint64
	Result    *session.ToolResultData
	ResultSeq uint64
	Cleared   bool
}

type Turn struct {
	Seq          uint64
	Text         string
	WrapUp       bool
	InputTokens  int64
	OutputTokens int64
	Calls        []CallExchange
}

type Created struct {
	Seq uint64
	TS  string
	Run string
	session.ProposalCreatedData
}

type CaseFile struct {
	Seq      uint64
	Version  int
	Document json.RawMessage
}

type Summary struct {
	Seq      uint64
	From, To uint64
	Text     string
}

type Counters struct {
	Turns         int
	ToolCalls     int
	InputTokens   int64
	Proposals     int
	ReadProposals int
	Compactions   int
}

// Waited is a run that ended with a wait.
type Waited struct {
	From    time.Time // when the run ended
	Seconds int
}

// State is a run's state: a fold of the session's records by Apply. Slices are
// shared by value copies, so a caller passes a State to Apply and uses only the
// result.
type State struct {
	Session string
	Run     string
	Attempt int

	Started     *session.SessionStarted
	Inputs      []Input
	Namespaces  []string
	ClusterWide bool
	Created     []Created
	CaseFile    *CaseFile
	Earlier     []session.Record

	// LastWait is set while the session's last ended run is one that waited.
	LastWait *Waited
	// WaitsInARow counts the runs that waited since the newest message or
	// signal.
	WaitsInARow int
	// Woken says a wait of the session queued this run, at QueuedAt.
	Woken    bool
	QueuedAt time.Time

	Turns     []Turn
	Summary   *Summary
	Counters  Counters
	BudgetHit *session.BudgetHitData
	Assembled *session.ContextAssembledData
	// Loaded is the run's active set: the deferred tools search_tools loaded,
	// in load order (kaddie-tools tab §9.5). Compaction never removes one; a
	// resumed attempt's context_assembled restates it without the tools its
	// catalog no longer has.
	Loaded  []string
	Ended   bool
	LastSeq uint64

	runningBefore time.Duration
	attemptStart  time.Time
	attemptLast   time.Time

	lastTurnTokens int64
	bytesSince     int
	// loadedCounted is how many of Loaded lastTurnTokens counts.
	loadedCounted int
}

func NewState(sessionID, runID string) State { return State{Session: sessionID, Run: runID} }

var tailTypes = []string{
	session.TypeLLMTurn, session.TypeToolCall, session.TypeToolResult,
	session.TypeProposalCreated, session.TypeProposalUpdate, session.TypeBudgetHit, session.TypeRunEnded,
}

const (
	ToolPropose    = "propose"
	ToolProposeGit = "propose_git"
)

func proposalTool(name string) bool { return name == ToolPropose || name == ToolProposeGit }

// readProposalCall reports whether a call asks for a proposal that
// isReadProposal counts as a read proposal.
func readProposalCall(name string, args json.RawMessage) bool {
	var asked v1alpha1.APIProposal
	return name == ToolPropose && json.Unmarshal(args, &asked) == nil && len(proposal.ReadRequestTypes(asked.Requests)) > 0
}

func isReadProposal(spec json.RawMessage) bool {
	var s v1alpha1.SREProposalSpec
	return json.Unmarshal(spec, &s) == nil && s.Type == v1alpha1.ProposalTypeAPI && s.API != nil && len(proposal.ReadRequestTypes(s.API.Requests)) > 0
}

// Apply folds one record into the state. A record whose data doesn't parse is
// skipped: records are written by this agent or by kaddie-sessions, and a
// reducer that refused one could not rebuild a run.
func Apply(st State, rec session.Record) State {
	st.LastSeq = rec.Seq
	mine := rec.Run == st.Run && rec.Run != ""
	ts, _ := time.Parse(time.RFC3339Nano, rec.TS)

	switch rec.Type {
	case session.TypeSessionStarted:
		if d, ok := decode[session.SessionStarted](rec); ok {
			st.Started = &d
		}
		return st
	case session.TypeMessage, session.TypeSignal:
		st.Inputs = append(st.Inputs, Input{Seq: rec.Seq, TS: rec.TS, Actor: rec.Actor, Type: rec.Type, Data: rec.Data})
		if len(st.Inputs) > maxInputsKept {
			st.Inputs = slices.Clone(st.Inputs[len(st.Inputs)-maxInputsKept:])
		}
		st.WaitsInARow = 0
		return st
	case session.TypeCaseFile:
		if d, ok := decode[session.CaseFileData](rec); ok {
			st.CaseFile = &CaseFile{Seq: rec.Seq, Version: d.Version, Document: d.Document}
		}
		return st
	case session.TypeProposalCreated:
		d, ok := decode[session.ProposalCreatedData](rec)
		if !ok {
			return st
		}
		st.Created = append(st.Created, Created{Seq: rec.Seq, TS: rec.TS, Run: rec.Run, ProposalCreatedData: d})
		if mine {
			if isReadProposal(d.Spec) {
				st.Counters.ReadProposals++
			} else {
				st.Counters.Proposals++
			}
		}
	case session.TypeToolCall:
		if d, ok := decode[session.ToolCallData](rec); ok {
			st = applyAttribution(st, d)
			if mine {
				st.Counters.ToolCalls++
				if ex := st.exchange(d.CallID); ex != nil {
					ex.Call, ex.CallSeq = &d, rec.Seq
				}
			}
		}
	case session.TypeRunEnded:
		st.LastWait = nil
		if d, ok := decode[session.RunEnded](rec); ok && d.WaitSeconds > 0 {
			st.LastWait = &Waited{From: ts, Seconds: d.WaitSeconds}
			st.WaitsInARow++
		}
	}

	if !mine {
		if rec.Run != "" && slices.Contains(tailTypes, rec.Type) {
			st.Earlier = append(st.Earlier, rec)
			if len(st.Earlier) > maxEarlierKept {
				st.Earlier = slices.Clone(st.Earlier[len(st.Earlier)-maxEarlierKept:])
			}
		}
		return st
	}

	if rec.Actor == Actor && !ts.IsZero() && ts.After(st.attemptLast) {
		st.attemptLast = ts
	}
	switch rec.Type {
	case session.TypeRunQueued:
		if d, ok := decode[session.RunQueued](rec); ok && d.Attempt == 1 {
			st.Woken, st.QueuedAt = d.Reason == session.ReasonWake, ts
		}
	case session.TypeRunClaimed:
		if d, ok := decode[session.RunClaimed](rec); ok && !ts.IsZero() {
			if !st.attemptStart.IsZero() {
				st.runningBefore += max(0, st.attemptLast.Sub(st.attemptStart))
			}
			st.Attempt = d.Attempt
			st.attemptStart, st.attemptLast = ts, ts
		}
	case session.TypeRunEnded:
		st.Ended = true
	case session.TypeLLMTurn:
		if d, ok := decode[session.LLMTurn](rec); ok {
			t := Turn{Seq: rec.Seq, Text: d.AssistantText, WrapUp: d.WrapUp, InputTokens: d.InputTokens, OutputTokens: d.OutputTokens}
			for _, c := range d.ToolCalls {
				t.Calls = append(t.Calls, CallExchange{ID: c.ID, Name: c.Name, Arguments: c.Arguments})
			}
			st.Turns = append(st.Turns, t)
			st.Counters.Turns++
			st.Counters.InputTokens += d.InputTokens
			st.lastTurnTokens = d.InputTokens + d.OutputTokens
			st.bytesSince, st.loadedCounted = 0, len(st.Loaded)
		}
	case session.TypeToolResult:
		if d, ok := decode[session.ToolResultData](rec); ok {
			if ex := st.exchange(d.CallID); ex != nil {
				ex.Result, ex.ResultSeq = &d, rec.Seq
			}
			for _, name := range d.Loaded {
				if !slices.Contains(st.Loaded, name) {
					st.Loaded = append(slices.Clip(st.Loaded), name)
				}
			}
			st.bytesSince += len(rec.Data)
		}
	case session.TypeBudgetHit:
		if d, ok := decode[session.BudgetHitData](rec); ok {
			st.BudgetHit = &d
		}
	case session.TypeContextAssembled:
		if d, ok := decode[session.ContextAssembledData](rec); ok {
			st.Assembled = &d
			if d.LoadedTools != nil {
				st.Loaded = slices.Clone(d.LoadedTools)
			}
		}
	case session.TypeCompaction:
		if d, ok := decode[session.CompactionData](rec); ok {
			st.Counters.InputTokens += d.InputTokens
			st.lastTurnTokens, st.bytesSince, st.loadedCounted = d.TokensAfter, 0, len(st.Loaded)
			switch d.Kind {
			case session.CompactionSummarized:
				st.Counters.Compactions++
				if d.CoversSeq != nil {
					st.Summary = &Summary{Seq: rec.Seq, From: d.CoversSeq[0], To: d.CoversSeq[1], Text: d.Summary}
				}
			case session.CompactionCleared:
				for _, seq := range d.ClearedToolResults {
					if ex := st.resultExchange(seq); ex != nil {
						ex.Cleared = true
					}
				}
			}
		}
	}
	if rec.Type == session.TypeToolCall {
		st.bytesSince += len(rec.Data)
	}
	return st
}

func (s *State) exchange(callID string) *CallExchange {
	for i := len(s.Turns) - 1; i >= 0; i-- {
		for j := range s.Turns[i].Calls {
			if s.Turns[i].Calls[j].ID == callID {
				return &s.Turns[i].Calls[j]
			}
		}
	}
	return nil
}

func (s *State) resultExchange(seq uint64) *CallExchange {
	for i := len(s.Turns) - 1; i >= 0; i-- {
		for j := range s.Turns[i].Calls {
			if c := &s.Turns[i].Calls[j]; c.Result != nil && c.ResultSeq == seq {
				return c
			}
		}
	}
	return nil
}

func applyAttribution(st State, d session.ToolCallData) State {
	for _, ns := range d.Namespaces {
		i := sort.SearchStrings(st.Namespaces, ns)
		if i == len(st.Namespaces) || st.Namespaces[i] != ns {
			st.Namespaces = slices.Insert(st.Namespaces, i, ns)
		}
	}
	st.ClusterWide = st.ClusterWide || d.ClusterWide
	return st
}

func decode[T any](rec session.Record) (T, bool) {
	var v T
	err := json.Unmarshal(rec.Data, &v)
	return v, err == nil
}

// Elapsed is the time the run has spent Running (harness §4.7.3): every
// earlier attempt from its claim to its last agent record, and the current
// attempt from its claim to now. The gap between a lost lease and the next
// claim is in neither.
func (s State) Elapsed(now time.Time) time.Duration {
	d := s.runningBefore
	if !s.attemptStart.IsZero() {
		d += max(0, now.Sub(s.attemptStart))
	}
	return d
}
