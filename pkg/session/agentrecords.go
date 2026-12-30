package session

import "encoding/json"

// Agent record types (harness Appendix A). kaddie-sessions stores them as
// received and parses only the summary fields of ParseAgentFields; kaddie-agent
// writes them and rebuilds a run from them; kaddie-ui reads them.
const (
	TypeLLMTurn          = "llm_turn"
	TypeToolResult       = "tool_result"
	TypeProposalUpdate   = "proposal_update"
	TypeBudgetHit        = "budget_hit"
	TypeContextAssembled = "context_assembled"
	TypeCompaction       = "compaction"
	TypeCaseFile         = "case_file"
	TypeRunResumed       = "run_resumed"
)

// ToolCallRef is one tool call the model made in an llm_turn. ID pairs it with
// its tool_call and tool_result records.
type ToolCallRef struct {
	ID        string          `json:"id"`
	Name      string          `json:"name"`
	Arguments json.RawMessage `json:"arguments"`
}

// LLMTurn is one LLM call of a run. AssistantText and ToolCalls are
// LLM-authored and untrusted. Name is the wire name the model used.
type LLMTurn struct {
	Model         string        `json:"model"`
	PromptVersion string        `json:"promptVersion"`
	PromptHash    string        `json:"promptHash"`
	InputTokens   int64         `json:"inputTokens"`
	OutputTokens  int64         `json:"outputTokens"`
	AssistantText string        `json:"assistantText"`
	ToolCalls     []ToolCallRef `json:"toolCalls"`
	// WrapUp marks the final call a spent budget allows (harness §4.3).
	WrapUp bool `json:"wrapUp,omitempty"`
}

// ToolCallData is a tool_call record. Tool is the display name
// (<source>.<tool> for external tools); the attribution fields come from
// kaddie-tools and feed the session summary (harness §4.5).
type ToolCallData struct {
	CallID      string          `json:"callId"`
	Tool        string          `json:"tool"`
	Source      string          `json:"source,omitempty"`
	Arguments   json.RawMessage `json:"arguments"`
	Namespaces  []string        `json:"namespaces"`
	ClusterWide bool            `json:"clusterWide"`
	Objects     []ObjectRef     `json:"objects"`
}

const (
	ToolOutcomeOk          = "Ok"
	ToolOutcomeError       = "Error"
	ToolOutcomeRefused     = "Refused"
	ToolOutcomeInterrupted = "Interrupted"
)

// ToolResultData is a tool_result record: Content as kaddie-tools returned it
// (at most maxResultBytes, already redacted for cluster reads), or Error.
// Loaded is the wire names of the deferred tools a search_tools call added to
// the run's active set (kaddie-tools tab §9.5). WaitSeconds is set by an
// accepted wait call: the run ends after its turn and the session is woken
// that much later.
type ToolResultData struct {
	CallID       string   `json:"callId"`
	Tool         string   `json:"tool"`
	Outcome      string   `json:"outcome"`
	Bytes        int      `json:"bytes"`
	Content      string   `json:"content,omitempty"`
	Error        string   `json:"error,omitempty"`
	Truncated    bool     `json:"truncated,omitempty"`
	OmittedBytes int      `json:"omittedBytes,omitempty"`
	Loaded       []string `json:"loaded,omitempty"`
	WaitSeconds  int      `json:"waitSeconds,omitempty"`
}

// ProposalCreatedData is the session's lasting copy of a proposal it drafted
// (harness §4.4): the spec as submitted, with the name and UID the API server
// returned. Spec is the SREProposal spec as JSON.
type ProposalCreatedData struct {
	Name     string          `json:"name"`
	UID      string          `json:"uid"`
	Spec     json.RawMessage `json:"spec"`
	Evidence []ObjectRef     `json:"evidence"`
}

// ProposalUpdateData is what get_proposal returned, as observed. Informational.
type ProposalUpdateData struct {
	Name     string          `json:"name"`
	Observed json.RawMessage `json:"observed"`
}

type BudgetHitData struct {
	Budget string `json:"budget"`
	Limit  int64  `json:"limit"`
}

// ContextAssembledData records what a run sent the model (harness §4.6.5).
// LoadedTools is the run's active set of deferred tools at assembly, in load
// order (kaddie-tools tab §9.5); a record written before it existed has nil.
type ContextAssembledData struct {
	PromptVersion   string   `json:"promptVersion"`
	PromptHash      string   `json:"promptHash"`
	HeaderHash      string   `json:"headerHash"`
	CaseFileVersion int      `json:"caseFileVersion"`
	TailFromSeq     uint64   `json:"tailFromSeq"`
	TailToSeq       uint64   `json:"tailToSeq"`
	TokenEstimate   int64    `json:"tokenEstimate"`
	LoadedTools     []string `json:"loadedTools"`
}

const (
	CompactionCleared    = "Cleared"
	CompactionSummarized = "Summarized"
)

// CompactionData records one clearing or summarization (harness §4.6.2).
// Cleared names the tool_result seqs it replaced with placeholders;
// Summarized names the seq range the summary replaces and carries the call's
// usage and the LLM-authored summary.
type CompactionData struct {
	Kind               string     `json:"kind"`
	CoversSeq          *[2]uint64 `json:"coversSeq,omitempty"`
	ClearedToolResults []uint64   `json:"clearedToolResults,omitempty"`
	TokensBefore       int64      `json:"tokensBefore"`
	TokensAfter        int64      `json:"tokensAfter"`
	InputTokens        int64      `json:"inputTokens,omitempty"`
	OutputTokens       int64      `json:"outputTokens,omitempty"`
	Summary            string     `json:"summary,omitempty"`
	PromptVersion      string     `json:"promptVersion"`
}

// CaseFileData is the agent's structured note for the session (harness
// §4.6.3), stored whole; the latest record wins. Version is set by the
// harness.
type CaseFileData struct {
	Version  int             `json:"version"`
	Document json.RawMessage `json:"document"`
}

// RunResumedData records what a resumed attempt did (harness §4.7.2).
type RunResumedData struct {
	Attempt              int      `json:"attempt"`
	Reason               string   `json:"reason"`
	ResumedFromSeq       uint64   `json:"resumedFromSeq"`
	ReconciledProposals  []string `json:"reconciledProposals"`
	ReexecutedToolCalls  []string `json:"reexecutedToolCalls"`
	InterruptedToolCalls []string `json:"interruptedToolCalls"`
}
