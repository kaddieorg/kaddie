// Package api is the wire contract of kaddie-tools: HTTP+JSON over TLS on port
// 8443 (kaddie-tools tab §9.1, §13). The server in pkg/tools/server, the
// client in pkg/agent/tools and kaddie-ui's proxy use it.
package api

import (
	"encoding/json"
	"net/http"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
)

// Request headers (§13.1).
const (
	HeaderSession = "Kaddie-Session"
	HeaderRun     = "Kaddie-Run"
)

type IDs struct {
	Session string
	Run     string
}

// Paths (§13.2).
const (
	PathCatalog   = "/v1/catalog"
	PathMode      = "/v1/mode"
	PathProposals = "/v1/proposals"
	// PathCallPrefix + wireName + PathCallSuffix calls a tool.
	PathCallPrefix = "/v1/tools/"
	PathCallSuffix = ":call"

	// kaddie-ui's routes, which take no session or run.
	PathUICatalog      = "/v1/ui/catalog"
	PathUIRepositories = "/v1/ui/repositories"
)

// MaxRequestBytes caps a request body (§13.1): it fits the largest proposal.
const MaxRequestBytes = 512 << 10

const (
	KindBuiltin  = "builtin"
	KindExternal = "external"
)

// ToolDef is one tool in the catalog (§9.1). Source is empty for built-ins.
type ToolDef struct {
	WireName    string          `json:"wireName"`
	DisplayName string          `json:"displayName"`
	Source      string          `json:"source"`
	Kind        string          `json:"kind"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

// Unavailable is a configured source or tool that isn't served (§14.2).
type Unavailable struct {
	Source string `json:"source"`
	Tool   string `json:"tool,omitempty"`
	Reason string `json:"reason"`
	// Type is mcp or http, for a whole external source.
	Type string `json:"type,omitempty"`
}

// SourceSummary describes one available deferred source for search_tools: the
// first line of an mcp server's instructions, else its title or name.
type SourceSummary struct {
	Name    string `json:"name"`
	Summary string `json:"summary"`
}

// Repository is one registered git repository, for the policy summary (harness
// §4.8.2). Its strings are redacted like any read.
type Repository struct {
	Name         string       `json:"name"`
	TargetBranch string       `json:"targetBranch"`
	DeployPaths  []DeployPath `json:"deployPaths"`
}

type DeployPath struct {
	Name string `json:"name"`
	Path string `json:"path"`
}

// Catalog is GET /v1/catalog. Tools are always offered to the model; Deferred
// tools (every mcp tool) are loaded on demand through search_tools, which
// lists Sources. The agent fetches it once per run.
type Catalog struct {
	Tools       []ToolDef       `json:"tools"`
	Deferred    []ToolDef       `json:"deferred"`
	Sources     []SourceSummary `json:"sources"`
	Unavailable []Unavailable   `json:"unavailable"`
	// Repositories are those registered when the catalog was served.
	Repositories []Repository `json:"repositories"`
}

// RepositoryHealth is whether a registered repository can be read now. Its
// strings are redacted like any read.
type RepositoryHealth struct {
	Name         string `json:"name"`
	URL          string `json:"url"`
	TargetBranch string `json:"targetBranch"`
	Credential   bool   `json:"credential"`
	TipReadable  bool   `json:"tipReadable"`
	TipSHA       string `json:"tipSHA,omitempty"`
	Reason       string `json:"reason,omitempty"`
	Message      string `json:"message,omitempty"`
}

// Repositories is GET /v1/ui/repositories.
type Repositories struct {
	// CredentialsSecret is the name of the Secret with the git hosts' credentials.
	CredentialsSecret string             `json:"credentialsSecret"`
	ReadAt            time.Time          `json:"readAt"`
	Repositories      []RepositoryHealth `json:"repositories"`
}

type CallRequest struct {
	Arguments json.RawMessage `json:"arguments"`
}

// Attribution says what a call read (§11): it feeds the tool_call record and
// the session visibility check.
type Attribution struct {
	Namespaces  []string            `json:"namespaces"`
	ClusterWide bool                `json:"clusterWide"`
	Objects     []session.ObjectRef `json:"objects"`
}

// CallResult is a successful call (§10.4, §13.2). Content is redacted for
// cluster reads and at most maxResultBytes, truncation marker included.
type CallResult struct {
	Source       string `json:"source"`
	Tool         string `json:"tool"`
	ContentType  string `json:"contentType"`
	Truncated    bool   `json:"truncated"`
	OmittedBytes int    `json:"omittedBytes"`
	Content      string `json:"content"`
	Attribution
}

// ContentTypeProposalCreated is the ContentType of a CallResult whose Content
// is a ProposalCreated: a proposal tool's successful create.
const ContentTypeProposalCreated = "application/vnd.kaddie.proposal-created+json"

// ProposalCreated is what a proposal tool returns once the API server accepted
// the SREProposal. The agent stores it as the proposal_created record (harness
// §4.4) and counts it against the run's caps. Message is the text for the
// model: a human now reviews the proposal.
type ProposalCreated struct {
	Name     string              `json:"name"`
	UID      string              `json:"uid"`
	Spec     json.RawMessage     `json:"spec"`
	Evidence []session.ObjectRef `json:"evidence"`
	Message  string              `json:"message"`
	// HighRiskReason is the first finding's code when the proposal was
	// created flagged high risk; empty otherwise.
	HighRiskReason string `json:"highRiskReason,omitempty"`
}

// Mode is GET /v1/mode: the harness's check before every LLM call.
type Mode struct {
	Mode       string    `json:"mode"`
	ObservedAt time.Time `json:"observedAt"`
}

// ProposalView is one proposal of a session or run, for the session header and
// run reconciliation (harness §4.6.1, §4.7.2). Spec and Status are the
// object's, redacted like any read.
type ProposalView struct {
	Name              string          `json:"name"`
	UID               string          `json:"uid"`
	CreationTimestamp time.Time       `json:"creationTimestamp"`
	Spec              json.RawMessage `json:"spec"`
	Status            json.RawMessage `json:"status,omitempty"`
}

// Proposals is GET /v1/proposals?session=… or ?run=….
type Proposals struct {
	Items []ProposalView `json:"items"`
}

// Error reasons (§13.3). Each is a metric label value.
const (
	ReasonMissingIDs              = "MissingIds"
	ReasonInvalidArguments        = "InvalidArguments"
	ReasonInvalidQuery            = "InvalidQuery"
	ReasonRangeTooLarge           = "RangeTooLarge"
	ReasonTooManyPoints           = "TooManyPoints"
	ReasonUnauthenticated         = "Unauthenticated"
	ReasonForbidden               = "Forbidden"
	ReasonUnknownTool             = "UnknownTool"
	ReasonDuplicate               = "Duplicate"
	ReasonRiskExplanationRequired = "RiskExplanationRequired"
	ReasonRepositoryNotRegistered = "RepositoryNotRegistered"
	// ReasonReconcilerManaged: a reconciler deploys the target from git and
	// would undo the change (GitOps §7.4).
	ReasonReconcilerManaged = "ReconcilerManaged"
	// ReasonNoGitCredential: kaddie-git-credentials has no key for the
	// repository's host.
	ReasonNoGitCredential    = "NoGitCredential" //nolint:gosec // G101: the name of a reason, not a credential.
	ReasonReadAlreadyGranted = "ReadAlreadyGranted"
	ReasonEditsDontApply     = "EditsDontApply"
	// ReasonRejected is an API-server rejection of a proposal create (base
	// §6.1), returned to the model at once (base §10.2).
	ReasonRejected          = "Rejected"
	ReasonRateLimited       = "RateLimited"
	ReasonRedactionFailed   = "RedactionFailed"
	ReasonInternal          = "Internal"
	ReasonHalted            = "Halted"
	ReasonSourceUnavailable = "SourceUnavailable"
	ReasonTimeout           = "Timeout"
	ReasonNotFound          = "NotFound"

	// Errors of external tool sources (§14.2). All are 502 and not
	// retryable, except HttpStatus: its creator sets Retryable (true for 5xx).
	ReasonRedirectRefused        = "RedirectRefused"
	ReasonDestination            = "Destination"
	ReasonResponseTooLarge       = "ResponseTooLarge"
	ReasonHTTPStatus             = "HttpStatus"
	ReasonUnsupportedContentType = "UnsupportedContentType"
	ReasonSourceAuthFailed       = "SourceAuthFailed"
	ReasonToolError              = "ToolError"
)

// Availability reasons: values of Unavailable.Reason and of the "reason"
// detail of SourceUnavailable. They are not HTTP statuses.
const (
	AvailDisabled            = "Disabled"
	AvailSecretNotMounted    = "SecretNotMounted"
	AvailSecretKeyMissing    = "SecretKeyMissing"
	AvailCAInvalid           = "CAInvalid"
	AvailUnreachable         = "Unreachable"
	AvailProtocolUnsupported = "ProtocolUnsupported"
	AvailToolNotOffered      = "ToolNotOffered"
	AvailSchemaInvalid       = "SchemaInvalid"
	AvailOverlayLoosens      = "OverlayLoosens"
	AvailNameInvalid         = "NameInvalid"
	AvailConfigInvalid       = "ConfigInvalid"
	AvailTokenRequestFailed  = "TokenRequestFailed"
)

// Error is every error body: {"error": {...}}. Message never holds a
// credential, and cluster data it echoes is redacted first.
type Error struct {
	Reason    string         `json:"reason"`
	Message   string         `json:"message"`
	Retryable bool           `json:"retryable"`
	Details   map[string]any `json:"details,omitempty"`
	// Resource names the type a Forbidden read targeted, for
	// kaddie_agent_reads_forbidden_total. It never reaches the wire.
	Resource string `json:"-"`
}

type ErrorBody struct {
	Error Error `json:"error"`
}

func (e *Error) Error() string { return e.Reason + ": " + e.Message }

type statusRule struct {
	status    int
	retryable bool
}

var statusTable = map[string]statusRule{
	ReasonMissingIDs:              {http.StatusBadRequest, false},
	ReasonInvalidArguments:        {http.StatusBadRequest, false},
	ReasonInvalidQuery:            {http.StatusBadRequest, false},
	ReasonRangeTooLarge:           {http.StatusBadRequest, false},
	ReasonTooManyPoints:           {http.StatusBadRequest, false},
	ReasonUnauthenticated:         {http.StatusUnauthorized, false},
	ReasonForbidden:               {http.StatusForbidden, false},
	ReasonUnknownTool:             {http.StatusNotFound, false},
	ReasonNotFound:                {http.StatusNotFound, false},
	ReasonDuplicate:               {http.StatusUnprocessableEntity, false},
	ReasonRiskExplanationRequired: {http.StatusUnprocessableEntity, false},
	ReasonRepositoryNotRegistered: {http.StatusUnprocessableEntity, false},
	ReasonReconcilerManaged:       {http.StatusUnprocessableEntity, false},
	ReasonNoGitCredential:         {http.StatusUnprocessableEntity, false},
	ReasonReadAlreadyGranted:      {http.StatusUnprocessableEntity, false},
	ReasonEditsDontApply:          {http.StatusUnprocessableEntity, false},
	ReasonRejected:                {http.StatusUnprocessableEntity, false},
	ReasonRateLimited:             {http.StatusTooManyRequests, true},
	ReasonRedactionFailed:         {http.StatusInternalServerError, false},
	ReasonInternal:                {http.StatusInternalServerError, false},
	ReasonHalted:                  {http.StatusServiceUnavailable, false},
	ReasonSourceUnavailable:       {http.StatusServiceUnavailable, true},
	ReasonTimeout:                 {http.StatusGatewayTimeout, true},
	ReasonRedirectRefused:         {http.StatusBadGateway, false},
	ReasonDestination:             {http.StatusBadGateway, false},
	ReasonResponseTooLarge:        {http.StatusBadGateway, false},
	ReasonHTTPStatus:              {http.StatusBadGateway, false},
	ReasonUnsupportedContentType:  {http.StatusBadGateway, false},
	ReasonSourceAuthFailed:        {http.StatusBadGateway, false},
	ReasonToolError:               {http.StatusBadGateway, false},
}

// Status returns the HTTP status and retryability of a reason. An unknown
// reason is Internal.
func Status(reason string) (status int, retryable bool) {
	r, ok := statusTable[reason]
	if !ok {
		r = statusTable[ReasonInternal]
	}
	return r.status, r.retryable
}

func NewError(reason, message string) *Error {
	_, retryable := Status(reason)
	return &Error{Reason: reason, Message: message, Retryable: retryable}
}
