package exec

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/changes"
	"github.com/kaddieorg/kaddie/pkg/proposal/fieldpath"
	"github.com/kaddieorg/kaddie/pkg/ui/proxy"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

// Builtins is the answer to GET /api/policy/builtins (ui §6.8): the
// protection catalogue as pkg/proposal has it, in catalogue order, grouped
// as the base spec groups it.
type Builtins struct {
	Version string         `json:"version"`
	Groups  []BuiltinGroup `json:"groups"`
}

// BuiltinGroup is one catalogue heading and its protections.
type BuiltinGroup struct {
	Name        string              `json:"name"`
	Protections []BuiltinProtection `json:"protections"`
}

// BuiltinProtection is one protection. ID is the Reason code, which is
// URL-safe and is what a finding carries, so a finding links to /policy/{id}.
type BuiltinProtection struct {
	ID          string `json:"id"`
	Reason      string `json:"reason"`
	Summary     string `json:"summary"`
	Explanation string `json:"explanation"`
}

func (e *Engine) builtins(w http.ResponseWriter, r *http.Request) {
	if _, ok := e.viewerSession(w, r); !ok {
		return
	}
	server.WriteJSON(w, builtinsOf(proposal.Protections()))
}

func builtinsOf(ps []proposal.Protection) Builtins {
	out := Builtins{Version: proposal.ProtectionsVersion, Groups: []BuiltinGroup{}}
	for _, p := range ps {
		if n := len(out.Groups); n == 0 || out.Groups[n-1].Name != p.Group {
			out.Groups = append(out.Groups, BuiltinGroup{Name: p.Group, Protections: []BuiltinProtection{}})
		}
		g := &out.Groups[len(out.Groups)-1]
		g.Protections = append(g.Protections, BuiltinProtection{
			ID: string(p.Reason), Reason: string(p.Reason), Summary: p.Summary, Explanation: p.Explanation,
		})
	}
	return out
}

// SimulateRequest is the body of POST /api/policy/simulate: one request in
// the proposal request shape.
type SimulateRequest struct {
	Request *v1alpha1.APIRequest `json:"request"`
}

// AssumedChange is a field the static analysis assumed the request changes.
// Subtree means everything beneath it may change too.
type AssumedChange struct {
	Path    string `json:"path"`
	Subtree bool   `json:"subtree,omitempty"`
}

// StaticResult is the evaluation kaddie-tools and the proposal lists perform,
// from the request alone.
type StaticResult struct {
	Findings       []Finding       `json:"findings"`
	AssumedChanges []AssumedChange `json:"assumedChanges,omitempty"`
}

// ExactResult is the evaluation an executor performs, from a dry run. When
// Available is false, Reason says why and nothing else but DryRun (when a dry
// run was refused) is set. Changes are all the changed fields, Admission the
// ones an admission webhook or defaulting added on top of the request's own.
type ExactResult struct {
	Available bool          `json:"available"`
	Reason    string        `json:"reason,omitempty"`
	DryRun    *DryRun       `json:"dryRun,omitempty"`
	Changes   []FieldChange `json:"changes,omitempty"`
	Findings  []Finding     `json:"findings,omitempty"`
	Admission []FieldChange `json:"admission,omitempty"`
}

// SimulateResponse is the answer to POST /api/policy/simulate.
type SimulateResponse struct {
	Static StaticResult `json:"static"`
	Exact  ExactResult  `json:"exact"`
}

const maxSimulateBytes = 256 << 10

// simulate evaluates one request against the protections as the viewer. It
// writes nothing: the only request that can reach the cluster besides reads
// is the dry run, with dryRun=All. Nothing is cached.
func (e *Engine) simulate(w http.ResponseWriter, r *http.Request) {
	s, ok := e.viewerSession(w, r)
	if !ok {
		return
	}
	var in SimulateRequest
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxSimulateBytes))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&in); err != nil || in.Request == nil {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, `the body must be {"request": {verb, apiVersion, resource, ...}}`)
		return
	}
	p := simulatedProposal(*in.Request)
	out := SimulateResponse{Static: StaticResult{
		Findings:       staticFindings(p, s.schemas),
		AssumedChanges: s.assumedChanges(in.Request.RequestFields),
	}}
	exact, err := e.simulateExact(r, s, p)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	out.Exact = exact
	server.WriteJSON(w, out)
}

// simulatedProposal wraps one request in an Api proposal that exists only in
// memory: in kaddie-system, where kaddie-tools creates every proposal.
func simulatedProposal(req v1alpha1.APIRequest) *v1alpha1.SREProposal {
	p := &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Namespace: "kaddie-system"}}
	p.Spec.Type = v1alpha1.ProposalTypeAPI
	p.Spec.API = &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{req}}
	return p
}

func (s *session) assumedChanges(req v1alpha1.RequestFields) []AssumedChange {
	if len(proposal.AddressViolations(req)) > 0 {
		return nil
	}
	var out []AssumedChange
	for _, c := range changes.Static(req.Verb, req.PatchType, []byte(req.Body), schemaRoot(s.schemas, req)) {
		if hiddenFromDiff(c.Path, req.Subresource) {
			continue
		}
		out = append(out, assumed(c))
	}
	return out
}

func assumed(c fieldpath.Change) AssumedChange {
	return AssumedChange{Path: fieldpath.Format(c.Path), Subtree: c.Subtree}
}

func (e *Engine) simulateExact(r *http.Request, s *session, p *v1alpha1.SREProposal) (ExactResult, error) {
	ctx := r.Context()
	req := p.Spec.API.Requests[0].RequestFields
	if reason := unsendable(req); reason != "" {
		return ExactResult{Reason: "The request can't be sent: " + reason + "."}, nil
	}
	if proxy.ForbiddenSubresource(req.Subresource) {
		return ExactResult{Reason: "kaddie-ui never sends " + req.Subresource + " requests, so there is no dry run."}, nil
	}
	if req.Resource == "secrets" && req.APIVersion == "v1" {
		return ExactResult{Reason: "kaddie-ui never reads Secrets, so there is no dry run to compare against."}, nil
	}
	if err := e.slots.acquire(ctx); err != nil {
		return ExactResult{}, err
	}
	defer e.slots.release()

	_, why, err := resolve(s.disc, req)
	if err != nil {
		return ExactResult{}, fmt.Errorf("%w: discovery: %w", errUnavailable, err)
	}
	if why != "" {
		return ExactResult{Reason: "The request can't be executed: " + why + "."}, nil
	}
	rp, obs, err := s.previewRequest(ctx, 0, req)
	if err != nil {
		if errors.Is(err, errUnauthenticated) || ctx.Err() != nil {
			return ExactResult{}, err
		}
		return ExactResult{Reason: truncate(err.Error(), 300)}, nil
	}
	if obs == nil {
		dr := rp.DryRun
		reason := "The dry run was refused"
		if dr.Forbidden {
			reason = "You are not allowed to dry-run this request"
		}
		if dr.Message != "" {
			reason += ": " + dr.Message
		}
		return ExactResult{Reason: reason, DryRun: &dr}, nil
	}
	findings := exactFindings(p, []proposal.Observed{*obs}, s.schemas)[0]
	admission := []FieldChange{}
	for _, c := range rp.Diff {
		if c.Admission {
			admission = append(admission, c)
		}
	}
	if findings == nil {
		findings = []Finding{}
	}
	return ExactResult{Available: true, DryRun: &rp.DryRun, Changes: rp.Diff, Findings: findings, Admission: admission}, nil
}
