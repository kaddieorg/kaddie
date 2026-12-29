package exec

import (
	"encoding/json"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
)

// Finding is proposal.Finding, whose JSON is the contract's.
type Finding = proposal.Finding

// StaticFinding is a finding of ProposalView. Edit and Document are only on
// those of a Git proposal, whose Request is always proposal.NoRequest.
type StaticFinding struct {
	Finding
	// Edit is the index in spec.git.edits, absent for a finding about the
	// whole proposal.
	Edit *int `json:"edit,omitempty"`
	// Document is the position, in the edit's content, of the document that
	// declares the object Reason is about; absent for a finding about the edit
	// itself.
	Document *int `json:"document,omitempty"`
}

// Refusal is one reason a proposal can't be acted on.
type Refusal struct {
	Reason      string `json:"reason"`
	Explanation string `json:"explanation"`
}

// Stable refusal reasons beyond proposal.CanAct's own.
const (
	ReasonNeedsConfirmation = "NeedsConfirmation"
	ReasonGitProposal       = "GitProposal"
	ReasonUnresolvable      = "Unresolvable"
)

const (
	reasonNotPreviewed = "NotPreviewed"
	reasonApplied      = "Applied"
	reasonNotServedYet = "NotServedYet"
)

// FieldChange is one leaf field a request changes. Before is absent for an
// added field, After for a removed one. Admission marks a change a mutating
// admission webhook (or defaulting) made on top of the request's own.
type FieldChange struct {
	Path      string          `json:"path"`
	Before    json.RawMessage `json:"before,omitempty"`
	After     json.RawMessage `json:"after,omitempty"`
	Admission bool            `json:"admission"`

	namedPath string
}

// DryRun is the outcome of one server-side dry run.
type DryRun struct {
	OK        bool   `json:"ok"`
	Status    int    `json:"status,omitempty"`
	Reason    string `json:"reason,omitempty"`
	Message   string `json:"message,omitempty"`
	Forbidden bool   `json:"forbidden,omitempty"`
}

// RequestPreview is what the preview says about one request. Resolved is
// meaningful only once CanAct passed.
type RequestPreview struct {
	Index        int           `json:"index"`
	Resolved     bool          `json:"resolved"`
	Namespaced   *bool         `json:"namespaced,omitempty"`
	DryRun       DryRun        `json:"dryRun"`
	Diff         []FieldChange `json:"diff"`
	Findings     []Finding     `json:"findings"`
	LikelyToFail bool          `json:"likelyToFail"`
	// Role is the ClusterRole kaddie-agent-read as the dry run leaves it,
	// without managedFields, for a request that patches it: the resulting
	// role a reviewer of a read proposal sees in full (ui §6.7, UT12).
	Role json.RawMessage `json:"role,omitempty"`
	// ValuesWithheld, set for a request to a Secret, says why Diff names
	// fields but holds no values: kaddie-ui never reads a Secret, nor keeps
	// one from a dry-run answer.
	ValuesWithheld string `json:"valuesWithheld,omitempty"`
}

// Preview is the answer to POST /api/proposals/{name}/preview.
type Preview struct {
	Name            string           `json:"name"`
	UID             string           `json:"uid"`
	ResourceVersion string           `json:"resourceVersion"`
	CanAct          []Refusal        `json:"canAct"`
	Static          []Finding        `json:"static"`
	Requests        []RequestPreview `json:"requests"`
	HighRisk        bool             `json:"highRisk"`
	Reasons         []Finding        `json:"reasons"`
	PreviewHash     string           `json:"previewHash"`
}

// ProposalView is a proposal as the viewer reads it, with kaddie-ui's static
// evaluation of it computed for this response and stored nowhere (ui §5.6).
// Static is EvaluateStatic's findings, then those of a Git proposal's edits;
// RenderFailed is true for a Git proposal whose render failed
// (status.render.phase Failed). HighRisk is either one: a static finding or a
// failed render.
type ProposalView struct {
	Proposal     *v1alpha1.SREProposal `json:"proposal"`
	Static       []StaticFinding       `json:"static"`
	RenderFailed bool                  `json:"renderFailed"`
	HighRisk     bool                  `json:"highRisk"`
	// ReadType is the type a read proposal asks the agent to read (base
	// §5.4.3), from proposal.ReadProposalType; absent for any other
	// proposal.
	ReadType *proposal.ReadType `json:"readType,omitempty"`
}

// ProposalListResponse is the answer to GET /api/proposals: one page, in the
// API server's order. Continue is the opaque token of the next page, absent
// on the last.
type ProposalListResponse struct {
	Items    []ProposalView `json:"items"`
	Continue string         `json:"continue,omitempty"`
}

// ExecuteRequest is the body of POST .../execute.
type ExecuteRequest struct {
	UID             string `json:"uid"`
	ResourceVersion string `json:"resourceVersion"`
	PreviewHash     string `json:"previewHash"`
	ConfirmHighRisk bool   `json:"confirmHighRisk"`
}

// RequestResult is one request's outcome, as recorded in status.execution.
type RequestResult struct {
	Index   int    `json:"index"`
	Outcome string `json:"outcome"`
	Message string `json:"message,omitempty"`
}

// Results of execute.
const (
	ResultExecuted  = "Executed"
	ResultChanged   = "Changed"
	ResultRefused   = "Refused"
	ResultDismissed = "Dismissed"
	ResultPaused    = "Paused"
	ResultStopped   = "Stopped"
)

// ExecuteResponse is a union on Result. Paused means the run stopped before
// request StoppedBefore, for StopReason, and the proposal is still open.
// StatusRecorded is false only when the writes ran but status.execution could
// not be recorded; StatusError then says why, and an operator must record the
// outcome by hand.
type ExecuteResponse struct {
	Result         string          `json:"result"`
	Phase          string          `json:"phase,omitempty"`
	Results        []RequestResult `json:"results,omitempty"`
	StatusRecorded *bool           `json:"statusRecorded,omitempty"`
	StatusError    string          `json:"statusError,omitempty"`
	Preview        *Preview        `json:"preview,omitempty"`
	Refusals       []Refusal       `json:"refusals,omitempty"`
	StoppedBefore  *int            `json:"stoppedBefore,omitempty"`
	StopReason     string          `json:"stopReason,omitempty"`
}

// DismissRequest is the body of POST .../dismiss.
type DismissRequest struct {
	UID string `json:"uid"`
}

// DismissResponse is Dismissed, Stopped (some requests had been applied, and
// stay applied) or Refused.
type DismissResponse struct {
	Result   string    `json:"result"`
	Refusals []Refusal `json:"refusals,omitempty"`
}

func refusalsOf(rs []proposal.Refusal) []Refusal {
	out := make([]Refusal, 0, len(rs))
	for _, r := range rs {
		out = append(out, Refusal{Reason: string(r.Reason), Explanation: r.Explanation})
	}
	return out
}

func gitRefusal() Refusal {
	return Refusal{Reason: ReasonGitProposal, Explanation: "Git proposals are not executed here. Their only actions are ReadyForPR and Dismiss, recorded on status.approval."}
}

const (
	outcomeSucceeded = "Succeeded"
	outcomeFailed    = "Failed"
	outcomeSkipped   = "Skipped"
)
