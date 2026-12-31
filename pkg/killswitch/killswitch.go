// Package killswitch reads SREConfig/default for every component that obeys
// the kill switch (base §8.1, Session Store §12.1). A watch delivers changes
// at once; before each decision that the mode governs, a confirmation older
// than MaxAge is renewed with one shared live GET. A missing or unreadable
// object is Halted.
package killswitch

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// DefaultMaxAge is how stale the last confirmation may be before a decision
// re-reads the object (Session Store §12.1).
const DefaultMaxAge = 5 * time.Second

const (
	watchBackoff = time.Second
	readTimeout  = 5 * time.Second
)

// Config configures a Switch.
type Config struct {
	Client client.WithWatch
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// MaxAge defaults to DefaultMaxAge.
	MaxAge time.Duration
	// OnChange is called after the effective mode changes, outside any lock.
	OnChange func()
	Mode     *prometheus.GaugeVec
	// Paused is 1 while the last read found triggersPaused true. It says
	// nothing about the mode, which also stops triggers when Halted.
	Paused prometheus.Gauge
	Logger *slog.Logger
}

// NewModeGauge returns kaddie_control_mode{mode}: 1 for the current mode.
func NewModeGauge() *prometheus.GaugeVec {
	return prometheus.NewGaugeVec(prometheus.GaugeOpts{
		Name: "kaddie_control_mode",
		Help: "1 for the current control mode (a missing SREConfig reads as Halted).",
	}, []string{"mode"})
}

type Switch struct {
	cfg Config
	log *slog.Logger

	mu          sync.Mutex
	mode        v1alpha1.Mode
	paused      bool
	known       bool
	confirmedAt time.Time
	flight      *flight
}

type flight struct {
	done chan struct{}
	err  error
}

func New(cfg Config) *Switch {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.MaxAge <= 0 {
		cfg.MaxAge = DefaultMaxAge
	}
	log := cfg.Logger
	if log == nil {
		log = slog.Default()
	}
	s := &Switch{cfg: cfg, log: log}
	s.mode = v1alpha1.ModeHalted
	s.publishGauge(s.mode)
	return s
}

// Effective is the mode that cfg stands for. nil is a missing SREConfig.
func Effective(cfg *v1alpha1.SREConfig) v1alpha1.Mode {
	if cfg == nil {
		return v1alpha1.ModeHalted
	}
	switch cfg.Spec.Mode {
	case v1alpha1.ModeEnabled, v1alpha1.ModeExecutionPaused:
		return cfg.Spec.Mode
	}
	return v1alpha1.ModeHalted
}

// Mode returns the effective mode, re-reading the object first when the last
// confirmation is older than MaxAge. A read that fails leaves Halted. A
// caller whose ctx ends while it waits gets Halted with ctx's error, and the
// shared read goes on for everyone else.
func (s *Switch) Mode(ctx context.Context) (v1alpha1.Mode, error) {
	m, _, err := s.State(ctx)
	return m, err
}

// TriggersRunning reports whether the trigger evaluator may run; a failed read answers false.
func (s *Switch) TriggersRunning(ctx context.Context) bool {
	m, paused, err := s.State(ctx)
	return err == nil && m != v1alpha1.ModeHalted && !paused
}

// State is Mode and the triggersPaused flag, read together.
func (s *Switch) State(ctx context.Context) (v1alpha1.Mode, bool, error) {
	s.mu.Lock()
	fresh := s.known && s.cfg.Now().Sub(s.confirmedAt) <= s.cfg.MaxAge
	s.mu.Unlock()
	if !fresh {
		if err := s.Refresh(ctx); err != nil {
			return v1alpha1.ModeHalted, true, err
		}
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.mode, s.paused, nil
}

// Halted implements queue.ModeSource. The error says the live read failed;
// the answer is then true.
func (s *Switch) Halted(ctx context.Context) (bool, error) {
	m, err := s.Mode(ctx)
	return m == v1alpha1.ModeHalted, err
}

// Refresh reads SREConfig/default now. Concurrent callers share one GET,
// which runs detached from all of them under its own timeout: each caller
// stops waiting when its ctx ends, and that never decides the GET's result.
func (s *Switch) Refresh(ctx context.Context) error {
	s.mu.Lock()
	f := s.flight
	if f == nil {
		f = &flight{done: make(chan struct{})}
		s.flight = f
		go s.fly(context.WithoutCancel(ctx), f)
	}
	s.mu.Unlock()
	select {
	case <-f.done:
		return f.err
	case <-ctx.Done():
		return ctx.Err()
	}
}

func (s *Switch) fly(ctx context.Context, f *flight) {
	ctx, cancel := context.WithTimeout(ctx, readTimeout)
	defer cancel()
	f.err = s.read(ctx)
	s.mu.Lock()
	s.flight = nil
	s.mu.Unlock()
	close(f.done)
}

func (s *Switch) read(ctx context.Context) error {
	var cfg v1alpha1.SREConfig
	err := s.cfg.Client.Get(ctx, client.ObjectKey{Name: v1alpha1.SREConfigName}, &cfg)
	switch {
	case err == nil:
		s.observe(&cfg, true)
		return nil
	case apierrors.IsNotFound(err):
		s.observe(nil, true)
		return nil
	}
	s.observe(nil, false)
	return err
}

func (s *Switch) observe(cfg *v1alpha1.SREConfig, confirmed bool) {
	s.mu.Lock()
	if confirmed {
		s.confirmedAt = s.cfg.Now()
		s.known = true
	} else {
		s.known = false
	}
	changed := s.setLocked(Effective(cfg), cfg != nil && cfg.Spec.TriggersPaused)
	s.mu.Unlock()
	if changed && s.cfg.OnChange != nil {
		s.cfg.OnChange()
	}
}

func (s *Switch) setLocked(m v1alpha1.Mode, paused bool) bool {
	if s.mode == m && s.paused == paused {
		return false
	}
	prev, prevPaused := s.mode, s.paused
	s.mode, s.paused = m, paused
	if prev != m {
		s.publishGauge(m)
		s.log.Info("control mode changed", "from", string(prev), "to", string(m))
	}
	if prevPaused != paused {
		if s.cfg.Paused != nil {
			v := 0.0
			if paused {
				v = 1
			}
			s.cfg.Paused.Set(v)
		}
		s.log.Info("triggersPaused changed", "from", prevPaused, "to", paused)
	}
	return true
}

func (s *Switch) publishGauge(m v1alpha1.Mode) {
	if s.cfg.Mode == nil {
		return
	}
	for _, mode := range []v1alpha1.Mode{v1alpha1.ModeEnabled, v1alpha1.ModeExecutionPaused, v1alpha1.ModeHalted} {
		v := 0.0
		if mode == m {
			v = 1
		}
		s.cfg.Mode.WithLabelValues(string(mode)).Set(v)
	}
}

// Watch follows SREConfig/default until ctx ends, so a change takes effect
// without waiting for the next live read. A broken watch leaves the object
// unconfirmed (the next decision re-reads it) and is reopened after a pause.
func (s *Switch) Watch(ctx context.Context) {
	for ctx.Err() == nil {
		if err := s.watchOnce(ctx); err != nil && ctx.Err() == nil {
			s.log.Warn("control mode watch ended", "error", err)
			s.observe(nil, false)
		}
		select {
		case <-ctx.Done():
		case <-time.After(watchBackoff):
		}
	}
}

// watchOnce opens the watch before it reads the object, so a change made
// between the two arrives as an event instead of being lost until the next
// watch.
func (s *Switch) watchOnce(ctx context.Context) error {
	w, err := s.cfg.Client.Watch(ctx, &v1alpha1.SREConfigList{})
	if err != nil {
		return err
	}
	defer w.Stop()
	if err := s.Refresh(ctx); err != nil {
		return err
	}
	for {
		select {
		case <-ctx.Done():
			return nil
		case ev, ok := <-w.ResultChan():
			if !ok {
				return errors.New("watch channel closed")
			}
			cfg, isCfg := ev.Object.(*v1alpha1.SREConfig)
			if !isCfg || cfg.Name != v1alpha1.SREConfigName {
				if ev.Type == watch.Error {
					return apierrors.FromObject(ev.Object)
				}
				continue
			}
			if ev.Type == watch.Deleted {
				s.observe(nil, true)
				continue
			}
			s.observe(cfg, true)
		}
	}
}
