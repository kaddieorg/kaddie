package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

const interruptedMessage = "The agent restarted while this call was running, and no proposal was created for it. Call the proposal tool again if you still want to propose."

const reconciledMessage = "This proposal was created before the agent restarted, and its record was written when the run resumed. A human now reviews it."

// Resume is the Deps.Resume the agent uses: it continues a run claimed with
// attempt > 1. An error abandons the attempt without ending the run; its lease
// expires and kaddie-sessions resumes it again, up to maxAttempts.
func Resume(ctx context.Context, r *Run) error {
	rep := session.RunResumedData{
		Attempt: r.claim.Attempt, Reason: session.ReasonLeaseLost, ResumedFromSeq: r.st.LastSeq,
		ReconciledProposals: []string{}, ReexecutedToolCalls: []string{}, InterruptedToolCalls: []string{},
	}

	views, err := r.runProposals(ctx)
	if err != nil {
		return fmt.Errorf("reading the run's proposals to reconcile them: %w", err)
	}
	unrecorded := unrecordedProposals(r.st.Created, views)

	var calls []CallExchange
	var wrap bool
	if t := r.lastTurn(); t != nil {
		wrap = t.WrapUp
		calls = slices.DeleteFunc(slices.Clone(t.Calls), func(c CallExchange) bool { return c.Result != nil })
	}

	paired := map[string]api.ProposalView{}
	for _, c := range calls {
		if is, _ := proposalTool(c.Name); is && !wrap && len(unrecorded) > 0 {
			paired[c.ID], unrecorded = unrecorded[0], unrecorded[1:]
		}
	}
	if len(unrecorded) > 0 {
		recs := make([]Rec, len(unrecorded))
		for i, v := range unrecorded {
			recs[i] = Rec{Type: session.TypeProposalCreated, Data: createdFrom(v)}
			rep.ReconciledProposals = append(rep.ReconciledProposals, v.Name)
		}
		if err := r.Append(ctx, recs...); err != nil {
			return err
		}
	}

	for _, c := range calls {
		ref := session.ToolCallRef{ID: c.ID, Name: c.Name, Arguments: c.Arguments}
		if is, _ := proposalTool(c.Name); is && !wrap {
			if v, ok := paired[c.ID]; ok {
				res := session.ToolResultData{Outcome: session.ToolOutcomeOk, Content: ackContent(v.Name, v.UID, reconciledMessage)}
				if err := r.appendResolved(ctx, ref, res, Rec{Type: session.TypeProposalCreated, Data: createdFrom(v)}); err != nil {
					return err
				}
				rep.ReconciledProposals = append(rep.ReconciledProposals, v.Name)
				continue
			}
			res := session.ToolResultData{Outcome: session.ToolOutcomeInterrupted, Error: interruptedMessage}
			if err := r.appendResolved(ctx, ref, res); err != nil {
				return err
			}
			rep.InterruptedToolCalls = append(rep.InterruptedToolCalls, c.ID)
			continue
		}
		if err := r.callTool(ctx, ref, wrap); err != nil {
			return err
		}
		rep.ReexecutedToolCalls = append(rep.ReexecutedToolCalls, c.ID)
	}

	r.log.Info("run resumed", "attempt", rep.Attempt, "resumedFromSeq", rep.ResumedFromSeq,
		"reconciledProposals", strings.Join(rep.ReconciledProposals, ","),
		"reexecutedToolCalls", len(rep.ReexecutedToolCalls), "interruptedToolCalls", len(rep.InterruptedToolCalls))
	return r.Append(ctx, Rec{Type: session.TypeRunResumed, Data: rep})
}

func (r *Run) runProposals(ctx context.Context) (views []api.ProposalView, err error) {
	err = r.retryTools(ctx, func() error {
		p, err := r.a.Tools.RunProposals(ctx, r.ids)
		views = p.Items
		return err
	})
	return views, err
}

func (r *Run) appendResolved(ctx context.Context, c session.ToolCallRef, res session.ToolResultData, extra ...Rec) error {
	call := newCallData(c)
	metricTool := "unknown"
	e := r.idx.byName[c.Name]
	if e != nil {
		metricTool = c.Name
		if e.display != "" {
			call.Tool, call.Source = e.display, e.source
		}
	}
	res.CallID, res.Tool = c.ID, call.Tool
	res.Bytes = len(res.Content) + len(res.Error)
	r.a.Metrics.tool(e, metricTool, res.Outcome)
	recs := append([]Rec{{Type: session.TypeToolCall, Data: call}}, extra...)
	return r.Append(ctx, append(recs, Rec{Type: session.TypeToolResult, Data: res})...)
}

func unrecordedProposals(created []Created, live []api.ProposalView) []api.ProposalView {
	known := make(map[string]bool, len(created))
	for _, c := range created {
		known[c.UID] = true
	}
	var out []api.ProposalView
	for _, v := range live {
		if !known[v.UID] {
			out = append(out, v)
		}
	}
	slices.SortStableFunc(out, func(a, b api.ProposalView) int {
		if c := a.CreationTimestamp.Compare(b.CreationTimestamp); c != 0 {
			return c
		}
		return strings.Compare(a.Name, b.Name)
	})
	return out
}

func createdFrom(v api.ProposalView) session.ProposalCreatedData {
	var s struct {
		Evidence []session.ObjectRef `json:"evidence"`
	}
	_ = json.Unmarshal(v.Spec, &s)
	evidence := []session.ObjectRef{}
	for _, o := range s.Evidence {
		if o.Kind != "" && o.Name != "" {
			evidence = append(evidence, o)
		}
	}
	return session.ProposalCreatedData{Name: v.Name, UID: v.UID, Spec: v.Spec, Evidence: evidence}
}
