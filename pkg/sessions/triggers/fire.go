package triggers

import (
	"errors"
	"strconv"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// fireReq is one match asking its instance to fire.
type fireReq struct {
	id      string
	subject trigger.Subject
	sig     trigger.Signal
	// resume and sessionID are set for resume: ProposalSession.
	resume    bool
	sessionID string
}

// outcome is what a fire did: nothing special (fired, or already firing), or
// the reason it started nothing.
type outcome struct{ suppressed trigger.Suppression }

// fire applies the decision order of Session Store §15.5 after the kill
// switch: instance lookup, InstanceLimit, already firing, cooldown, then
// Shadow (record) or Active (start or resume), then the instance write.
func (e *Evaluator) fire(ts *tstate, r fireReq, now time.Time) outcome {
	in, err := e.instance(r.id)
	if err != nil {
		e.log.Warn("cannot read trigger instance", "trigger", ts.name, "instance", r.id, "error", err.Error())
		return outcome{}
	}
	if in == nil && e.idx.count(ts.uid, ts.mode) >= e.cfg.MaxInstancesPerTrigger {
		return outcome{trigger.SuppressInstanceLimit}
	}
	switch trigger.Decide(in, ts.comp.Cooldown, now) {
	case trigger.AlreadyFiring:
		return outcome{}
	case trigger.CoolingDown:
		return outcome{trigger.SuppressCooldown}
	}
	base := trigger.Instance{
		ID: r.id, Trigger: ts.name, TriggerUID: ts.uid, Mode: ts.mode,
		Source: ts.comp.Source, Subject: r.subject,
	}
	if in != nil {
		base = *in
	}
	fire := base.CountFired + 1
	sig := r.sig
	sig.TriggerInstance, sig.Fire, sig.Mode = r.id, fire, ts.mode
	raw := sig.JSON()

	if ts.mode == v1alpha1.TriggerModeActive {
		if why := e.startOrResume(ts, r, fire, raw); why != "" {
			return outcome{why}
		}
	}
	e.put(base.Fired(now, raw))
	ts.counters.fired++
	last := now
	ts.counters.lastFired = &last
	ts.status.dirty = true
	e.cfg.Metrics.fired(ts.name, ts.mode)
	return outcome{}
}

func (e *Evaluator) startOrResume(ts *tstate, r fireReq, fire int, raw []byte) trigger.Suppression {
	var err error
	if r.resume {
		if r.sessionID == "" {
			return trigger.SuppressSessionGone
		}
		err = e.cfg.Sessions.Resume(e.ctx, r.sessionID, ts.name, r.id, fire, raw)
	} else {
		err = e.cfg.Sessions.Start(e.ctx, ts.name, r.id, fire, raw)
	}
	switch {
	case err == nil:
		return ""
	case errors.Is(err, ErrHalted):
		return trigger.SuppressHalted
	case errors.Is(err, ErrBudget):
		return trigger.SuppressBudget
	case errors.Is(err, ErrSessionGone):
		return trigger.SuppressSessionGone
	}
	e.log.Warn("trigger session was not started", "trigger", ts.name, "instance", r.id, "fire", strconv.Itoa(fire), "error", err.Error())
	return trigger.SuppressHalted
}

func (e *Evaluator) count(ts *tstate, reason trigger.Suppression) {
	ts.counters.suppressed[reason]++
	ts.status.dirty = true
	e.cfg.Metrics.suppressed(ts.name, reason)
}

// clearInstance writes currentlyFiring: false for an instance that is
// firing, and nothing else.
func (e *Evaluator) clearInstance(id string) {
	in := e.idx.firing(id)
	if in == nil || !e.running() {
		return
	}
	e.put(in.Cleared())
}
