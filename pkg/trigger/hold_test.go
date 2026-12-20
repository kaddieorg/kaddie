package trigger_test

import (
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/trigger"
)

func TestHoldsKeepTheFirstTimeAndResetOnAFlap(t *testing.T) {
	var h trigger.Holds
	k := trigger.HoldKey{Trigger: "t", Object: "o"}
	t0 := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	if since, ok := h.Observe(k, true, t0); !ok || !since.Equal(t0) {
		t.Fatalf("first true: %v %v", since, ok)
	}
	if since, ok := h.Observe(k, true, t0.Add(time.Minute)); !ok || !since.Equal(t0) {
		t.Fatalf("still true keeps the first time: %v %v", since, ok)
	}
	if _, ok := h.Observe(k, false, t0.Add(2*time.Minute)); ok {
		t.Fatal("false must clear the hold")
	}
	if since, _ := h.Observe(k, true, t0.Add(3*time.Minute)); !since.Equal(t0.Add(3 * time.Minute)) {
		t.Fatalf("a flap restarts the hold, got %v", since)
	}
}

func TestHoldsForget(t *testing.T) {
	var h trigger.Holds
	now := time.Now()
	a, b, other := trigger.HoldKey{Trigger: "t", Object: "a"}, trigger.HoldKey{Trigger: "t", Object: "b"}, trigger.HoldKey{Trigger: "u", Object: "a"}
	h.Observe(a, true, now)
	h.Observe(b, true, now)
	h.Observe(other, true, now)
	h.Forget(a)
	h.ForgetTrigger("t")
	later := now.Add(time.Hour)
	if since, _ := h.Observe(a, true, later); !since.Equal(later) {
		t.Fatal("Forget kept a hold")
	}
	if since, _ := h.Observe(b, true, later); !since.Equal(later) {
		t.Fatal("ForgetTrigger kept a hold")
	}
	if since, _ := h.Observe(other, true, later); !since.Equal(now) {
		t.Fatal("ForgetTrigger dropped another trigger's hold")
	}
}
