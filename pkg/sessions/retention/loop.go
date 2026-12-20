package retention

import (
	"context"
	"errors"
	"log/slog"
	"time"

	"github.com/prometheus/client_golang/prometheus"
)

// DefaultInterval is proposalRetention.interval's default.
const DefaultInterval = 15 * time.Minute

// NewLastRunGauge returns kaddie_sessions_retention_last_run_timestamp_seconds.
// The caller registers it.
func NewLastRunGauge() prometheus.Gauge {
	return prometheus.NewGauge(prometheus.GaugeOpts{
		Name: "kaddie_sessions_retention_last_run_timestamp_seconds",
		Help: "Unix time at which the last retention pass completed.",
	})
}

// InstancePruner deletes the trigger instances retention no longer keeps.
type InstancePruner interface {
	PruneInstances(ctx context.Context, now time.Time) (int, error)
}

// Loop is the one retention loop of the leader (Session Store §14): every
// Interval it runs the session pass and then the proposal pass. It does not
// look at the kill switch, so it runs in Halted too (Session Store O5).
type Loop struct {
	Sessions  *Sessions
	Proposals *Proposals
	// Instances prunes trigger instances (Session Store §15.6); nil skips it.
	Instances InstancePruner
	// Interval is proposalRetention.interval; zero or less means
	// DefaultInterval.
	Interval time.Duration
	// LastRun is set to the completion time of each pass that finished
	// without error.
	LastRun prometheus.Gauge
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	Log *slog.Logger
}

// Once runs both passes. A failing pass does not stop the other. The gauge
// moves only when both finish cleanly, so a pass that keeps failing shows as a
// stale timestamp.
func (l *Loop) Once(ctx context.Context) error {
	var errs []error
	if l.Sessions != nil {
		if _, err := l.Sessions.Run(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if l.Proposals != nil {
		if _, err := l.Proposals.Run(ctx); err != nil {
			errs = append(errs, err)
		}
	}
	if l.Instances != nil {
		now := time.Now
		if l.Now != nil {
			now = l.Now
		}
		if _, err := l.Instances.PruneInstances(ctx, now()); err != nil {
			errs = append(errs, err)
		}
	}
	err := errors.Join(errs...)
	if err == nil && ctx.Err() == nil && l.LastRun != nil {
		now := time.Now
		if l.Now != nil {
			now = l.Now
		}
		l.LastRun.Set(float64(now().Unix()))
	}
	return err
}

// Run does a pass at once, then one every Interval, and returns when ctx ends.
// It returns only after the pass in progress has stopped.
func (l *Loop) Run(ctx context.Context) {
	log := l.Log
	if log == nil {
		log = slog.Default()
	}
	interval := l.Interval
	if interval <= 0 {
		interval = DefaultInterval
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for {
		if err := l.Once(ctx); err != nil && ctx.Err() == nil {
			log.Warn("retention pass failed, trying again next interval", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
