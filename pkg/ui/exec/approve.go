package exec

import (
	"context"
	"errors"
	"net/http"
	"slices"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const (
	gitTypeLabel           = "Git"
	approveConfirmedAction = "ReadyForPR"
	// decisionAttempts bounds the writes of one decision. Each one after the
	// first follows a conflict, on a proposal read and judged again.
	decisionAttempts = 3
)

// approve records ReadyForPR on a Git proposal as the viewer (GitOps §6.4).
func (e *Engine) approve(w http.ResponseWriter, r *http.Request) {
	var req ApproveRequest
	name, s, ok := e.begin(w, r)
	if !ok || !readBody(w, r, &req) {
		return
	}
	if req.UID == "" || req.PreviewHash == "" {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "uid, headTreeSHA and previewHash are required")
		return
	}
	ctx := r.Context()
	user, err := s.kube.whoami(ctx)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	server.Annotate(r).User = user
	if s, err = s.withProposalAgent(req.UID); err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	answer := func(resp ApproveResponse) {
		if len(resp.Refusals) > 0 {
			server.Annotate(r).Reason = resp.Refusals[0].Reason
		}
		server.WriteJSON(w, resp)
	}

	for range decisionAttempts {
		p, err := s.kube.getProposal(ctx, name)
		if err != nil {
			e.fail(w, r, err, server.CodeUpstreamError)
			return
		}
		if string(p.UID) != req.UID {
			server.WriteError(w, r, http.StatusNotFound, server.CodeNotFound, "no such proposal: it was replaced")
			return
		}
		if p.Spec.Type != v1alpha1.ProposalTypeGit {
			answer(ApproveResponse{Result: ResultRefused, Refusals: []Refusal{{ReasonNotGit,
				"Only a Git proposal becomes a pull request. An Api proposal is executed instead."}}})
			return
		}
		cfg, err := s.kube.getConfig(ctx)
		if err != nil {
			e.fail(w, r, err, server.CodeUpstreamError)
			return
		}
		pv, err := e.limited(ctx, func() (*Preview, error) { return s.buildGitPreview(ctx, p, cfg) })
		if err != nil {
			e.fail(w, r, err, server.CodePreviewUnavailable)
			return
		}
		switch v, refusals := decideApprove(req, pv); v {
		case verdictRefused:
			answer(ApproveResponse{Result: ResultRefused, Refusals: refusals})
			return
		case verdictChanged:
			answer(ApproveResponse{Result: ResultChanged, Refusals: refusals, Preview: pv})
			return
		}
		approval := decisionOf(v1alpha1.ApprovalPhaseReadyForPR, user, e.now())
		approval.HeadTreeSHA = pv.Git.Render.HeadTreeSHA
		err = s.kube.recordApproval(context.WithoutCancel(ctx), p, approval)
		if errors.Is(err, errConflict) {
			continue
		}
		if err != nil {
			e.fail(w, r, err, server.CodeUpstreamError)
			return
		}
		e.countDecision(p, pv.HighRisk, approval.Phase)
		if pv.HighRisk && e.d.Metrics != nil {
			e.d.Metrics.HighRiskConfirmation.WithLabelValues(gitTypeLabel, approveConfirmedAction).Inc()
		}
		e.d.Log.Info("approve: recorded ReadyForPR", "proposal", name, "proposalUID", req.UID, "headTreeSHA", approval.HeadTreeSHA)
		answer(ApproveResponse{Result: ResultApproved, Approval: &approval})
		return
	}
	e.fail(w, r, errConflict, server.CodeUpstreamError)
}

// dismissGit records Dismissed on a Git proposal, p as dismiss read it.
func (e *Engine) dismissGit(w http.ResponseWriter, r *http.Request, s *session, p *v1alpha1.SREProposal, user string) {
	ctx, uid := r.Context(), p.UID
	for range decisionAttempts {
		cfg, err := s.kube.getConfig(ctx)
		if err != nil {
			e.fail(w, r, err, server.CodeUpstreamError)
			return
		}
		allowed, err := s.kube.mayUpdateStatus(ctx, p.Name)
		if err != nil {
			e.fail(w, r, err, server.CodeUpstreamError)
			return
		}
		if refusals := decisionRefusals(cfg, p, e.expiry(), e.now(), allowed); len(refusals) > 0 {
			server.Annotate(r).Reason = refusals[0].Reason
			server.WriteJSON(w, DismissResponse{Result: ResultRefused, Refusals: refusals})
			return
		}
		reg, err := s.registrationsFor(ctx, *p)
		if err != nil {
			e.fail(w, r, err, server.CodeUpstreamError)
			return
		}
		err = s.kube.recordApproval(context.WithoutCancel(ctx), p, decisionOf(v1alpha1.ApprovalPhaseDismissed, user, e.now()))
		if err == nil {
			e.countDecision(p, s.viewOf(p, reg).HighRisk, v1alpha1.ApprovalPhaseDismissed)
			server.WriteJSON(w, DismissResponse{Result: ResultDismissed})
			return
		}
		if !errors.Is(err, errConflict) {
			e.fail(w, r, err, server.CodeUpstreamError)
			return
		}
		if p, err = s.kube.getProposal(ctx, p.Name); err != nil {
			e.fail(w, r, err, server.CodeUpstreamError)
			return
		}
		if p.UID != uid {
			server.WriteError(w, r, http.StatusNotFound, server.CodeNotFound, "no such proposal: it was replaced")
			return
		}
	}
	e.fail(w, r, errConflict, server.CodeUpstreamError)
}

func decisionOf(phase v1alpha1.ApprovalPhase, user string, at time.Time) v1alpha1.ApprovalStatus {
	when := metav1.NewTime(at)
	return v1alpha1.ApprovalStatus{Phase: phase, ActedBy: user, ActedAt: &when}
}

func (e *Engine) countDecision(p *v1alpha1.SREProposal, highRisk bool, phase v1alpha1.ApprovalPhase) {
	if e.d.Metrics == nil {
		return
	}
	risk := "normal"
	switch {
	case highRisk:
		risk = "high"
	case p.Status.Render != nil && p.Status.Render.Phase == v1alpha1.RenderPhaseUnrenderable:
		risk = "unrenderable"
	}
	e.d.Metrics.GitApprovals.WithLabelValues(string(phase), risk).Inc()
}

// buildGitPreview evaluates a Git proposal from its edits, its render and the
// viewer's reads.
func (s *session) buildGitPreview(ctx context.Context, p *v1alpha1.SREProposal, cfg *v1alpha1.SREConfig) (*Preview, error) {
	reg, err := s.registrationsFor(ctx, *p)
	if err != nil {
		return nil, err
	}
	allowed, err := s.kube.mayUpdateStatus(ctx, p.Name)
	if err != nil {
		return nil, err
	}
	git := &GitPreview{Render: p.Status.Render, Requests: []RenderedPreview{},
		CanDismiss: decisionRefusals(cfg, p, s.e.expiry(), s.e.now(), allowed)}
	if p.Status.Render != nil {
		if git.Requests, err = s.previewRendered(ctx, p.Status.Render.Requests); err != nil {
			return nil, err
		}
	}
	for _, r := range git.Requests {
		if r.Live.Differs() {
			git.LiveDiffers++
		}
	}
	pv := &Preview{
		Name: p.Name, UID: string(p.UID), ResourceVersion: p.ResourceVersion,
		CanAct: append(slices.Clone(git.CanDismiss), renderRefusals(p.Status.Render)...),
		Static: s.allStaticFindings(p, reg), Requests: []RequestPreview{}, Git: git,
	}
	for _, f := range pv.Static {
		if f.Request >= 0 && f.Request < len(git.Requests) {
			r := &git.Requests[f.Request]
			r.Findings = append(r.Findings, f.Finding)
		}
	}
	pv.Reasons = mergeReasons(pv.Static, nil)
	pv.HighRisk = len(pv.Reasons) > 0 || hasRenderFailed(p)
	pv.PreviewHash, err = previewHash(pv)
	return pv, err
}

// decisionRefusals are why neither ReadyForPR nor Dismissed may be recorded:
// the acting preconditions, a decision that was already taken, and the
// viewer's permission.
func decisionRefusals(cfg *v1alpha1.SREConfig, p *v1alpha1.SREProposal, expiry time.Duration, now time.Time, allowed bool) []Refusal {
	out := refusalsOf(proposal.CanAct(cfg, p, expiry, now))
	for i, r := range out {
		// proposal.CanAct speaks of executing, which nothing does to a Git proposal.
		switch proposal.RefusalReason(r.Reason) {
		case proposal.ExecutionPaused:
			out[i].Explanation = "Changes are paused. No pull request is opened and no change is dismissed until an operator sets mode Enabled."
		case proposal.Halted:
			out[i].Explanation = "Kaddie is halted, or its SREConfig is missing. No pull request is opened until an operator sets mode Enabled."
		}
	}
	if a := p.Status.Approval; a != nil && a.Phase != v1alpha1.ApprovalPhaseDismissed {
		out = append(out, Refusal{ReasonAlreadyApproved, "The change is already approved for a pull request. A decision is never changed."})
	}
	if p.Status.PR != nil {
		out = append(out, Refusal{ReasonPullRequestExists, "The change already has a pull request. Merge or close it on the git host."})
	}
	if !allowed {
		out = append(out, Refusal{ReasonNotPermitted, "You need permission to update sreproposals/status in kaddie-system to approve or dismiss a Git proposal."})
	}
	return out
}

func renderRefusals(render *v1alpha1.RenderStatus) []Refusal {
	switch {
	case render != nil && render.Phase == v1alpha1.RenderPhaseFailed:
		return []Refusal{{ReasonRenderFailed, "The change could not be rendered (" + render.Reason + "), so what it does to the cluster is unknown and it can't be approved."}}
	case render == nil || render.Phase == "" || render.Phase == v1alpha1.RenderPhaseWaiting || render.HeadTreeSHA == "":
		return []Refusal{{ReasonNotRendered, "The change is not rendered yet. It can be approved once kaddie-git-adapter has rendered it."}}
	}
	return nil
}
