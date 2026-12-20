package triggers

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// Defaults of the triggers section of config.yaml.
const (
	DefaultResync                 = 60 * time.Second
	DefaultStatusMinInterval      = 10 * time.Second
	DefaultMaxInstancesPerTrigger = 10000
	DefaultTickInterval           = 10 * time.Second
	inboxSize                     = 1024
)

// Config wires the evaluator. Zero durations and limits take the defaults.
type Config struct {
	Sessions  Sessions
	Store     InstanceStore
	Gate      Gate
	Discovery Discovery
	Access    Access
	Informers Informers
	Status    StatusWriter
	// Owners reads the objects owner() walks through.
	Owners trigger.ObjectGetter

	Limits                 trigger.Limits
	Resync                 time.Duration
	StatusMinInterval      time.Duration
	MaxInstancesPerTrigger int
	TickInterval           time.Duration

	WebhooksEnabled bool
	WebhookSecrets  []string

	Now     func() time.Time
	Metrics *Metrics
	Log     *slog.Logger
}

func (c *Config) defaults() {
	if c.Resync <= 0 {
		c.Resync = DefaultResync
	}
	if c.StatusMinInterval <= 0 {
		c.StatusMinInterval = DefaultStatusMinInterval
	}
	if c.MaxInstancesPerTrigger <= 0 {
		c.MaxInstancesPerTrigger = DefaultMaxInstancesPerTrigger
	}
	if c.TickInterval <= 0 {
		c.TickInterval = DefaultTickInterval
	}
	if c.Now == nil {
		c.Now = time.Now
	}
	if c.Log == nil {
		c.Log = slog.Default()
	}
}

// Evaluator is the trigger evaluator. One goroutine, started by Run, owns
// every field below the line; the methods that other goroutines call post to
// it.
type Evaluator struct {
	cfg Config
	log *slog.Logger

	in   chan func()
	done chan struct{}
	ctx  context.Context

	webhooks atomic.Pointer[map[string]WebhookTarget]

	// Owned by the loop.
	triggers       map[string]*tstate
	holds          trigger.Holds
	idx            *index
	walker         *trigger.Walker
	unwritten      map[string]trigger.Instance
	nsLabels       map[string]labels.Set
	nsUsers        int
	nsStop         func()
	nsSynced       bool
	triggersSynced bool
	lastRecheck    time.Time
}

// New returns an evaluator that has loaded nothing; call Load, then Run.
func New(cfg Config) *Evaluator {
	cfg.defaults()
	e := &Evaluator{
		cfg: cfg, log: cfg.Log,
		in: make(chan func(), inboxSize), done: make(chan struct{}),
		triggers: map[string]*tstate{}, idx: newIndex(), unwritten: map[string]trigger.Instance{},
		nsLabels: map[string]labels.Set{},
	}
	e.walker = &trigger.Walker{Getter: cfg.Owners, TTL: cfg.Resync, Now: cfg.Now}
	empty := map[string]WebhookTarget{}
	e.webhooks.Store(&empty)
	return e
}

func (e *Evaluator) now() time.Time { return e.cfg.Now() }

// Run evaluates until ctx ends. It returns after every informer it started
// has been stopped.
func (e *Evaluator) Run(ctx context.Context) {
	e.ctx = ctx
	ticker := time.NewTicker(e.cfg.TickInterval)
	defer ticker.Stop()
	defer close(e.done)
	defer e.shutdown()
	for {
		select {
		case f := <-e.in:
			f()
		case <-ticker.C:
			e.tick()
		case <-ctx.Done():
			return
		}
	}
}

func (e *Evaluator) shutdown() {
	for _, ts := range e.triggers {
		if ts.active {
			e.deactivate(ts)
		}
	}
}

func (e *Evaluator) post(ctx context.Context, f func()) error {
	select {
	case <-e.done:
		return ErrNotRunning
	default:
	}
	select {
	case e.in <- f:
		return nil
	case <-e.done:
		return ErrNotRunning
	case <-ctx.Done():
		return ctx.Err()
	}
}

func call[T any](ctx context.Context, e *Evaluator, f func() T) (T, error) {
	res := make(chan T, 1)
	var zero T
	if err := e.post(ctx, func() { res <- f() }); err != nil {
		return zero, err
	}
	select {
	case v := <-res:
		return v, nil
	case <-e.done:
		return zero, ErrNotRunning
	case <-ctx.Done():
		return zero, ctx.Err()
	}
}

// Settle returns once every event posted before it has been handled.
func (e *Evaluator) Settle(ctx context.Context) error {
	_, err := call(ctx, e, func() struct{} { return struct{}{} })
	return err
}

// Tick runs the periodic work now and waits for it: holds reaching `for`,
// schedule times, webhook expiry, sweeps and the status flush.
func (e *Evaluator) Tick(ctx context.Context) error {
	_, err := call(ctx, e, func() struct{} { e.tick(); return struct{}{} })
	return err
}

// Wake asks for the periodic work soon, without waiting. The kill switch
// calls it when the mode or triggersPaused changes, so evaluation resumes
// within seconds rather than at the next tick.
func (e *Evaluator) Wake() {
	select {
	case e.in <- e.tick:
	default:
	}
}

func (e *Evaluator) running() bool {
	return e.cfg.Gate == nil || e.cfg.Gate.TriggersRunning(e.ctx)
}

// TriggerChanged delivers an SRETrigger add or update.
func (e *Evaluator) TriggerChanged(t *v1alpha1.SRETrigger) {
	t = t.DeepCopy()
	_ = e.post(context.Background(), func() { e.onTrigger(t) })
}

// TriggerDeleted delivers an SRETrigger delete.
func (e *Evaluator) TriggerDeleted(name string, uid types.UID) {
	_ = e.post(context.Background(), func() { e.onTriggerDeleted(name, uid) })
}

// TriggersSynced says the initial SRETrigger list has been delivered, so a
// trigger the evaluator has not seen no longer exists.
func (e *Evaluator) TriggersSynced() {
	_ = e.post(context.Background(), func() { e.triggersSynced = true })
}

func normalMode(spec v1alpha1.SRETriggerSpec) v1alpha1.TriggerMode {
	if spec.Mode == "" {
		return v1alpha1.TriggerModeShadow
	}
	return spec.Mode
}

func withoutMode(s v1alpha1.SRETriggerSpec) v1alpha1.SRETriggerSpec {
	s.Mode = ""
	return s
}

func (e *Evaluator) onTrigger(obj *v1alpha1.SRETrigger) {
	ts := e.triggers[obj.Name]
	if ts != nil && ts.uid != obj.UID {
		e.removeTrigger(ts)
		ts = nil
	}
	if ts == nil {
		ts = newState(obj)
		e.triggers[obj.Name] = ts
		e.restoreCounters(ts, obj, e.now())
		e.install(ts)
		e.revalidateWebhooks(ts)
		return
	}
	ts.obj = obj
	newMode := normalMode(obj.Spec)
	switch {
	case equality.Semantic.DeepEqual(withoutMode(ts.spec), withoutMode(obj.Spec)):
		if newMode == ts.mode {
			return
		}
		ts.spec, ts.mode = obj.Spec, newMode
		e.changeMode(ts)
	default:
		path := webhookPath(ts.spec)
		e.deactivate(ts)
		ts.spec, ts.mode = obj.Spec, newMode
		ts.status.force = true
		e.install(ts)
		e.revalidateWebhooks(ts)
		if path != "" && path != webhookPath(ts.spec) {
			e.revalidatePath(path, ts)
		}
	}
}

func (e *Evaluator) onTriggerDeleted(name string, uid types.UID) {
	ts := e.triggers[name]
	if ts == nil || ts.uid != uid {
		return
	}
	e.removeTrigger(ts)
}

func (e *Evaluator) removeTrigger(ts *tstate) {
	path := webhookPath(ts.spec)
	e.deactivate(ts)
	delete(e.triggers, ts.name)
	if path != "" {
		e.revalidatePath(path, nil)
	}
}

// install compiles the spec, then checks everything else validity needs.
func (e *Evaluator) install(ts *tstate) {
	ts.comp, ts.compErr = trigger.Compile(ts.spec, e.cfg.Limits)
	ts.selector = nil
	if ts.compErr == nil && ts.spec.Watch != nil && ts.spec.Watch.NamespaceSelector != nil {
		ts.selector, ts.compErr = selectorOf(ts.spec.Watch.NamespaceSelector)
	}
	e.revalidate(ts)
}

// revalidate sets the Valid condition and starts or stops what depends on
// it (Session Store §15.1).
func (e *Evaluator) revalidate(ts *tstate) {
	inv := e.check(ts)
	changed := !ts.checked || !sameInvalid(ts.inv, inv)
	ts.inv, ts.checked = inv, true
	switch {
	case inv == nil && !ts.active:
		e.activate(ts)
	case inv != nil && ts.active:
		e.deactivate(ts)
	}
	if changed {
		ts.status.force = true
		e.publishWebhooks()
	}
}

func (e *Evaluator) invalidate(ts *tstate, err error) {
	inv := asInvalid(err)
	if inv == nil || sameInvalid(ts.inv, inv) {
		return
	}
	e.log.Warn("trigger is invalid", "trigger", ts.name, "reason", string(inv.Reason), "message", inv.Message)
	ts.inv = inv
	if ts.active {
		e.deactivate(ts)
	}
	ts.status.force = true
	e.publishWebhooks()
}

func (e *Evaluator) check(ts *tstate) *trigger.InvalidError {
	if ts.compErr != nil {
		return asInvalid(ts.compErr)
	}
	switch ts.comp.Source {
	case trigger.SourceWebhook:
		return e.checkWebhook(ts)
	case trigger.SourceWatch:
		return e.checkWatch(ts)
	}
	return nil
}

func (e *Evaluator) checkWatch(ts *tstate) *trigger.InvalidError {
	w := ts.spec.Watch
	res, err := e.cfg.Discovery.Resource(e.ctx, w.APIVersion, w.Resource)
	if err != nil {
		return &trigger.InvalidError{Reason: trigger.Unreadable, Message: "cannot discover " + w.Resource + " in " + w.APIVersion + ": " + discoveryProblem(err)}
	}
	if ok, err := e.cfg.Access.CanListWatch(e.ctx, res.GVR); err != nil || !ok {
		return unreadable(res.GVR.Resource, err)
	}
	if ts.selector != nil {
		nsGVR := schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
		if ok, err := e.cfg.Access.CanListWatch(e.ctx, nsGVR); err != nil || !ok {
			return unreadable("namespaces", err)
		}
	}
	ts.res = res
	return nil
}

func unreadable(resource string, err error) *trigger.InvalidError {
	msg := "kaddie-sessions cannot list and watch " + resource + "; add it to kaddie-agent-read"
	if err != nil {
		msg = "cannot check whether kaddie-sessions may list and watch " + resource + ": " + errText(err)
	}
	return &trigger.InvalidError{Reason: trigger.Unreadable, Message: msg}
}

func discoveryProblem(err error) string {
	if errors.Is(err, ErrNotServed) {
		return "the API server does not serve it"
	}
	return "discovery failed: " + errText(err)
}

// maxErrText bounds the error text a condition message carries.
const maxErrText = 300

func errText(err error) string {
	s := err.Error()
	if len(s) <= maxErrText {
		return s
	}
	cut := maxErrText
	for cut > 0 && !utf8.RuneStart(s[cut]) {
		cut--
	}
	return s[:cut] + "..."
}

func (e *Evaluator) activate(ts *tstate) {
	ts.active = true
	switch ts.comp.Source {
	case trigger.SourceWatch:
		e.startWatch(ts)
	case trigger.SourceSchedule:
		ts.next = ts.comp.Schedule.Next(e.now())
	case trigger.SourceWebhook:
		e.publishWebhooks()
	}
}

func (e *Evaluator) deactivate(ts *tstate) {
	ts.active = false
	e.stopWatch(ts)
	e.holds.ForgetTrigger(ts.uid)
	ts.matched = map[types.UID]*match{}
	ts.members = map[string]map[types.UID]struct{}{}
	ts.pending = 0
	ts.awaiting = map[types.UID]*unstructured.Unstructured{}
	ts.next = time.Time{}
	e.publishWebhooks()
}

// changeMode moves a trigger to its new mode. Holds survive, so a condition
// that already holds fires in the new mode's instances (HT17).
func (e *Evaluator) changeMode(ts *tstate) {
	ts.status.force = true
	if !ts.active {
		return
	}
	if ts.comp.Source != trigger.SourceWatch {
		e.clearOtherMode(ts)
		return
	}
	ts.members = map[string]map[types.UID]struct{}{}
	for uid, m := range ts.matched {
		if m.subject != nil {
			m.id = trigger.InstanceID(ts.name, ts.uid, ts.mode, *m.subject)
			e.join(ts, m.id, uid)
		}
	}
	e.settle(ts, e.now())
}

// clearOtherMode clears the firing instances a promotion or demotion left
// behind: the trigger no longer evaluates them, so none can clear itself.
func (e *Evaluator) clearOtherMode(ts *tstate) {
	other := v1alpha1.TriggerModeShadow
	if ts.mode == v1alpha1.TriggerModeShadow {
		other = v1alpha1.TriggerModeActive
	}
	for _, id := range e.idx.firingIDs(ts.uid, other) {
		e.clearInstance(id)
	}
}

// tick is the periodic work: holds, schedules, expiry, sweeps, the retry of
// unwritten instances and the status flush.
func (e *Evaluator) tick() {
	now := e.now()
	e.rollDay(now)
	e.retryUnwritten()
	if now.Sub(e.lastRecheck) >= e.cfg.Resync {
		e.lastRecheck = now
		for _, ts := range e.triggers {
			if ts.inv != nil && ts.inv.Reason == trigger.Unreadable {
				e.revalidate(ts)
			}
		}
	}
	running := e.running()
	for _, ts := range e.triggers {
		if !ts.active {
			continue
		}
		switch ts.comp.Source {
		case trigger.SourceWatch:
			if running {
				e.settle(ts, now)
			}
		case trigger.SourceSchedule:
			e.tickSchedule(ts, now, running)
		case trigger.SourceWebhook:
			if running {
				e.expire(ts, now)
			}
		}
	}
	for _, ts := range e.triggers {
		e.flushStatus(ts, now)
	}
}

func sameInvalid(a, b *trigger.InvalidError) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Reason == b.Reason && a.Message == b.Message
}

func asInvalid(err error) *trigger.InvalidError {
	var inv *trigger.InvalidError
	if err == nil {
		return nil
	}
	if errors.As(err, &inv) {
		return inv
	}
	return &trigger.InvalidError{Reason: trigger.InvalidExpression, Message: err.Error()}
}
