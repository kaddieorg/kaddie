package exec

import (
	"context"
	"slices"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

const repositoriesUnreadable = "You can't read SREConfig, so whether the repository is registered, and which namespaces its files deploy to, was not checked."

// registrations are the repositories the viewer sees registered. unreadable
// is true when the viewer can't read SREConfig.
type registrations struct {
	repositories []v1alpha1.Repository
	unreadable   bool
}

// registrationsFor reads the registrations if one of items needs them.
func (s *session) registrationsFor(ctx context.Context, items ...v1alpha1.SREProposal) (registrations, error) {
	if !slices.ContainsFunc(items, func(p v1alpha1.SREProposal) bool { return p.Spec.Type == v1alpha1.ProposalTypeGit }) {
		return registrations{}, nil
	}
	return s.kube.getRegistrations(ctx)
}

// gitFindings are items 1 to 4 of GitOps §7.1.2, and item 8 on the content of
// each Create: kaddie-ui has no base commit to see what an Edit changes.
func gitFindings(p *v1alpha1.SREProposal, reg registrations, schemas schema.Provider) []StaticFinding {
	g := p.Spec.Git
	if p.Spec.Type != v1alpha1.ProposalTypeGit || g == nil {
		return nil
	}
	var out []StaticFinding
	for _, f := range append(gitproposal.Validate(g, reg.repositories), gitproposal.Evaluate(g.Edits)...) {
		if f.Reason == gitproposal.UnregisteredRepository && reg.unreadable {
			f.Explanation = repositoriesUnreadable
		}
		sf := StaticFinding{Finding: Finding{Reason: proposal.Reason(f.Reason), Request: proposal.NoRequest, Explanation: f.Explanation}}
		if f.Edit != gitproposal.NoEdit {
			sf.Edit = &f.Edit
		}
		out = append(out, sf)
	}

	var deployPaths []v1alpha1.DeployPath
	if i := slices.IndexFunc(reg.repositories, func(r v1alpha1.Repository) bool { return r.Name == g.Repository }); i >= 0 {
		deployPaths = reg.repositories[i].DeployPaths
	}
	var manifests []gitproposal.ManifestChange
	for i, e := range g.Edits {
		if e.Operation == v1alpha1.EditOperationCreate && e.Content != nil {
			created := gitproposal.Change{Edit: i, Path: e.Path, Operation: e.Operation, After: *e.Content}
			manifests = append(manifests, gitproposal.Manifests(created, gitproposal.ConsumingNamespaces(deployPaths, e.Path))...)
		}
	}
	for _, f := range proposal.EvaluateDeclared(manifests, schemas) {
		out = append(out, StaticFinding{Finding: f.Finding, Edit: &f.Edit, Document: &f.Document})
	}
	return out
}

// allStaticFindings are EvaluateStatic's findings, then those of a Git
// proposal's edits, its render and its rendered requests. A render adds findings and
// removes none, so it can't hide what an edit declares.
func (s *session) allStaticFindings(p *v1alpha1.SREProposal, reg registrations) []StaticFinding {
	out := withoutPlace(staticFindings(p, s.schemas))
	out = append(out, gitFindings(p, reg, s.schemas)...)
	out = append(out, unconsumedFinding(p)...)
	return append(out, withoutPlace(renderedFindings(p, s.schemas))...)
}

// unconsumedFinding is item 9 of GitOps §7.1.2, as the render found it. The
// status doesn't say which edit it is about.
func unconsumedFinding(p *v1alpha1.SREProposal) []StaticFinding {
	r := p.Status.Render
	if p.Spec.Type != v1alpha1.ProposalTypeGit || r == nil || r.Phase != v1alpha1.RenderPhaseUnrenderable || r.Reason != string(gitproposal.UnconsumedPath) {
		return nil
	}
	return withoutPlace([]Finding{{Reason: proposal.Reason(gitproposal.UnconsumedPath), Request: proposal.NoRequest,
		Explanation: "At least one edited file was used by no deploy path that rendered, so what it does to the cluster is unknown."}})
}

// renderedFindings are item 10 of GitOps §7.1.2: the rendered requests
// evaluated as those of an Api proposal, without its findings about the whole
// proposal, such as its limit of 20 requests.
func renderedFindings(p *v1alpha1.SREProposal, schemas schema.Provider) []Finding {
	if p.Spec.Type != v1alpha1.ProposalTypeGit || p.Status.Render == nil {
		return nil
	}
	api := &v1alpha1.APIProposal{}
	for _, r := range p.Status.Render.Requests {
		api.Requests = append(api.Requests, v1alpha1.APIRequest(r))
	}
	asAPI := &v1alpha1.SREProposal{Spec: v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeAPI, API: api}}
	return slices.DeleteFunc(proposal.EvaluateStatic(asAPI, schemas), func(f Finding) bool { return f.Request == proposal.NoRequest })
}
