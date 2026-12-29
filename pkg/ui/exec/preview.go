package exec

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"slices"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const maxMessage = 1024

func (e *Engine) preview(w http.ResponseWriter, r *http.Request) {
	name, s, ok := e.begin(w, r)
	if !ok {
		return
	}
	p, pv, err := e.freshPreview(r.Context(), s, name)
	if err != nil {
		e.countPreview(p, nil, err)
		e.fail(w, r, err, server.CodePreviewUnavailable)
		return
	}
	e.countPreview(p, pv, nil)
	server.WriteJSON(w, pv)
}

// countPreview counts a proposal that could not be read, whose type is not
// known, as Api.
func (e *Engine) countPreview(p *v1alpha1.SREProposal, pv *Preview, err error) {
	if e.d.Metrics == nil {
		return
	}
	outcome := "Ok"
	switch {
	case err != nil:
		outcome = "Unavailable"
	case len(pv.CanAct) > 0:
		outcome = "NotActionable"
	}
	kind := apiTypeLabel
	if p != nil {
		kind = proposalKind(p)
	}
	e.d.Metrics.Previews.WithLabelValues(kind, outcome).Inc()
}

// freshPreview returns the proposal it read, also with an error from building
// its preview.
func (e *Engine) freshPreview(ctx context.Context, s *session, name string) (p *v1alpha1.SREProposal, pv *Preview, err error) {
	pv, err = e.limited(ctx, func() (*Preview, error) {
		if p, err = s.kube.getProposal(ctx, name); err != nil {
			return nil, err
		}
		cfg, err := s.kube.getConfig(ctx)
		if err != nil {
			return nil, err
		}
		if p.Spec.Type != v1alpha1.ProposalTypeAPI {
			return s.buildGitPreview(ctx, p, cfg)
		}
		return s.buildPreview(ctx, p, cfg)
	})
	return p, pv, err
}

func (e *Engine) limited(ctx context.Context, f func() (*Preview, error)) (*Preview, error) {
	if err := e.slots.acquire(ctx); err != nil {
		return nil, err
	}
	defer e.slots.release()
	return f()
}

func (s *session) buildPreview(ctx context.Context, p *v1alpha1.SREProposal, cfg *v1alpha1.SREConfig) (*Preview, error) {
	var reqs []v1alpha1.APIRequest
	if p.Spec.API != nil {
		reqs = p.Spec.API.Requests
	}
	pv := &Preview{
		Name: p.Name, UID: string(p.UID), ResourceVersion: p.ResourceVersion,
		Requests: make([]RequestPreview, len(reqs)),
	}
	applied := p.Applied()
	for i := range reqs {
		reason := reasonNotPreviewed
		if i < applied {
			reason = reasonApplied
		}
		pv.Requests[i] = RequestPreview{Index: i, DryRun: DryRun{Reason: reason}, Diff: []FieldChange{}, Findings: []Finding{}}
	}

	refusals := refusalsOf(proposal.CanAct(cfg, p, s.e.expiry(), s.e.now()))
	if len(reqs) == 0 {
		refusals = append(refusals, Refusal{Reason: ReasonUnresolvable, Explanation: "The proposal has no requests."})
	}

	var perRequest [][]Finding
	if len(refusals) == 0 {
		unresolved, err := s.resolveAll(pv, reqs, applied)
		if err != nil {
			return nil, err
		}
		refusals = unresolved
	}
	if len(refusals) == 0 {
		var err error
		if perRequest, err = s.dryRunAll(ctx, p, pv); err != nil {
			return nil, err
		}
	}

	pv.Static = withoutPlace(slices.DeleteFunc(staticFindings(p, s.schemas), func(f Finding) bool {
		return f.Request != proposal.NoRequest && f.Request < applied
	}))

	pv.CanAct = append([]Refusal{}, refusals...)
	pv.Reasons = mergeReasons(pv.Static, perRequest)
	pv.HighRisk = len(pv.Reasons) > 0
	hash, err := previewHash(pv)
	if err != nil {
		return nil, fmt.Errorf("hashing the preview: %w", err)
	}
	pv.PreviewHash = hash
	return pv, nil
}

func (s *session) resolveAll(pv *Preview, reqs []v1alpha1.APIRequest, applied int) ([]Refusal, error) {
	var out []Refusal
	for i, req := range reqs {
		reason := unsendable(req.RequestFields)
		if reason == "" {
			t, why, err := resolve(s.disc, req.RequestFields)
			if err != nil {
				return nil, fmt.Errorf("%w: discovery: %w", errUnavailable, err)
			}
			if why == "" {
				pv.Requests[i].Resolved = true
				ns := t.namespaced
				pv.Requests[i].Namespaced = &ns
				continue
			}
			// The CRD may be one already applied: discovery lags behind it.
			if crd, namespaced, ok := definedBy(reqs[:i], req.RequestFields); ok && !t.served {
				if why = scopeMismatch(req.RequestFields, namespaced); why == "" {
					pv.Requests[i].Namespaced = &namespaced
					if i >= applied {
						pv.Requests[i].DryRun = DryRun{Reason: reasonNotServedYet, Message: notServedYet(req.RequestFields, crd, crd < applied)}
					}
					continue
				}
			}
			reason = why
		}
		if i < applied {
			continue
		}
		out = append(out, Refusal{Reason: ReasonUnresolvable, Explanation: fmt.Sprintf("Request %d can't be executed: %s.", i, reason)})
	}
	return out, nil
}

func notServedYet(req v1alpha1.RequestFields, crd int, created bool) string {
	what := clip(resourceName(req)) + " in " + clip(req.APIVersion)
	if created {
		return fmt.Sprintf("The cluster does not serve %s yet. Request %d created its CustomResourceDefinition; "+
			"if this lasts, check the conditions in its status.", what, crd+1)
	}
	return fmt.Sprintf("The cluster serves %s only after request %d creates it.", what, crd+1)
}

func (s *session) dryRunAll(ctx context.Context, p *v1alpha1.SREProposal, pv *Preview) ([][]Finding, error) {
	var observed []proposal.Observed
	for i := range pv.Requests {
		if pv.Requests[i].DryRun.Reason != reasonNotPreviewed {
			continue
		}
		rp, obs, err := s.previewRequest(ctx, p, i)
		if err != nil {
			return nil, err
		}
		rp.Resolved, rp.Namespaced = pv.Requests[i].Resolved, pv.Requests[i].Namespaced
		pv.Requests[i] = rp
		if obs != nil {
			observed = append(observed, *obs)
		}
	}
	perRequest := exactFindings(p, observed, s.schemas)
	for i, exact := range perRequest {
		pv.Requests[i].Findings = append(pv.Requests[i].Findings, exact...)
		perRequest[i] = pv.Requests[i].Findings
	}
	return perRequest, nil
}

// previewRequest leaves the exact findings to the caller, who evaluates them
// from the returned observation.
func (s *session) previewRequest(ctx context.Context, p *v1alpha1.SREProposal, i int) (RequestPreview, *proposal.Observed, error) {
	req := p.Spec.API.Requests[i].RequestFields
	rp := RequestPreview{Index: i, Diff: []FieldChange{}, Findings: []Finding{}}
	secret := isSecret(req)
	if secret {
		rp.ValuesWithheld = secretValuesWithheld
	}

	live, r, err := s.observe(ctx, req)
	if err != nil {
		return rp, nil, err
	}
	managed, err := s.managedFindings(ctx, p, i, live)
	if err != nil {
		return rp, nil, err
	}
	rp.Findings = append(rp.Findings, managed...)
	if !r.ok() {
		code, reason, msg := statusFailure(r)
		rp.DryRun = DryRun{Status: code, Reason: reason, Message: cleanMessage(msg), Forbidden: code == http.StatusForbidden}
		// A later request's 403 can mean only that it depends on an earlier one,
		// and execution stops before it.
		rp.LikelyToFail = rp.DryRun.Forbidden && i == 0
		return rp, nil, nil
	}
	rp.DryRun = DryRun{OK: true, Status: r.status}
	if secret {
		if diff := staticDiff(req, schemaRoot(s.schemas, req)); diff != nil {
			rp.Diff = diff
		}
		return rp, &proposal.Observed{Request: i}, nil
	}

	if req.Verb == v1alpha1.RequestVerbPatch && live == nil {
		return rp, nil, fmt.Errorf("%w: request %d can't be compared with the live object, which could not be read", errUnavailable, i)
	}
	diff, err := requestDiff(req, schemaRoot(s.schemas, req), live, r.body)
	if err != nil {
		return rp, nil, fmt.Errorf("%w: request %d: comparing the dry run with the live object: %w", errUnavailable, i, err)
	}
	if diff != nil {
		rp.Diff = diff
	}
	if proposal.IsAgentReadRolePatch(req) {
		rp.Role = withoutManagedFields(r.body)
	}
	return rp, &proposal.Observed{Request: i, Live: live, DryRun: r.body}, nil
}

const observeAttempts = 3

// observe starts over when something wrote the object between the two calls:
// that change would look like one made by admission. A controller often
// writes just after an earlier request of the same proposal.
func (s *session) observe(ctx context.Context, req v1alpha1.RequestFields) (live []byte, dryRun response, err error) {
	path := callPath(req)
	var body []byte
	if req.Verb != v1alpha1.RequestVerbDelete {
		body = []byte(req.Body)
	}
	for range observeAttempts {
		live = nil
		if req.Verb != v1alpha1.RequestVerbCreate && !isSecret(req) {
			r, err := s.kube.do(ctx, http.MethodGet, path, nil, "", nil)
			if err != nil {
				return nil, response{}, err
			}
			if r.ok() {
				live = r.body
			}
		}
		dryRun, err = s.kube.do(ctx, httpMethod(req.Verb), path, url.Values{"dryRun": {"All"}}, contentTypeOf(req), body)
		if err != nil || !dryRun.ok() || !movedBetween(live, dryRun.body) {
			break
		}
	}
	return live, dryRun, err
}

// A dry run answers with the version it started from.
func movedBetween(live, dryRun []byte) bool {
	a, b := resourceVersionOf(live), resourceVersionOf(dryRun)
	return a != "" && b != "" && a != b
}

func resourceVersionOf(b []byte) string {
	var o struct {
		Metadata struct {
			ResourceVersion string `json:"resourceVersion"`
		} `json:"metadata"`
	}
	_ = json.Unmarshal(b, &o)
	return o.Metadata.ResourceVersion
}

const secretValuesWithheld = "kaddie-ui never reads Secrets: it does not read the live object or keep the dry-run answer, so no value is shown."

// isSecret reports whether the request addresses secrets, in any group, as
// the kube proxy allowlist does. Its preview reads nothing and keeps nothing
// from the dry-run answer (ui Appendix A).
func isSecret(req v1alpha1.RequestFields) bool {
	return req.Resource == "secrets"
}

func schemaRoot(schemas schema.Provider, req v1alpha1.RequestFields) schema.Node {
	version := req.APIVersion
	group := ""
	if g, v, ok := strings.Cut(req.APIVersion, "/"); ok {
		group, version = g, v
	}
	return schemas.Root(schema.Resource{Group: group, Version: version, Resource: req.Resource, Subresource: req.Subresource})
}

func cleanMessage(msg string) string {
	return truncate(strings.ToValidUTF8(msg, "�"), maxMessage)
}

func staticFindings(p *v1alpha1.SREProposal, schemas schema.Provider) []Finding {
	return append([]Finding{}, proposal.EvaluateStatic(p, schemas)...)
}

func exactFindings(p *v1alpha1.SREProposal, observed []proposal.Observed, schemas schema.Provider) [][]Finding {
	perRequest := make([][]Finding, len(p.Spec.API.Requests))
	for _, f := range proposal.EvaluateExact(p, observed, schemas) {
		if f.Request >= 0 && f.Request < len(perRequest) {
			perRequest[f.Request] = append(perRequest[f.Request], f)
		}
	}
	return perRequest
}
