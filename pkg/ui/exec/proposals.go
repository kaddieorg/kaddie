package exec

import (
	"net/http"
	"strconv"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const (
	defaultPageSize = 100
	maxPageSize     = 500
	maxContinueLen  = 4096
)

func (e *Engine) list(w http.ResponseWriter, r *http.Request) {
	limit, cont, ok := pageOf(w, r)
	if !ok {
		return
	}
	s, ok := e.viewerSession(w, r)
	if !ok {
		return
	}
	l, err := s.kube.listProposals(r.Context(), limit, cont)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	reg, err := s.registrationsFor(r.Context(), l.Items...)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	out := ProposalListResponse{Items: make([]ProposalView, 0, len(l.Items)), Continue: l.Continue}
	for i := range l.Items {
		v := s.viewOf(&l.Items[i], reg)
		e.countListedHighRisk(v)
		out.Items = append(out.Items, v)
	}
	server.WriteJSON(w, out)
}

func (e *Engine) get(w http.ResponseWriter, r *http.Request) {
	name, s, ok := e.begin(w, r)
	if !ok {
		return
	}
	p, err := s.kube.getProposal(r.Context(), name)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	reg, err := s.registrationsFor(r.Context(), *p)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	server.WriteJSON(w, s.viewOf(p, reg))
}

func pageOf(w http.ResponseWriter, r *http.Request) (limit int, cont string, ok bool) {
	limit = defaultPageSize
	if v := r.URL.Query().Get("limit"); v != "" {
		n, err := strconv.Atoi(v)
		if err != nil || n < 1 || n > maxPageSize {
			server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "limit must be a number from 1 to "+strconv.Itoa(maxPageSize))
			return 0, "", false
		}
		limit = n
	}
	cont = r.URL.Query().Get("continue")
	if len(cont) > maxContinueLen {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "the continue token is too long")
		return 0, "", false
	}
	return limit, cont, true
}

func (s *session) viewOf(p *v1alpha1.SREProposal, reg registrations) ProposalView {
	p.ManagedFields = nil
	static := s.allStaticFindings(p, reg)
	v := ProposalView{
		Proposal:     p,
		Static:       static,
		RenderFailed: hasRenderFailed(p),
		HighRisk:     len(static) > 0 || hasRenderFailed(p),
	}
	if types := proposal.ReadProposalTypes(p); len(types) == 1 {
		v.ReadType = &types[0]
	}
	if c, ok := proposal.RepositoryOf(p); ok {
		v.Repository = repositoryRequest(c)
	}
	return v
}

func repositoryRequest(c proposal.RepositoryChange) *RepositoryRequest {
	r := RepositoryRequest{Action: RepositorySet, Name: c.Name, DeployPaths: c.DeployPaths}
	if c.Add != nil {
		r.Action, r.URL, r.TargetBranch, r.DeployPaths = RepositoryAdd, c.Add.URL, c.Add.TargetBranch, c.Add.DeployPaths
	}
	if r.DeployPaths == nil {
		r.DeployPaths = []v1alpha1.DeployPath{}
	}
	return &r
}

func hasRenderFailed(p *v1alpha1.SREProposal) bool {
	return p.Spec.Type == v1alpha1.ProposalTypeGit && p.Status.Render != nil && p.Status.Render.Phase == v1alpha1.RenderPhaseFailed
}

func (e *Engine) countListedHighRisk(v ProposalView) {
	if e.d.Metrics == nil || !v.HighRisk {
		return
	}
	reason := ReasonRenderFailed
	if len(v.Static) > 0 {
		reason = string(v.Static[0].Reason)
	}
	e.d.Metrics.HighRisk.WithLabelValues(proposalKind(v.Proposal), reason).Inc()
}

func proposalKind(p *v1alpha1.SREProposal) string {
	if p.Spec.Type == v1alpha1.ProposalTypeGit {
		return "Git"
	}
	return "Api"
}
