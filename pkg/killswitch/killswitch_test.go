package killswitch_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/killswitch"
)

type clock struct {
	mu sync.Mutex
	t  time.Time
}

func (c *clock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.t
}

func (c *clock) Advance(d time.Duration) {
	c.mu.Lock()
	c.t = c.t.Add(d)
	c.mu.Unlock()
}

type rig struct {
	sw    *killswitch.Switch
	kube  client.WithWatch
	clock *clock
	gets  atomic.Int32
	fail  atomic.Bool
	block chan struct{}
	// afterGet, when set, runs once right after a GET returns.
	afterGet func(client.WithWatch)
	once     sync.Once
	wakes    atomic.Int32
	gauge    *prometheus.GaugeVec
}

func newRig(t *testing.T, mode v1alpha1.Mode) *rig {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	r := &rig{clock: &clock{t: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)}}
	b := fake.NewClientBuilder().WithScheme(scheme).WithInterceptorFuncs(interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			r.gets.Add(1)
			if r.block != nil {
				select {
				case <-r.block:
				case <-ctx.Done():
					return ctx.Err()
				}
			}
			if r.fail.Load() {
				return errors.New("apiserver unreachable")
			}
			err := c.Get(ctx, key, obj, opts...)
			if r.afterGet != nil {
				r.once.Do(func() { r.afterGet(c) })
			}
			return err
		},
	})
	if mode != "" {
		b = b.WithObjects(&v1alpha1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}, Spec: v1alpha1.SREConfigSpec{Mode: mode}})
	}
	r.kube = b.Build()
	r.gauge = killswitch.NewModeGauge()
	r.sw = killswitch.New(killswitch.Config{
		Client: r.kube, Now: r.clock.Now, OnChange: func() { r.wakes.Add(1) }, Mode: r.gauge,
		Logger: slog.New(slog.NewTextHandler(io.Discard, nil)),
	})
	return r
}

func (r *rig) setMode(t *testing.T, m v1alpha1.Mode) {
	t.Helper()
	var cfg v1alpha1.SREConfig
	if err := r.kube.Get(context.Background(), client.ObjectKey{Name: "default"}, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Spec.Mode = m
	if err := r.kube.Update(context.Background(), &cfg); err != nil {
		t.Fatal(err)
	}
}

func halted(t *testing.T, r *rig) bool {
	t.Helper()
	h, err := r.sw.Halted(context.Background())
	if err != nil {
		t.Fatalf("Halted: %v", err)
	}
	return h
}

func TestHalted_ModeTable(t *testing.T) {
	for _, tc := range []struct {
		mode v1alpha1.Mode
		want bool
	}{
		{v1alpha1.ModeEnabled, false},
		{v1alpha1.ModeExecutionPaused, false},
		{v1alpha1.ModeHalted, true},
		{"Bogus", true},
	} {
		t.Run(string(tc.mode), func(t *testing.T) {
			r := newRig(t, tc.mode)
			if got := halted(t, r); got != tc.want {
				t.Fatalf("Halted = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHalted_MissingObjectIsHalted(t *testing.T) {
	r := newRig(t, "")
	if !halted(t, r) {
		t.Fatal("a missing SREConfig must read as Halted")
	}
}

func TestHalted_UnreadableIsHaltedWithError(t *testing.T) {
	r := newRig(t, v1alpha1.ModeEnabled)
	if halted(t, r) {
		t.Fatal("Enabled read as Halted")
	}
	r.fail.Store(true)
	r.clock.Advance(6 * time.Second)
	h, err := r.sw.Halted(context.Background())
	if !h || err == nil {
		t.Fatalf("Halted = %v, %v; want true with the read error", h, err)
	}
}

func TestHalted_RereadsOnlyWhenConfirmationIsOlderThanFiveSeconds(t *testing.T) {
	r := newRig(t, v1alpha1.ModeEnabled)
	halted(t, r)
	r.setMode(t, v1alpha1.ModeHalted)
	base := r.gets.Load()

	r.clock.Advance(4900 * time.Millisecond)
	if halted(t, r) || r.gets.Load() != base {
		t.Fatalf("within 5 s the cached mode answers without a GET (gets %d, base %d)", r.gets.Load(), base)
	}
	r.clock.Advance(200 * time.Millisecond)
	if !halted(t, r) || r.gets.Load() != base+1 {
		t.Fatalf("past 5 s one live GET must find Halted (gets %d, base %d)", r.gets.Load(), base)
	}
}

func TestHalted_StaleCallersShareOneGet(t *testing.T) {
	r := newRig(t, v1alpha1.ModeEnabled)
	halted(t, r)
	r.setMode(t, v1alpha1.ModeHalted)
	r.clock.Advance(time.Minute)
	base := r.gets.Load()
	r.block = make(chan struct{})

	var wg sync.WaitGroup
	results := make(chan bool, 20)
	for range 20 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			h, _ := r.sw.Halted(context.Background())
			results <- h
		}()
	}
	time.Sleep(100 * time.Millisecond)
	close(r.block)
	wg.Wait()
	close(results)
	for h := range results {
		if !h {
			t.Fatal("a caller saw the stale Enabled mode")
		}
	}
	if n := r.gets.Load() - base; n != 1 {
		t.Fatalf("%d GETs for 20 concurrent stale callers, want 1", n)
	}
}

func TestHalted_ACancelledCallerLeavesTheSharedGetToTheOthers(t *testing.T) {
	r := newRig(t, v1alpha1.ModeEnabled)
	halted(t, r)
	r.clock.Advance(6 * time.Second)
	base := r.gets.Load()
	r.block = make(chan struct{})

	type answer struct {
		halted bool
		err    error
	}
	ask := func(ctx context.Context) <-chan answer {
		c := make(chan answer, 1)
		go func() { h, err := r.sw.Halted(ctx); c <- answer{h, err} }()
		return c
	}
	reqCtx, cancelReq := context.WithCancel(context.Background())
	request := ask(reqCtx)
	for r.gets.Load() == base {
		time.Sleep(time.Millisecond)
	}
	sweep := ask(context.Background())
	time.Sleep(50 * time.Millisecond)

	cancelReq()
	select {
	case a := <-request:
		if !a.halted || !errors.Is(a.err, context.Canceled) {
			t.Fatalf("cancelled caller: halted %v, err %v", a.halted, a.err)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled caller kept waiting for the GET")
	}
	close(r.block)
	if a := <-sweep; a.halted || a.err != nil {
		t.Fatalf("the other caller saw halted %v, err %v; SREConfig says Enabled", a.halted, a.err)
	}
	if halted(t, r) || r.gets.Load() != base+1 {
		t.Fatalf("after the shared GET: gets %d, want %d", r.gets.Load(), base+1)
	}
}

func TestWatch_ChangeTakesEffectAtOnceAndWakes(t *testing.T) {
	r := newRig(t, v1alpha1.ModeEnabled)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.sw.Watch(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })

	waitFor(t, func() bool { return testutil.ToFloat64(modeGauge(r, "Enabled")) == 1 })
	wakes := r.wakes.Load()
	r.setMode(t, v1alpha1.ModeHalted)
	waitFor(t, func() bool { return r.wakes.Load() > wakes })

	r.gets.Store(0)
	if !halted(t, r) || r.gets.Load() != 0 {
		t.Fatalf("a watched change must apply without a live GET (gets %d)", r.gets.Load())
	}
	if testutil.ToFloat64(modeGauge(r, "Halted")) != 1 || testutil.ToFloat64(modeGauge(r, "Enabled")) != 0 {
		t.Fatal("kaddie_control_mode does not show Halted")
	}
}

func TestWatch_DeletedObjectIsHalted(t *testing.T) {
	r := newRig(t, v1alpha1.ModeEnabled)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.sw.Watch(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, func() bool { return testutil.ToFloat64(modeGauge(r, "Enabled")) == 1 })

	if err := r.kube.Delete(ctx, &v1alpha1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}}); err != nil {
		t.Fatal(err)
	}
	waitFor(t, func() bool { return testutil.ToFloat64(modeGauge(r, "Halted")) == 1 })
}

func TestWatch_AChangeRightAfterTheReadIsNotLost(t *testing.T) {
	r := newRig(t, v1alpha1.ModeEnabled)
	r.afterGet = func(c client.WithWatch) {
		cfg := &v1alpha1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}}
		if err := c.Patch(context.Background(), cfg, client.RawPatch(types.MergePatchType, []byte(`{"spec":{"mode":"Halted"}}`))); err != nil {
			t.Error(err)
		}
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.sw.Watch(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	// The switch starts Halted: the read moves it to Enabled, the event back.
	waitFor(t, func() bool { return r.wakes.Load() >= 2 && testutil.ToFloat64(modeGauge(r, "Halted")) == 1 })
}

func modeGauge(r *rig, mode string) prometheus.Collector { return r.gauge.WithLabelValues(mode) }

func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("condition not reached")
}

func TestTriggersRunning_FollowsModeAndTriggersPausedAndWakesOnTheFlag(t *testing.T) {
	r := newRig(t, v1alpha1.ModeEnabled)
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { r.sw.Watch(ctx); close(done) }()
	t.Cleanup(func() { cancel(); <-done })
	waitFor(t, func() bool { return testutil.ToFloat64(modeGauge(r, "Enabled")) == 1 })

	if !r.sw.TriggersRunning(ctx) {
		t.Fatal("Enabled with triggersPaused unset must run triggers")
	}
	setPaused := func(paused bool) {
		var cfg v1alpha1.SREConfig
		if err := r.kube.Get(ctx, client.ObjectKey{Name: "default"}, &cfg); err != nil {
			t.Fatal(err)
		}
		cfg.Spec.TriggersPaused = paused
		if err := r.kube.Update(ctx, &cfg); err != nil {
			t.Fatal(err)
		}
	}
	wakes := r.wakes.Load()
	setPaused(true)
	waitFor(t, func() bool { return r.wakes.Load() > wakes })
	if r.sw.TriggersRunning(ctx) {
		t.Fatal("triggersPaused must stop triggers")
	}
	if halted(t, r) {
		t.Fatal("triggersPaused must not halt humans or the agent")
	}
	wakes = r.wakes.Load()
	setPaused(false)
	waitFor(t, func() bool { return r.wakes.Load() > wakes })
	if !r.sw.TriggersRunning(ctx) {
		t.Fatal("clearing triggersPaused resumes triggers")
	}
	r.setMode(t, v1alpha1.ModeHalted)
	waitFor(t, func() bool { return !r.sw.TriggersRunning(ctx) })
}

func TestPausedGauge_FollowsTriggersPausedAndNotTheMode(t *testing.T) {
	r := newRig(t, v1alpha1.ModeEnabled)
	paused := prometheus.NewGauge(prometheus.GaugeOpts{Name: "paused"})
	sw := killswitch.New(killswitch.Config{Client: r.kube, Paused: paused, Logger: slog.New(slog.DiscardHandler)})
	ctx := context.Background()
	read := func(edit func(*v1alpha1.SREConfigSpec)) float64 {
		t.Helper()
		var cfg v1alpha1.SREConfig
		if err := r.kube.Get(ctx, client.ObjectKey{Name: "default"}, &cfg); err != nil {
			t.Fatal(err)
		}
		edit(&cfg.Spec)
		if err := r.kube.Update(ctx, &cfg); err != nil {
			t.Fatal(err)
		}
		if err := sw.Refresh(ctx); err != nil {
			t.Fatal(err)
		}
		return testutil.ToFloat64(paused)
	}
	if got := read(func(s *v1alpha1.SREConfigSpec) { s.Mode = v1alpha1.ModeHalted }); got != 0 {
		t.Errorf("Halted without triggersPaused reads %v, want 0", got)
	}
	if got := read(func(s *v1alpha1.SREConfigSpec) { s.Mode, s.TriggersPaused = v1alpha1.ModeEnabled, true }); got != 1 {
		t.Errorf("triggersPaused reads %v, want 1", got)
	}
	if got := read(func(s *v1alpha1.SREConfigSpec) { s.TriggersPaused = false }); got != 0 {
		t.Errorf("cleared triggersPaused reads %v, want 0", got)
	}
}
