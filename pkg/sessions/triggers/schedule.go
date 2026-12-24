package triggers

import (
	"time"

	"github.com/kaddieorg/kaddie/pkg/trigger"
)

const maxScheduleLateness = 60 * time.Second

func (e *Evaluator) tickSchedule(ts *tstate, now time.Time, running bool) {
	if ts.next.IsZero() || now.Before(ts.next) {
		return
	}
	due := ts.next
	ts.next = ts.comp.Schedule.Next(now)
	if !running {
		return
	}
	if now.Sub(due) > maxScheduleLateness {
		e.cfg.Metrics.evaluated(ts.name, EvaluationNotMatched)
		return
	}
	e.cfg.Metrics.evaluated(ts.name, EvaluationMatched)
	id := trigger.InstanceID(ts.name, ts.uid, ts.mode, trigger.Subject{})
	if in := e.instance(id); in != nil && in.LastFired != nil && !due.After(*in.LastFired) {
		return
	}
	if o := e.fire(ts, fireReq{id: id, sig: trigger.Signal{Trigger: ts.name, Goal: ts.spec.Session.Goal, MatchedAt: due}}, now); o.suppressed != "" {
		e.count(ts, o.suppressed)
	}
}
