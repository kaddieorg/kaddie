package agent

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/prompts"

	agentsessions "github.com/kaddieorg/kaddie/pkg/agent/sessions"
)

// ErrLeaseLost ends work on a run whose lease another agent now holds, or
// whose run ended: the agent stops writing and claims the next run.
var ErrLeaseLost = errors.New("the run's lease was lost")

const (
	toolsAttempts       = 3
	defaultRetryDelay   = 500 * time.Millisecond
	defaultHeartbeat    = 15 * time.Second
	defaultClaimWait    = 30 * time.Second
	claimErrorBackoff   = 2 * time.Second
	maxToolErrorMessage = 4 << 10
	maxToolNameBytes    = 128
	maxToolIDBytes      = 64
	tsLayout            = "2006-01-02T15:04:05.000Z"
)

type Deps struct {
	Provider llm.Provider
	Tools    Tools
	Claimer  Claimer
	// Memory are the session-memory tools; nil means SessionMemory.
	Memory  []MemoryTool
	Log     *slog.Logger
	Metrics *Metrics
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// RetryDelay is the first wait between attempts to reach kaddie-tools for
	// the mode or catalog; zero means 500ms.
	RetryDelay time.Duration
	// Resume rebuilds an interrupted run before the loop continues; it is
	// called for every attempt after the first. Nil means Resume (T5.7);
	// tests replace it.
	Resume func(ctx context.Context, r *Run) error
}

type Agent struct {
	cfg     Config
	prompts prompts.Set
	Deps
}

func New(cfg Config, d Deps) (*Agent, error) {
	version := cfg.PromptVersion
	if version == "" {
		version = prompts.DefaultVersion
	}
	set, err := prompts.Load(version)
	if err != nil {
		return nil, err
	}
	if d.Memory == nil {
		if d.Memory, err = SessionMemory(cfg); err != nil {
			return nil, err
		}
	}
	if d.Resume == nil {
		d.Resume = Resume
	}
	if d.Log == nil {
		d.Log = slog.New(slog.DiscardHandler)
	}
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.RetryDelay <= 0 {
		d.RetryDelay = defaultRetryDelay
	}
	if cfg.HeartbeatEvery <= 0 {
		cfg.HeartbeatEvery = defaultHeartbeat
	}
	if cfg.ClaimWait <= 0 {
		cfg.ClaimWait = defaultClaimWait
	}
	return &Agent{cfg: cfg, prompts: set, Deps: d}, nil
}

func (a *Agent) PromptSet() prompts.Set { return a.prompts }

func (a *Agent) Serve(ctx context.Context) error {
	for ctx.Err() == nil {
		c, err := a.Claimer.ClaimRun(ctx, newThreadID(), a.cfg.ClaimWait)
		switch {
		case ctx.Err() != nil:
		case err != nil:
			a.Log.Warn("claiming a run failed", "error", err.Error())
			_ = sleepCtx(ctx, claimErrorBackoff)
		case c != nil:
			a.executeSafely(ctx, c)
		}
	}
	return ctx.Err()
}

func newThreadID() string {
	b := make([]byte, 12)
	_, _ = rand.Read(b)
	return "agent-" + hex.EncodeToString(b)
}

func sleepCtx(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

func (a *Agent) executeSafely(ctx context.Context, c *Claimed) {
	log := a.Log.With("sessionId", c.SessionID, "runId", c.RunID, "attempt", c.Attempt)
	defer func() {
		if p := recover(); p != nil {
			log.Error("the run panicked and was abandoned", "panic", fmt.Sprint(p))
			a.Metrics.session("abandoned")
		}
	}()
	switch err := a.Execute(ctx, c); {
	case err == nil:
	case errors.Is(err, ErrLeaseLost):
		log.Warn("the run's lease was lost; abandoned")
		a.Metrics.session("abandoned")
	default:
		log.Error("the run was abandoned", "error", err.Error())
		a.Metrics.session("abandoned")
	}
}

type Run struct {
	a      *Agent
	claim  *Claimed
	ids    api.IDs
	log    *slog.Logger
	st     State
	static Static
	idx    toolIndex
	cat    api.Catalog
}

func (r *Run) State() State { return r.st }

func (r *Run) IDs() api.IDs { return r.ids }

// Execute runs one claimed run to its end. It returns nil when the run was
// ended (whatever the outcome), and an error when the agent had to abandon it:
// the lease was lost, shutdown came, or the session store failed. An abandoned
// run is not ended; its lease expires and kaddie-sessions resumes it.
func (a *Agent) Execute(ctx context.Context, c *Claimed) error {
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	r := &Run{
		a: a, claim: c, ids: api.IDs{Session: c.SessionID, Run: c.RunID},
		log: a.Log.With("sessionId", c.SessionID, "runId", c.RunID),
		st:  NewState(c.SessionID, c.RunID),
	}
	r.log.Info("run claimed", "attempt", c.Attempt, "queuedBy", c.QueuedBy, "source", c.SessionSource)

	var wg sync.WaitGroup
	wg.Add(1)
	go func() { defer wg.Done(); r.heartbeats(ctx, cancel) }()
	err := r.run(ctx)
	cancel(nil)
	wg.Wait()
	if err != nil && errors.Is(context.Cause(ctx), ErrLeaseLost) {
		return ErrLeaseLost
	}
	return err
}

func (r *Run) heartbeats(ctx context.Context, cancel context.CancelCauseFunc) {
	t := time.NewTicker(r.a.cfg.HeartbeatEvery)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
			if err := r.claim.Conn.Heartbeat(ctx); err != nil {
				if agentsessions.StaleLease(err) {
					cancel(ErrLeaseLost)
					return
				}
				if ctx.Err() == nil {
					r.log.Warn("heartbeat failed", "error", err.Error())
				}
			}
		}
	}
}

func (r *Run) run(ctx context.Context) error {
	halted, err := r.halted(ctx)
	switch {
	case err != nil && ctx.Err() == nil:
		r.log.Error("kaddie-tools could not confirm the mode", "error", err.Error())
		return r.end(ctx, session.OutcomeFailed, ReasonToolsUnavailable, "The run could not start: kaddie-tools could not confirm the control mode.")
	case err != nil:
		return r.stopped(ctx)
	case halted:
		return r.endHalted(ctx)
	}

	if r.cat, err = r.catalog(ctx); err != nil {
		if ctx.Err() != nil || isHalted(err) {
			return r.abandon(ctx, err)
		}
		r.log.Error("the tool catalog could not be fetched", "error", err.Error())
		return r.end(ctx, session.OutcomeFailed, ReasonToolsUnavailable, "The run could not start: kaddie-tools did not serve its tool catalog.")
	}
	var warnings []string
	r.idx, warnings = newToolIndex(r.cat, r.a.Memory)
	for _, w := range warnings {
		r.log.Warn(w)
	}

	if intact, err := r.load(ctx); err != nil {
		return r.abandon(ctx, err)
	} else if !intact {
		return r.end(ctx, session.OutcomeFailed, "IntegrityFailed", "The run could not start: the session failed its integrity check.")
	}

	live := LiveProposals{}
	if p, err := r.a.Tools.SessionProposals(ctx, r.ids); err != nil {
		if ctx.Err() != nil || isHalted(err) {
			return r.abandon(ctx, err)
		}
		r.log.Warn("the session's proposals could not be read", "error", err.Error())
		live.Unavailable = true
	} else {
		live.Items = p.Items
	}

	_, dropped := r.idx.active(r.st.Loaded)
	if len(dropped) > 0 {
		r.log.Warn("loaded tools the catalog no longer offers were dropped", "tools", strings.Join(dropped, ","))
	}
	source := RunSource(r.st, r.claim.SessionSource)
	offer := Offer{Tools: r.idx.defs, Deferred: r.idx.deferredTools(), Notes: toolNotes(r.cat.Unavailable, dropped), Repositories: r.cat.Repositories}
	if r.static, err = NewStatic(r.a.prompts, source, offer, live, r.a.cfg); err != nil {
		return err
	}

	resumed := r.claim.Attempt > 1
	if resumed {
		if err := r.a.Resume(ctx, r); err != nil {
			return r.abandon(ctx, err)
		}
	}
	r.static.Pin = NewPin(r.st, r.static)
	if resumed || r.st.Assembled == nil {
		if err := r.assembled(ctx); err != nil {
			return r.abandon(ctx, err)
		}
	}
	r.log.Info("context assembled", "promptVersion", r.static.PromptVersion, "promptHash", r.static.PromptHash, "source", source)
	return r.loop(ctx)
}

func (r *Run) stopped(ctx context.Context) error {
	if c := context.Cause(ctx); c != nil {
		return c
	}
	return ctx.Err()
}

func (r *Run) abandon(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return r.stopped(ctx)
	}
	if isHalted(err) {
		return r.endHalted(ctx)
	}
	if agentsessions.StaleLease(err) {
		return ErrLeaseLost
	}
	return err
}

func (r *Run) halted(ctx context.Context) (bool, error) {
	var m api.Mode
	err := r.retryTools(ctx, func() (err error) { m, err = r.a.Tools.Mode(ctx, r.ids); return })
	if isHalted(err) {
		return true, nil
	}
	if err != nil {
		return false, err
	}
	r.a.Metrics.mode(m.Mode)
	switch v1alpha1.Mode(m.Mode) {
	case v1alpha1.ModeEnabled, v1alpha1.ModeExecutionPaused:
		return false, nil
	}
	return true, nil
}

func (r *Run) catalog(ctx context.Context) (cat api.Catalog, err error) {
	err = r.retryTools(ctx, func() (err error) { cat, err = r.a.Tools.Catalog(ctx, r.ids); return })
	return cat, err
}

func (r *Run) retryTools(ctx context.Context, f func() error) error {
	var err error
	for i := range toolsAttempts {
		if err = f(); err == nil || ctx.Err() != nil {
			return err
		}
		var apiErr *api.Error
		if errors.As(err, &apiErr) && !apiErr.Retryable {
			return err
		}
		if i < toolsAttempts-1 {
			_ = sleepCtx(ctx, r.a.RetryDelay<<i)
		}
	}
	return err
}

func (r *Run) load(ctx context.Context) (intact bool, err error) {
	var from uint64
	intact = true
	for {
		page, err := r.claim.Conn.ReadRun(ctx, from)
		if err != nil {
			return false, err
		}
		if page.Integrity == session.IntegrityFailed {
			intact = false
		}
		for _, raw := range page.Records {
			var rec session.Record
			if err := json.Unmarshal(raw, &rec); err != nil {
				return false, fmt.Errorf("a stored record does not parse: %w", err)
			}
			r.st = Apply(r.st, rec)
			from = rec.Seq
		}
		if !page.More || len(page.Records) == 0 {
			return intact, nil
		}
	}
}

func (r *Run) assembled(ctx context.Context) error {
	parts := RenderParts(r.st, r.static)
	d := session.ContextAssembledData{
		PromptVersion: r.static.PromptVersion, PromptHash: r.static.PromptHash,
		HeaderHash:    HeaderHash(parts.Header),
		TokenEstimate: EstimateTokens(r.st, r.static),
	}
	d.LoadedTools, _ = r.idx.active(r.st.Loaded)
	if r.st.CaseFile != nil {
		d.CaseFileVersion = r.st.CaseFile.Version
	}
	if n := len(parts.Tail); n > 0 {
		d.TailFromSeq, d.TailToSeq = parts.Tail[0].Seq, parts.Tail[n-1].Seq
	}
	return r.Append(ctx, Rec{Type: session.TypeContextAssembled, Data: d})
}

func (r *Run) Append(ctx context.Context, recs ...Rec) error {
	drafts := make([]agentwire.AppendRecord, len(recs))
	for i, rec := range recs {
		d, err := session.NewDraft(r.ids.Run, Actor, rec.Type, rec.Data)
		if err != nil {
			return fmt.Errorf("building a %s record: %w", rec.Type, err)
		}
		drafts[i] = agentwire.AppendRecord{Type: d.Type, Data: d.Data}
	}
	resp, err := r.claim.Conn.Append(ctx, drafts)
	if err != nil {
		return err
	}
	if resp.LastSeq-resp.FirstSeq+1 != uint64(len(drafts)) {
		return fmt.Errorf("kaddie-sessions stored seq %d-%d for %d records", resp.FirstSeq, resp.LastSeq, len(drafts))
	}
	ts := r.a.Now().UTC().Format(tsLayout)
	for i, d := range drafts {
		r.st = Apply(r.st, session.Record{
			V: session.SchemaVersion, Seq: resp.FirstSeq + uint64(i), TS: ts,
			Session: r.ids.Session, Run: r.ids.Run, Actor: Actor, Type: d.Type, Data: d.Data,
		})
	}
	return nil
}

func isHalted(err error) bool {
	var e *api.Error
	return errors.As(err, &e) && e.Reason == api.ReasonHalted
}

func haltedAnswer(err error) error {
	if isHalted(err) {
		return err
	}
	return nil
}

func (r *Run) endHalted(ctx context.Context) error {
	return r.end(ctx, session.OutcomeAborted, ReasonHalted, "The run was aborted: the kill switch is engaged.")
}

func (r *Run) end(ctx context.Context, outcome session.Outcome, reason, summary string) error {
	return r.finish(ctx, agentwire.EndRequest{Outcome: outcome, Reason: reason, Summary: summary})
}

func (r *Run) finish(ctx context.Context, req agentwire.EndRequest) error {
	req.Summary = truncateRunes(strings.TrimSpace(req.Summary), MaxSummaryRunes)
	if err := r.claim.Conn.EndRun(ctx, req); err != nil {
		return r.abandon(ctx, err)
	}
	r.a.Metrics.session(string(req.Outcome))
	r.log.Info("run ended", "outcome", req.Outcome, "reason", req.Reason, "waitSeconds", req.WaitSeconds, "turns", r.st.Counters.Turns, "toolCalls", r.st.Counters.ToolCalls, "inputTokens", r.st.Counters.InputTokens)
	return nil
}

func (r *Run) loop(ctx context.Context) error {
	if t := r.lastTurn(); t != nil {
		if done, err := r.endAfter(ctx, *t); done {
			return err
		}
	}
	for {
		if ctx.Err() != nil {
			return r.stopped(ctx)
		}
		halted, err := r.halted(ctx)
		switch {
		case err != nil && ctx.Err() != nil:
			return r.stopped(ctx)
		case err != nil:
			r.log.Error("kaddie-tools could not confirm the mode", "error", err.Error())
			return r.end(ctx, session.OutcomeFailed, ReasonToolsUnavailable, "The run stopped: kaddie-tools could not confirm the control mode before the next model call.")
		case halted:
			return r.endHalted(ctx)
		case contextBudget(r.st.BudgetHit):
			return r.end(ctx, session.OutcomeFailed, ReasonContextExhausted, contextExhaustedSummary)
		}

		var spent *Spent
		if r.st.BudgetHit == nil {
			if spent = r.a.cfg.Budgets.Check(r.st, r.a.Now()); spent != nil {
				if err := r.Append(ctx, Rec{Type: session.TypeBudgetHit, Data: session.BudgetHitData{Budget: spent.Budget, Limit: spent.Limit}}); err != nil {
					return r.abandon(ctx, err)
				}
			}
		}
		if stop, err := r.manageContext(ctx); stop {
			return err
		}
		wrap := r.st.BudgetHit != nil

		resp, ok, err := r.callModel(ctx)
		if err != nil {
			return err
		}
		if !ok {
			return r.end(ctx, session.OutcomeFailed, ReasonProviderError, "The run stopped: the model call failed.")
		}
		calls := r.normalize(resp.ToolCalls)
		turn := session.LLMTurn{
			Model: r.a.Provider.Model(), PromptVersion: r.static.PromptVersion, PromptHash: r.static.PromptHash,
			InputTokens: resp.Usage.InputTokens, OutputTokens: resp.Usage.OutputTokens,
			AssistantText: resp.Text, ToolCalls: calls, WrapUp: wrap,
		}
		if err := r.Append(ctx, Rec{Type: session.TypeLLMTurn, Data: turn}); err != nil {
			return r.abandon(ctx, err)
		}

		for _, c := range calls {
			if err := r.callTool(ctx, c, wrap); err != nil {
				return r.abandon(ctx, err)
			}
		}
		if done, err := r.endAfter(ctx, *r.lastTurn()); done {
			return err
		}
	}
}

func (r *Run) lastTurn() *Turn {
	if n := len(r.st.Turns); n > 0 {
		return &r.st.Turns[n-1]
	}
	return nil
}

func (r *Run) endAfter(ctx context.Context, t Turn) (done bool, err error) {
	switch {
	case t.WrapUp:
		return true, r.end(ctx, session.OutcomeCompleted, wrapReason(r.st.BudgetHit.Budget), orDefault(t.Text, "The run ended because its "+r.st.BudgetHit.Budget+" budget was spent."))
	case len(t.Calls) == 0:
		return true, r.end(ctx, session.OutcomeCompleted, ReasonDone, orDefault(t.Text, "The run ended without a summary."))
	}
	if w := t.wait(); w != nil {
		return true, r.finish(ctx, agentwire.EndRequest{
			Outcome: session.OutcomeCompleted, Reason: session.ReasonWaiting,
			Summary: orDefault(t.Text, w.waitReason()), WaitSeconds: w.Result.WaitSeconds,
		})
	}
	return false, nil
}

func orDefault(s, def string) string {
	if strings.TrimSpace(s) == "" {
		return def
	}
	return s
}

func wrapReason(budget string) string {
	switch budget {
	case BudgetTurns:
		return ReasonMaxTurns
	case BudgetToolCalls:
		return ReasonMaxToolCalls
	case BudgetInputTokens:
		return ReasonMaxInputTokens
	}
	return ReasonWallClock
}

func (r *Run) callModel(ctx context.Context) (resp llm.Response, ok bool, err error) {
	return r.complete(ctx, Render(r.st, r.static))
}

func (r *Run) complete(ctx context.Context, req llm.Request) (resp llm.Response, ok bool, err error) {
	if r.a.cfg.TranscriptLogging {
		r.log.Info("llm request", "transcript", transcript(req))
	}
	resp, err = llm.Complete(ctx, r.a.Provider, req)
	if err != nil {
		if ctx.Err() != nil {
			return resp, false, r.stopped(ctx)
		}
		r.a.Metrics.llm("error", 0, 0)
		r.log.Error("the model call failed", "error", err.Error())
		return resp, false, nil
	}
	r.a.Metrics.llm("ok", resp.Usage.InputTokens, resp.Usage.OutputTokens)
	r.log.Info("llm call", "inputTokens", resp.Usage.InputTokens, "outputTokens", resp.Usage.OutputTokens, "toolCalls", len(resp.ToolCalls), "stopReason", resp.StopReason)
	if r.a.cfg.TranscriptLogging {
		r.log.Info("llm response", "text", resp.Text, "toolCalls", describeCalls(resp.ToolCalls))
	}
	return resp, true, nil
}

func transcript(req llm.Request) string {
	var b strings.Builder
	for _, s := range req.System {
		b.WriteString("[system]\n" + s.Text + "\n")
	}
	for _, m := range req.Messages {
		for _, blk := range m.Blocks {
			switch {
			case blk.Text != nil:
				fmt.Fprintf(&b, "[%s]\n%s\n", m.Role, *blk.Text)
			case blk.ToolUse != nil:
				fmt.Fprintf(&b, "[%s tool_use %s %s]\n%s\n", m.Role, blk.ToolUse.ID, blk.ToolUse.Name, blk.ToolUse.Arguments)
			case blk.ToolResult != nil:
				fmt.Fprintf(&b, "[%s tool_result %s]\n%s\n", m.Role, blk.ToolResult.ToolUseID, blk.ToolResult.Content)
			}
		}
	}
	return b.String()
}

func describeCalls(calls []llm.ToolUse) string {
	var b strings.Builder
	for _, c := range calls {
		fmt.Fprintf(&b, "%s(%s) ", c.Name, c.Arguments)
	}
	return b.String()
}

var toolIDPattern = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)

func (r *Run) normalize(uses []llm.ToolUse) []session.ToolCallRef {
	seen := map[string]bool{}
	for _, t := range r.st.Turns {
		for _, c := range t.Calls {
			seen[c.ID] = true
		}
	}
	refs := make([]session.ToolCallRef, 0, len(uses))
	for i, u := range uses {
		id := u.ID
		if !toolIDPattern.MatchString(id) || seen[id] {
			id = fmt.Sprintf("call_t%d_%d", r.st.Counters.Turns+1, i)
			for n := 2; seen[id]; n++ {
				id = fmt.Sprintf("call_t%d_%d_%d", r.st.Counters.Turns+1, i, n)
			}
		}
		seen[id] = true
		refs = append(refs, session.ToolCallRef{ID: id, Name: cutUTF8(u.Name, maxToolNameBytes), Arguments: recordableArgs(u.Arguments)})
	}
	return refs
}

func recordableArgs(raw json.RawMessage) json.RawMessage {
	if len(bytes.TrimSpace(raw)) == 0 {
		return json.RawMessage(`{}`)
	}
	if canon, err := canonicaljson.Transform(raw); err == nil && canon[0] == '{' {
		return canon
	}
	b, _ := json.Marshal(string(raw))
	return b
}

func (r *Run) callTool(ctx context.Context, c session.ToolCallRef, wrap bool) error {
	call := newCallData(c)
	var res session.ToolResultData
	var extra []Rec
	var halted error
	entry, unloaded := r.idx.lookup(c.Name, r.st.Loaded)
	metricTool := "unknown"

	switch {
	case unloaded:
		res = refused(api.ReasonUnknownTool + ": tool " + c.Name + " is not loaded. Call " + ToolSearchTools + " to find and load it, then call it again.")
	case entry == nil:
		res = refused(fmt.Sprintf("There is no tool named %q. The tools you may call are: %s.", cutUTF8(c.Name, 64), r.toolNames()))
	case wrap && c.Name != ToolUpdateCaseFile:
		metricTool = c.Name
		res = refused("The run's budget is spent: only update_case_file can be called now, so this call was not run.")
	case !wrap && r.a.cfg.Budgets.MaxToolCalls > 0 && r.st.Counters.ToolCalls >= r.a.cfg.Budgets.MaxToolCalls:
		metricTool = c.Name
		res = refused("The run's tool-call budget is spent, so this call was not run.")
	default:
		metricTool = c.Name
		call.Tool, call.Source = entry.display, entry.source
		if err := entry.parse(c.Arguments); err != nil {
			res = refused("This call was refused: " + err.Error() + ".")
			break
		}
		if read := readProposalCall(c.Name, c.Arguments); proposalTool(c.Name) && !r.a.cfg.Budgets.ProposalAllowed(r.st.Counters, read) {
			res = refused(proposalCapRefusal(r.a.cfg.Budgets, read))
			r.a.Metrics.proposal(c.Name, "Refused", ProposalBudgetReason)
			break
		}
		var done bool
		if res, extra, done, halted = r.execute(ctx, entry, &call, c); !done {
			return r.stopped(ctx)
		}
	}
	res.CallID, res.Tool = c.ID, call.Tool
	res.Bytes = len(res.Content) + len(res.Error)
	r.a.Metrics.tool(entry, metricTool, res.Outcome)
	r.log.Info("tool call", "tool", call.Tool, "outcome", res.Outcome, "bytes", res.Bytes)

	recs := []Rec{{Type: session.TypeToolCall, Data: call}}
	recs = append(recs, extra...)
	recs = append(recs, Rec{Type: session.TypeToolResult, Data: res})
	if err := r.Append(ctx, recs...); err != nil {
		return err
	}
	return halted
}

func newCallData(c session.ToolCallRef) session.ToolCallData {
	return session.ToolCallData{
		CallID: c.ID, Tool: cutUTF8(c.Name, maxToolNameBytes), Arguments: c.Arguments,
		Namespaces: []string{}, Objects: []session.ObjectRef{},
	}
}

func (r *Run) toolNames() string {
	offered := OfferedTools(r.st, r.static)
	names := make([]string, len(offered))
	for i, d := range offered {
		names[i] = d.Name
	}
	return strings.Join(names, ", ")
}

func refused(msg string) session.ToolResultData {
	return session.ToolResultData{Outcome: session.ToolOutcomeRefused, Error: msg}
}

func (r *Run) execute(ctx context.Context, e *toolEntry, call *session.ToolCallData, c session.ToolCallRef) (res session.ToolResultData, extra []Rec, done bool, halted error) {
	if e.memory != nil {
		out, err := e.memory.Run(ctx, MemoryEnv{State: r.st, Read: r.claim.Conn.ReadRun}, c.Arguments)
		if ctx.Err() != nil {
			return res, nil, false, nil
		}
		if err != nil {
			return session.ToolResultData{Outcome: session.ToolOutcomeError, Error: cutUTF8(err.Error(), maxToolErrorMessage)}, nil, true, nil
		}
		return session.ToolResultData{Outcome: session.ToolOutcomeOk, Content: out.Content, Loaded: out.Loaded, WaitSeconds: out.WaitSeconds}, out.Records, true, nil
	}

	args := c.Arguments
	if len(args) == 0 {
		args = json.RawMessage(`{}`)
	}
	out, cerr := r.a.Tools.Call(ctx, r.ids, e.def.Name, args)
	if ctx.Err() != nil {
		return res, nil, false, nil
	}
	if cerr != nil {
		halted = haltedAnswer(cerr)
		if proposalTool(e.def.Name) {
			if halted == nil {
				var ok bool
				if res, extra, ok, halted = r.reconcileProposal(ctx, cerr); ok {
					r.a.Metrics.proposal(e.def.Name, "Created", "")
					return res, extra, true, nil
				}
			}
			r.a.Metrics.proposalFailed(e.def.Name, cerr)
		}
		return session.ToolResultData{Outcome: session.ToolOutcomeError, Error: toolError(cerr)}, nil, true, halted
	}
	if out.Source != "" {
		call.Source = out.Source
	}
	if out.Tool != "" && e.display == "" {
		call.Tool = out.Tool
	}
	call.Namespaces = nonNil(out.Namespaces)
	call.ClusterWide = out.ClusterWide
	call.Objects = nonNilObjects(out.Objects)
	if out.ContentType == api.ContentTypeProposalCreated {
		res, extra := proposalRecords(out)
		r.a.Metrics.proposal(e.def.Name, "Created", "")
		r.a.Metrics.highRisk(highRiskReason(out))
		return res, extra, true, nil
	}
	return session.ToolResultData{
		Outcome: session.ToolOutcomeOk, Content: out.Content,
		Truncated: out.Truncated, OmittedBytes: out.OmittedBytes,
	}, nil, true, nil
}

func toolError(err error) string {
	var apiErr *api.Error
	if errors.As(err, &apiErr) {
		return cutUTF8(apiErr.Reason+": "+apiErr.Message, maxToolErrorMessage)
	}
	return cutUTF8("kaddie-tools could not be reached: "+err.Error(), maxToolErrorMessage)
}

func nonNil(s []string) []string {
	if s == nil {
		return []string{}
	}
	return s
}

func nonNilObjects(o []session.ObjectRef) []session.ObjectRef {
	if o == nil {
		return []session.ObjectRef{}
	}
	return o
}
