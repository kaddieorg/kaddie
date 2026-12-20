package trigger

import (
	"time"

	"k8s.io/apimachinery/pkg/types"
)

// HoldKey is one (trigger, object) pair whose `for` is being tracked.
type HoldKey struct {
	Trigger types.UID
	Object  types.UID
}

// Holds tracks, in memory only, since when each object's condition has held
// (Session Store §15.2). It is not safe for concurrent use; the evaluator's
// loop owns it.
type Holds struct{ since map[HoldKey]time.Time }

// Observe records one evaluation. A true result keeps the first time it was
// seen true; a false one clears the hold, so a flap restarts the count.
func (h *Holds) Observe(k HoldKey, held bool, now time.Time) (since time.Time, holding bool) {
	if !held {
		delete(h.since, k)
		return time.Time{}, false
	}
	if h.since == nil {
		h.since = map[HoldKey]time.Time{}
	}
	if t, ok := h.since[k]; ok {
		return t, true
	}
	h.since[k] = now
	return now, true
}

// Forget drops one hold, for a deleted object.
func (h *Holds) Forget(k HoldKey) { delete(h.since, k) }

// ForgetTrigger drops every hold of one trigger.
func (h *Holds) ForgetTrigger(uid types.UID) {
	for k := range h.since {
		if k.Trigger == uid {
			delete(h.since, k)
		}
	}
}
