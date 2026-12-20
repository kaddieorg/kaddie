package limits_test

import (
	"context"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/limits"
)

func TestTT9_ConcurrencyWaitsForASlotThenRateLimits(t *testing.T) {
	l := limits.New(1, 100)
	release, e := l.Acquire(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	start := time.Now()
	_, e = l.Acquire(context.Background())
	if e == nil || e.Reason != api.ReasonRateLimited {
		t.Fatalf("a second call in flight: %v, want RateLimited", e)
	}
	if waited := time.Since(start); waited < limits.SlotWait-100*time.Millisecond || waited > limits.SlotWait+time.Second {
		t.Errorf("waited %v for a slot, want about %v", waited, limits.SlotWait)
	}

	go func() {
		time.Sleep(200 * time.Millisecond)
		release()
	}()
	release2, e := l.Acquire(context.Background())
	if e != nil {
		t.Fatalf("a slot freed while waiting: %v", e)
	}
	release2()
}

func TestTT9_RateLimitedCarriesSecondsUntilTheNextToken(t *testing.T) {
	l := limits.New(10, 2)
	for range 2 {
		release, e := l.Acquire(context.Background())
		if e != nil {
			t.Fatal(e)
		}
		release()
	}
	_, e := l.Acquire(context.Background())
	if e == nil || e.Reason != api.ReasonRateLimited || !e.Retryable {
		t.Fatalf("the third call in a minute: %+v, want retryable RateLimited", e)
	}
	secs, ok := e.Details["retryAfterSeconds"].(int)
	if !ok || secs < 1 || secs > 30 {
		t.Errorf("retryAfterSeconds = %v, want 1..30 at 2 calls a minute", e.Details["retryAfterSeconds"])
	}
}

func TestAcquire_RefusedCallsSpendNoToken(t *testing.T) {
	l := limits.New(1, 2)
	release, e := l.Acquire(context.Background())
	if e != nil {
		t.Fatal(e)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if _, e := l.Acquire(ctx); e == nil || e.Reason != api.ReasonTimeout {
		t.Fatalf("a call whose time ran out waiting: %v, want Timeout", e)
	}
	release()
	if _, e := l.Acquire(context.Background()); e != nil {
		t.Fatalf("the token of the refused call was spent: %v", e)
	}
}
