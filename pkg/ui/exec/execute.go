package exec

import (
	"context"
	"errors"
	"log/slog"
	"net/http"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const (
	skippedMessage         = "Skipped: an earlier request failed"
	apiTypeLabel           = "Api"
	executeConfirmedAction = "Execute"
)

func (e *Engine) execute(w http.ResponseWriter, r *http.Request) {
	var req ExecuteRequest
	name, s, ok := e.begin(w, r)
	if !ok || !readBody(w, r, &req) {
		return
	}
	if req.UID == "" || req.ResourceVersion == "" || req.PreviewHash == "" {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "uid, resourceVersion and previewHash are required")
		return
	}
	ctx := r.Context()
	user, err := s.kube.whoami(ctx)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	server.Annotate(r).User = user

	p, err := s.kube.getProposal(ctx, name)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	if s, err = s.withProposalAgent(string(p.UID)); err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	cfg, err := s.kube.getConfig(ctx)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	pv, err := e.limited(ctx, func() (*Preview, error) { return s.buildPreview(ctx, p, cfg) })
	if err != nil {
		e.fail(w, r, err, server.CodePreviewUnavailable)
		return
	}

	switch v, refusals := decideExecute(req, pv); v {
	case verdictRefused:
		e.refuse(r, refusals)
		server.WriteJSON(w, ExecuteResponse{Result: ResultRefused, Refusals: refusals})
		return
	case verdictChanged:
		if e.d.Metrics != nil {
			e.d.Metrics.ExecutionHashMismatch.Inc()
		}
		server.Annotate(r).Reason = ResultChanged
		e.d.Log.Info("execute: preview changed, nothing written", "proposal", name, "proposalUID", pv.UID, "previewHash", pv.PreviewHash)
		server.WriteJSON(w, ExecuteResponse{Result: ResultChanged, Preview: pv})
		return
	}
	if pv.HighRisk && e.d.Metrics != nil {
		e.d.Metrics.HighRiskConfirmation.WithLabelValues(apiTypeLabel, executeConfirmedAction).Inc()
	}

	wctx := context.WithoutCancel(ctx)
	sent := s.send(wctx, e.d.Log, name, p, pv)
	recorded := true
	resp := ExecuteResponse{Result: ResultExecuted, Results: sent.results, StatusRecorded: &recorded}
	if sent.stop == nil {
		resp.Phase = phaseOf(sent.results)
	} else {
		resp.Result, resp.StoppedBefore, resp.StopReason = ResultPaused, &sent.stop.before, sent.stop.reason
		e.d.Log.Info("execute: stopped before a request", "proposal", name, "proposalUID", pv.UID, "previewHash", pv.PreviewHash,
			"index", sent.stop.before)
	}
	// A stop that wrote nothing leaves the recorded progress as it is.
	if sent.stop == nil || sent.wrote {
		exec := executionStatus(resp.Phase, user, e.now(), sent.results)
		if err := s.kube.recordExecution(wctx, p, exec); err != nil {
			recorded = false
			resp.StatusError = truncate("status.execution was not recorded: "+err.Error(), 300)
			e.d.Log.Error("execute: the outcome was not recorded", "proposal", name, "proposalUID", pv.UID, "phase", resp.Phase, "error", err.Error())
		}
	}
	if sent.stop == nil && e.d.Metrics != nil {
		e.d.Metrics.Executions.WithLabelValues(apiTypeLabel, resp.Phase).Inc()
	}
	server.WriteJSON(w, resp)
}

func (e *Engine) refuse(r *http.Request, refusals []Refusal) {
	if len(refusals) > 0 {
		server.Annotate(r).Reason = refusals[0].Reason
	}
	if e.d.Metrics == nil {
		return
	}
	seen := map[string]bool{}
	for _, f := range refusals {
		if !seen[f.Reason] {
			seen[f.Reason] = true
			e.d.Metrics.ExecutionRefused.WithLabelValues(f.Reason).Inc()
		}
	}
}

// sent is what one run did. results includes the requests earlier runs
// applied; wrote is true when this run sent a request.
type sent struct {
	results []RequestResult
	stop    *stop
	wrote   bool
}

// stop is where a run left the rest of the proposal for the operator to
// check.
type stop struct {
	before int
	reason string
}

func (s *session) send(ctx context.Context, log *slog.Logger, name string, p *v1alpha1.SREProposal, pv *Preview) sent {
	reqs := p.Spec.API.Requests
	applied := p.Applied()
	out := sent{results: appliedResults(p)}
	failed := false
	for i := applied; i < len(reqs); i++ {
		res, status := RequestResult{Index: i, Outcome: outcomeSkipped, Message: skippedMessage}, 0
		if !failed {
			if reason := s.holdBack(ctx, p, pv, i, i > applied); reason != "" {
				out.stop = &stop{before: i, reason: reason}
				return out
			}
			res, status = s.sendOne(ctx, i, reqs[i].RequestFields)
			out.wrote = true
			failed = res.Outcome != outcomeSucceeded
		}
		out.results = append(out.results, res)
		log.Info("execute request", "proposal", name, "proposalUID", pv.UID, "previewHash", pv.PreviewHash,
			"index", i, "outcome", res.Outcome, "apiStatus", status)
	}
	return out
}

func appliedResults(p *v1alpha1.SREProposal) []RequestResult {
	out := make([]RequestResult, 0, len(p.Spec.API.Requests))
	for i := range p.Applied() {
		out = append(out, RequestResult{Index: i, Outcome: outcomeSucceeded, Message: p.Status.Execution.Results[i].Message})
	}
	return out
}

// holdBack says why request i must not be sent yet, or "". The first request
// of a proposal is sent even when its dry run failed, as the operator chose
// (base 7.2). again is true once this run has written something, which makes
// the preview's dry run of i stale.
func (s *session) holdBack(ctx context.Context, p *v1alpha1.SREProposal, pv *Preview, i int, again bool) string {
	approved := pv.Requests[i]
	if i > 0 && !approved.DryRun.OK {
		return truncate("Its dry run did not pass when you approved: "+approved.DryRun.Message, maxMessage)
	}
	if !again {
		return ""
	}
	fresh, obs, err := s.previewRequest(ctx, i, p.Spec.API.Requests[i].RequestFields)
	if err != nil {
		return truncate("Its dry run could not be repeated: "+cleanMessage(err.Error()), maxMessage)
	}
	if obs != nil {
		fresh.Findings = exactFindings(p, []proposal.Observed{*obs}, s.schemas)[i]
	}
	return truncate(notApproved(pv.Reasons, approved, fresh), maxMessage)
}

func (s *session) sendOne(ctx context.Context, i int, req v1alpha1.RequestFields) (RequestResult, int) {
	fail := func(msg string) RequestResult {
		return RequestResult{Index: i, Outcome: outcomeFailed, Message: truncate(msg, maxMessage)}
	}
	var body []byte
	if req.Verb != v1alpha1.RequestVerbDelete {
		body = []byte(req.Body)
	}
	r, err := s.kube.do(ctx, httpMethod(req.Verb), callPath(req), nil, contentTypeOf(req), body)
	switch {
	case errors.Is(err, errUnauthenticated):
		return fail("the kube-apiserver no longer accepts the token; the request was not applied"), http.StatusUnauthorized
	case err != nil:
		return fail("no answer from the kube-apiserver, so the request may or may not have been applied"), 0
	case r.ok():
		return RequestResult{Index: i, Outcome: outcomeSucceeded}, r.status
	}
	code, _, msg := statusFailure(r)
	return fail(cleanMessage(msg)), code
}

func executionStatus(phase, user string, at time.Time, results []RequestResult) v1alpha1.ExecutionStatus {
	when := metav1.NewTime(at)
	out := v1alpha1.ExecutionStatus{Phase: v1alpha1.ExecutionPhase(phase), ActedBy: user, ActedAt: &when}
	for _, r := range results {
		idx := int64(r.Index)
		out.Results = append(out.Results, v1alpha1.RequestResult{Index: &idx, Outcome: v1alpha1.RequestOutcome(r.Outcome), Message: r.Message})
	}
	return out
}
