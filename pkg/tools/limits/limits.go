// Package limits enforces a source's maxConcurrent and callsPerMinute
// (kaddie-tools tab §10.3). Each replica holds its own Limiter per source, so
// the effective limit is replicas times the configured one (D15).
package limits

import (
	"context"
	"errors"
	"math"
	"strconv"
	"time"

	"golang.org/x/time/rate"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// SlotWait is how long a call waits for a concurrency slot.
const SlotWait = 2 * time.Second

type Limiter struct {
	slots  chan struct{}
	bucket *rate.Limiter
}

// New allows maxConcurrent calls at once and callsPerMinute calls a minute,
// through a token bucket that holds a minute's worth.
func New(maxConcurrent, callsPerMinute int) *Limiter {
	return &Limiter{
		slots:  make(chan struct{}, max(maxConcurrent, 1)),
		bucket: rate.NewLimiter(rate.Every(time.Minute/time.Duration(max(callsPerMinute, 1))), max(callsPerMinute, 1)),
	}
}

// Acquire takes a rate token, failing at once with RateLimited and
// details.retryAfterSeconds when there is none, then waits up to SlotWait for
// a concurrency slot, failing with RateLimited. release frees the slot.
func (l *Limiter) Acquire(ctx context.Context) (release func(), e *api.Error) {
	now := time.Now()
	res := l.bucket.ReserveN(now, 1)
	if delay := res.DelayFrom(now); delay > 0 {
		res.CancelAt(now)
		e := api.NewError(api.ReasonRateLimited, "the source's callsPerMinute limit is reached")
		e.Details = map[string]any{"retryAfterSeconds": int(math.Ceil(delay.Seconds()))}
		return nil, e
	}
	t := time.NewTimer(SlotWait)
	defer t.Stop()
	select {
	case l.slots <- struct{}{}:
		return func() { <-l.slots }, nil
	case <-t.C:
		res.CancelAt(now)
		return nil, api.NewError(api.ReasonRateLimited, "the source's maxConcurrent limit of "+strconv.Itoa(cap(l.slots))+" calls in flight is reached")
	case <-ctx.Done():
		res.CancelAt(now)
		if errors.Is(ctx.Err(), context.DeadlineExceeded) {
			return nil, api.NewError(api.ReasonTimeout, "the call's time ran out waiting for a concurrency slot")
		}
		return nil, api.NewError(api.ReasonRateLimited, "the call ended waiting for a concurrency slot")
	}
}
