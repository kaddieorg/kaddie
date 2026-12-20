package triggers

import (
	"time"

	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// scheduleWindow is how long after a scheduled time it may still fire.
const scheduleWindow = 60 * time.Second

// tickSchedule fires a schedule trigger whose time has come. A time more
// than a minute late (no leader, or the kill switch was on) is skipped, never
// caught up, and a time at or before the instance's lastFired never fires.
func (e *Evaluator) tickSchedule(ts *tstate, now time.Time, running bool) {
	if ts.next.IsZero() || now.Before(ts.next) {
		return
	}
	due := ts.next
	ts.next = ts.comp.Schedule.Next(now)
	if !running || now.Sub(due) > scheduleWindow {
		return
	}
	id := trigger.InstanceID(ts.name, ts.uid, ts.mode, trigger.Subject{})
	if in, err := e.instance(id); err != nil {
		return
	} else if in != nil && in.LastFired != nil && !due.After(*in.LastFired) {
		return
	}
	if o := e.fire(ts, fireReq{id: id, sig: trigger.Signal{Trigger: ts.name, Goal: ts.spec.Session.Goal, MatchedAt: due}}, now); o.suppressed != "" {
		e.count(ts, o.suppressed)
	}
}
