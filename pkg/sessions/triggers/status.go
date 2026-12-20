package triggers

import (
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

const (
	statusManager = "kaddie-sessions"
	conditionType = "Valid"
)

// FieldOwner is the field manager of sretriggers/status writes. A new leader
// finds today's counters under it (rebuildCounters).
const FieldOwner = statusManager

// counters are today's numbers of one trigger.
type counters struct {
	day        string
	fired      int64
	suppressed map[trigger.Suppression]int64
	lastFired  *time.Time
}

type statusState struct {
	dirty bool
	force bool
	at    time.Time
}

func (e *Evaluator) rollDay(now time.Time) {
	day := now.UTC().Format(time.DateOnly)
	for _, ts := range e.triggers {
		if ts.counters.day != day {
			ts.counters.day, ts.counters.fired = day, 0
			clear(ts.counters.suppressed)
			ts.status.dirty = true
		}
	}
}

// restoreCounters rebuilds today's counters from the status a previous
// leader wrote, but only when the managedFields entry of kaddie-sessions on
// the status subresource was written today (UTC): older numbers are
// yesterday's.
func (e *Evaluator) restoreCounters(ts *tstate, obj *v1alpha1.SRETrigger, now time.Time) {
	ts.counters.day = now.UTC().Format(time.DateOnly)
	if obj.Status.LastFired != nil {
		t := obj.Status.LastFired.Time
		ts.counters.lastFired = &t
	}
	for _, mf := range obj.ManagedFields {
		if mf.Manager != statusManager || mf.Subresource != "status" || mf.Time == nil || mf.Time.UTC().Format(time.DateOnly) != ts.counters.day {
			continue
		}
		if obj.Status.FiredToday != nil {
			ts.counters.fired = *obj.Status.FiredToday
		}
		for reason, n := range obj.Status.SuppressedToday {
			ts.counters.suppressed[trigger.Suppression(reason)] = n
		}
		return
	}
}

func (e *Evaluator) buildStatus(ts *tstate) v1alpha1.SRETriggerStatus {
	instances := int64(e.idx.count(ts.uid, ts.mode))
	firing := int64(len(e.idx.firingIDs(ts.uid, ts.mode)))
	fired := ts.counters.fired
	st := v1alpha1.SRETriggerStatus{Instances: &instances, FiringInstances: &firing, FiredToday: &fired}
	if t := ts.counters.lastFired; t != nil {
		mt := metav1.NewTime(t.UTC().Truncate(time.Second))
		st.LastFired = &mt
	}
	for reason, n := range ts.counters.suppressed {
		if n > 0 {
			if st.SuppressedToday == nil {
				st.SuppressedToday = map[string]int64{}
			}
			st.SuppressedToday[string(reason)] = n
		}
	}
	cond := v1alpha1.TriggerCondition{Type: conditionType, Status: "True", Reason: "Valid"}
	if ts.inv != nil {
		cond = v1alpha1.TriggerCondition{Type: conditionType, Status: "False", Reason: string(ts.inv.Reason), Message: ts.inv.Message}
	}
	st.Conditions = []v1alpha1.TriggerCondition{cond}
	return st
}

// flushStatus writes sretriggers/status at most once per statusMinInterval,
// and at once when Valid changed. A failed write (a conflict, say) is tried
// again after the interval with the object the informer delivers.
func (e *Evaluator) flushStatus(ts *tstate, now time.Time) {
	if e.cfg.Status == nil || ts.obj == nil {
		return
	}
	st := e.buildStatus(ts)
	if equality.Semantic.DeepEqual(st, ts.obj.Status) {
		ts.status.dirty, ts.status.force = false, false
		return
	}
	if !ts.status.force && now.Sub(ts.status.at) < e.cfg.StatusMinInterval {
		return
	}
	upd := ts.obj.DeepCopy()
	upd.Status = st
	ts.status.at = now
	res, err := e.cfg.Status.UpdateStatus(e.ctx, upd)
	if err != nil {
		e.log.Warn("cannot write trigger status, will retry", "trigger", ts.name, "error", err.Error())
		return
	}
	ts.obj = res
	ts.status.dirty, ts.status.force = false, false
}
