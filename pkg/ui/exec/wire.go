package exec

import (
	"encoding/json"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
)

// Finding is proposal.Finding, whose JSON is the contract's.
type Finding = proposal.Finding

// StaticFinding is a finding of a proposal. For a Git proposal, one about an
// edit has Edit, and one about a rendered request has Request, the index in
// status.render.requests; never both.
type StaticFinding struct {
	Finding
	// Edit is the index in spec.git.edits.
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

// Refusal reasons of approve, and of dismiss for a Git proposal.
const (
	ReasonNotGit = "NotGit"
	// ReasonNotPermitted: the viewer may not update sreproposals/status.
	ReasonNotPermitted = "NotPermitted"
	// ReasonAlreadyApproved: ReadyForPR is recorded.
	ReasonAlreadyApproved   = "AlreadyApproved"
	ReasonPullRequestExists = "PullRequestExists"
	// ReasonNotRendered: kaddie-git-adapter has recorded no render yet.
	ReasonNotRendered  = "NotRendered"
	ReasonRenderFailed = "RenderFailed"
	// ReasonNeedsUnrenderableConfirmation: a deploy path is Unrenderable.
	ReasonNeedsUnrenderableConfirmation = "NeedsUnrenderableConfirmation"
	// ReasonNeedsLiveConfirmation: a rendered request differs from the live
	// object in a way LiveComparison.Differs reports.
	ReasonNeedsLiveConfirmation = "NeedsLiveConfirmation"
	// ReasonRenderChanged and ReasonProposalChanged come with ResultChanged.
	ReasonRenderChanged   = "RenderChanged"
	ReasonProposalChanged = "ProposalChanged"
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

// Preview is the answer to POST /api/proposals/{name}/preview. CanAct is why
// the proposal's own action is refused: Execute for an Api proposal, ReadyForPR
// for a Git one, which has Git and no Requests.
type Preview struct {
	Name            string           `json:"name"`
	UID             string           `json:"uid"`
	ResourceVersion string           `json:"resourceVersion"`
	CanAct          []Refusal        `json:"canAct"`
	Static          []StaticFinding  `json:"static"`
	Requests        []RequestPreview `json:"requests"`
	HighRisk        bool             `json:"highRisk"`
	Reasons         []StaticFinding  `json:"reasons"`
	PreviewHash     string           `json:"previewHash"`
	Git             *GitPreview      `json:"git,omitempty"`
}

// GitPreview is what the preview of a Git proposal has beyond its findings.
// It comes from status.render and the viewer's reads: nothing built from a
// rendered request is sent, not even a dry run (GitOps §8.4).
type GitPreview struct {
	// Render is status.render as evaluated, absent before the first attempt.
	Render *v1alpha1.RenderStatus `json:"render,omitempty"`
	// Requests has one entry for each of Render.Requests.
	Requests []RenderedPreview `json:"requests"`
	// LiveDiffers is how many of Requests have a live-vs-git warning.
	LiveDiffers int `json:"liveDiffers"`
	// CanDismiss is why Dismiss is refused.
	CanDismiss []Refusal `json:"canDismiss"`
}

// RenderedPreview is what the preview says about one rendered request. For a
// patch compared with its live object, Diff has the fields that change, and a
// path names a list entry by its merge key or name: containers[api].image. An
// entry without one goes by its position, or its list is one change. A default
// that the API server sets again is not a change. For any other request, and
// for a patch that changes too many fields, Diff has the fields the request
// itself sets or removes, a list being one change. Before is absent when
// Live.State is NotCompared or the live object has no such field.
type RenderedPreview struct {
	Index          int            `json:"index"`
	Diff           []FieldChange  `json:"diff"`
	Findings       []Finding      `json:"findings"`
	Live           LiveComparison `json:"live"`
	ValuesWithheld string         `json:"valuesWithheld,omitempty"`

	// ofRequest: Diff has the fields of the request, not what changes in the
	// live object.
	ofRequest bool
}

// LiveState is whether the live object is what git expects.
type LiveState string

const (
	// LiveAsExpected: a create's object doesn't exist, or another verb's does.
	LiveAsExpected    LiveState = "AsExpected"
	LiveAlreadyExists LiveState = "AlreadyExists"
	LiveMissing       LiveState = "Missing"
	LiveNotCompared   LiveState = "NotCompared"
)

// Reasons of LiveNotCompared.
const (
	NotComparedForbidden = "Forbidden"
	// NotComparedSecret: kaddie-ui never reads Secrets.
	NotComparedSecret = "Secret"
	// NotComparedUnnamed: the API server will choose the object's name.
	NotComparedUnnamed    = "Unnamed"
	NotComparedInvalid    = "InvalidRequest"
	NotComparedReadFailed = "ReadFailed"
)

// LiveComparison compares one rendered request with the live object, as the
// viewer reads it (ui §6.3 item 7).
type LiveComparison struct {
	State  LiveState `json:"state"`
	Reason string    `json:"reason,omitempty"`
	// NoEffect: the live object already is what the patch would make it.
	NoEffect bool `json:"noEffect"`
	// LiveOnly are the entries that a list the patch sets lacks, the live list
	// has and a sync is expected to remove.
	LiveOnly []LiveOnlyEntry `json:"liveOnly"`
}

// Differs reports whether the comparison is a live-vs-git warning.
func (c LiveComparison) Differs() bool {
	return c.State == LiveAlreadyExists || c.State == LiveMissing || c.NoEffect || len(c.LiveOnly) > 0
}

// ListEntry names an entry of a list by its merge key, its name or its value.
type ListEntry struct {
	List string `json:"list"`
	Name string `json:"name"`
}

// LiveOnlyEntry is a list entry only the cluster has: env LOG_LEVEL, in
// containers api.
type LiveOnlyEntry struct {
	ListEntry
	// Path is the entry's place in the live object.
	Path string `json:"path"`
	// In are the list entries around it, outermost first.
	In []ListEntry `json:"in"`
}

// ProposalView is a proposal as the viewer reads it, with kaddie-ui's static
// evaluation of it computed for this response and stored nowhere (ui §5.6).
// Static is EvaluateStatic's findings, then those of a Git proposal's edits
// and rendered requests;
// RenderFailed is true for a Git proposal whose render failed
// (status.render.phase Failed). HighRisk is either one: a static finding or a
// failed render.
type ProposalView struct {
	Proposal     *v1alpha1.SREProposal `json:"proposal"`
	Static       []StaticFinding       `json:"static"`
	RenderFailed bool                  `json:"renderFailed"`
	HighRisk     bool                  `json:"highRisk"`
	// ReadType is the type a read proposal asks the agent to read (base
	// §5.4.3), from proposal.ReadProposalTypes; absent for any other
	// proposal.
	ReadType *proposal.ReadType `json:"readType,omitempty"`
	// Repository is what a repository proposal asks for (GitOps §13.5), from
	// proposal.RepositoryOf; absent for any other proposal.
	Repository *RepositoryRequest `json:"repository,omitempty"`
}

// RepositoryAction says what a repository proposal does to SREConfig.
type RepositoryAction string

const (
	// RepositoryAdd registers the repository.
	RepositoryAdd RepositoryAction = "Add"
	// RepositorySet replaces the deploy paths of a registered repository.
	RepositorySet RepositoryAction = "Set"
)

// RepositoryRequest is what a repository proposal asks for. URL and
// TargetBranch are absent for Set, whose patch doesn't hold them. DeployPaths
// are all those the repository has afterwards.
type RepositoryRequest struct {
	Action       RepositoryAction      `json:"action"`
	Name         string                `json:"name"`
	URL          string                `json:"url,omitempty"`
	TargetBranch string                `json:"targetBranch,omitempty"`
	DeployPaths  []v1alpha1.DeployPath `json:"deployPaths"`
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
	ResultApproved  = "ReadyForPR"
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

// ApproveRequest is the body of POST .../approve. HeadTreeSHA and PreviewHash
// are those of the preview the viewer saw, and each Confirm field says that the
// viewer confirmed what it names.
type ApproveRequest struct {
	UID                 string `json:"uid"`
	HeadTreeSHA         string `json:"headTreeSHA"`
	PreviewHash         string `json:"previewHash"`
	ConfirmHighRisk     bool   `json:"confirmHighRisk"`
	ConfirmUnrenderable bool   `json:"confirmUnrenderable"`
	ConfirmLiveDiffers  bool   `json:"confirmLiveDiffers"`
}

// ApproveResponse is a union on Result: ReadyForPR with the Approval recorded,
// Refused with Refusals, or Changed with the new Preview and in Refusals what
// changed.
type ApproveResponse struct {
	Result   string                   `json:"result"`
	Approval *v1alpha1.ApprovalStatus `json:"approval,omitempty"`
	Refusals []Refusal                `json:"refusals,omitempty"`
	Preview  *Preview                 `json:"preview,omitempty"`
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
