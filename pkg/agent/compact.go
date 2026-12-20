package agent

import (
	"context"
	"fmt"

	"github.com/kaddieorg/kaddie/pkg/session"
)

const contextExhaustedSummary = "The run stopped: its context outgrew the model's window and could not be made smaller."

func contextBudget(h *session.BudgetHitData) bool {
	return h != nil && (h.Budget == BudgetCompactions || h.Budget == BudgetContext)
}

func over(tokens int64, fraction float64, usable int) bool {
	return float64(tokens) > fraction*float64(usable)
}

func (r *Run) manageContext(ctx context.Context) (stop bool, err error) {
	cfg, lim := r.a.cfg.Context, r.a.cfg.LLM
	usable := lim.ContextWindowTokens - lim.MaxOutputTokens
	if usable <= 0 || r.st.Counters.Turns == 0 {
		return false, nil
	}
	estimate := func() int64 { return EstimateTokens(r.st, r.static) }

	if tokens := estimate(); over(tokens, cfg.ClearAt, usable) {
		if plan := PlanClearing(r.st, cfg.KeepRecentToolResults); len(plan.Seqs) > 0 {
			err := r.Append(ctx, Rec{Type: session.TypeCompaction, Data: session.CompactionData{
				Kind: session.CompactionCleared, ClearedToolResults: plan.Seqs,
				TokensBefore: tokens, TokensAfter: max(0, tokens-ceilDiv(plan.SavedBytes, 3)),
				PromptVersion: r.static.PromptVersion,
			}})
			if err != nil {
				return true, r.abandon(ctx, err)
			}
		}
	}

	for tokens := estimate(); over(tokens, cfg.SummarizeAt, usable); tokens = estimate() {
		cut, ok := PlanSummary(r.st, cfg.KeepRecentTurns)
		switch {
		case r.st.Counters.Compactions >= cfg.MaxCompactionsPerRun:
			return true, r.exhausted(ctx, BudgetCompactions, int64(cfg.MaxCompactionsPerRun))
		case !ok:
			return true, r.exhausted(ctx, BudgetContext, int64(usable))
		}
		resp, ok, err := r.complete(ctx, SummaryRequest(r.st, r.static, cut))
		switch {
		case err != nil:
			return true, err
		case !ok:
			return true, r.end(ctx, session.OutcomeFailed, ReasonProviderError, "The run stopped: the summarization call failed.")
		}
		text := SummaryText(resp.Text)
		if text == "" {
			r.log.Error("the summarization call returned no text")
			return true, r.exhausted(ctx, BudgetContext, int64(usable))
		}
		saved := requestBytes(Render(r.st, r.static)) - requestBytes(Render(WithSummary(r.st, cut, text), r.static))
		err = r.Append(ctx, Rec{Type: session.TypeCompaction, Data: session.CompactionData{
			Kind: session.CompactionSummarized, CoversSeq: &[2]uint64{cut.From, cut.To},
			TokensBefore: tokens, TokensAfter: max(0, tokens-int64(saved/3)),
			InputTokens: resp.Usage.InputTokens, OutputTokens: resp.Usage.OutputTokens,
			Summary: text, PromptVersion: r.static.PromptVersion,
		}})
		if err != nil {
			return true, r.abandon(ctx, err)
		}
	}
	return false, nil
}

// exhausted ends the run Failed/ContextExhausted with a budget_hit record
// (harness §4.6.2 step 3). It gets no wrap-up call (harness §4.3).
func (r *Run) exhausted(ctx context.Context, budget string, limit int64) error {
	r.log.Warn("the context cannot be made smaller", "budget", budget, "compactions", r.st.Counters.Compactions)
	if err := r.Append(ctx, Rec{Type: session.TypeBudgetHit, Data: session.BudgetHitData{Budget: budget, Limit: limit}}); err != nil {
		return r.abandon(ctx, err)
	}
	return r.end(ctx, session.OutcomeFailed, ReasonContextExhausted, fmt.Sprintf("%s (%d summarizations made.)", contextExhaustedSummary, r.st.Counters.Compactions))
}
