package trigger

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/google/cel-go/cel"
	"github.com/google/cel-go/common/types"
	"github.com/google/cel-go/common/types/ref"
	"github.com/google/cel-go/ext"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// DefaultWebhookSubject names an instance when the trigger sets no subject.
const DefaultWebhookSubject = "payload.name"

// MaxWebhookNameLength is the longest webhook instance name (§7.3).
const MaxWebhookNameLength = 253

const interruptCheckFrequency = 64

// Limits bounds one expression evaluation. The cost limit is celCostLimit;
// Timeout is celTimeout.
type Limits struct {
	CostLimit uint64
	Timeout   time.Duration
}

// Ref is an object reference, the result of a watch subject expression.
type Ref struct {
	APIVersion string `json:"apiVersion"`
	Kind       string `json:"kind"`
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
}

// OwnerResolver follows controller owner references for the owner()
// function of a watch subject. object is the full object when owner() was
// given one, so the first hop needs no read; it is nil for a bare reference.
type OwnerResolver interface {
	Owner(ctx context.Context, from Ref, object map[string]any) (Ref, error)
}

// Compiled is one trigger generation's compiled programs and durations.
type Compiled struct {
	Source      Source
	For         time.Duration
	Cooldown    time.Duration
	ExpireAfter time.Duration
	Schedule    Schedule

	lim     Limits
	when    cel.Program
	subject cel.Program
	owner   *ownerCall
	mu      sync.Mutex
}

// Compile compiles the programs and parses the durations and the cron line
// of one trigger. Every failure is an *InvalidError.
func Compile(spec v1alpha1.SRETriggerSpec, lim Limits) (*Compiled, error) {
	c := &Compiled{lim: lim}
	var err error
	if c.Cooldown, err = parseDuration("controls.cooldown", controlsCooldown(spec)); err != nil {
		return nil, err
	}
	switch {
	case spec.Watch != nil:
		c.Source = SourceWatch
		if err := c.compileWatch(spec.Watch); err != nil {
			return nil, err
		}
	case spec.Schedule != nil:
		c.Source = SourceSchedule
		if c.Schedule, err = ParseSchedule(spec.Schedule.Cron, spec.Schedule.Timezone); err != nil {
			return nil, err
		}
	case spec.Webhook != nil:
		c.Source = SourceWebhook
		if err := c.compileWebhook(spec.Webhook); err != nil {
			return nil, err
		}
	default:
		return nil, invalidf(InvalidExpression, nil, "the trigger has no source")
	}
	return c, nil
}

func controlsCooldown(spec v1alpha1.SRETriggerSpec) string {
	if spec.Controls == nil {
		return ""
	}
	return spec.Controls.Cooldown
}

func parseDuration(field, v string) (time.Duration, error) {
	if v == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(v)
	if err != nil || d < 0 {
		return 0, invalidf(InvalidExpression, nil, "%s %q is not a duration such as 10m", field, v)
	}
	return d, nil
}

func (c *Compiled) compileWatch(w *v1alpha1.WatchSource) error {
	var err error
	if c.For, err = parseDuration("watch.for", w.For); err != nil {
		return err
	}
	base := []cel.EnvOption{
		cel.Variable("object", cel.DynType),
		cel.Variable("now", cel.TimestampType),
		ext.Strings(),
	}
	env, err := cel.NewEnv(base...)
	if err != nil {
		return invalidf(InvalidExpression, err, "building the CEL environment: %v", err)
	}
	if c.when, err = c.program(env, "watch.when", w.When, true); err != nil {
		return err
	}
	if w.Subject == "" {
		return nil
	}
	c.owner = &ownerCall{}
	subjectEnv, err := cel.NewEnv(append(base, cel.Function("owner",
		cel.Overload("owner_dyn", []*cel.Type{cel.DynType}, cel.DynType, cel.UnaryBinding(c.owner.call))))...)
	if err != nil {
		return invalidf(InvalidExpression, err, "building the CEL environment: %v", err)
	}
	c.subject, err = c.program(subjectEnv, "watch.subject", w.Subject, false)
	return err
}

func (c *Compiled) compileWebhook(w *v1alpha1.WebhookSource) error {
	var err error
	if w.ExpireAfter == "" {
		c.ExpireAfter = 24 * time.Hour
	} else if c.ExpireAfter, err = parseDuration("webhook.expireAfter", w.ExpireAfter); err != nil {
		return err
	}
	env, err := cel.NewEnv(cel.Variable("payload", cel.DynType), ext.Strings())
	if err != nil {
		return invalidf(InvalidExpression, err, "building the CEL environment: %v", err)
	}
	if c.when, err = c.program(env, "webhook.when", w.When, true); err != nil {
		return err
	}
	subject := w.Subject
	if subject == "" {
		subject = DefaultWebhookSubject
	}
	ast, iss := env.Compile(subject)
	if iss.Err() != nil {
		return invalidf(InvalidExpression, iss.Err(), "webhook.subject: %v", iss.Err())
	}
	if t := ast.OutputType(); !t.IsAssignableType(cel.StringType) && !t.IsAssignableType(cel.DynType) {
		return invalidf(InvalidExpression, nil, "webhook.subject must return a string, not %s", t)
	}
	c.subject, err = env.Program(ast, c.programOptions()...)
	if err != nil {
		return invalidf(InvalidExpression, err, "webhook.subject: %v", err)
	}
	return nil
}

func (c *Compiled) programOptions() []cel.ProgramOption {
	return []cel.ProgramOption{cel.CostLimit(c.lim.CostLimit), cel.InterruptCheckFrequency(interruptCheckFrequency)}
}

func (c *Compiled) program(env *cel.Env, field, expr string, wantBool bool) (cel.Program, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, invalidf(InvalidExpression, nil, "%s is empty", field)
	}
	ast, iss := env.Compile(expr)
	if iss.Err() != nil {
		return nil, invalidf(InvalidExpression, iss.Err(), "%s: %v", field, iss.Err())
	}
	if t := ast.OutputType(); wantBool && !t.IsAssignableType(cel.BoolType) && !t.IsAssignableType(cel.DynType) {
		return nil, invalidf(InvalidExpression, nil, "%s must return a bool, not %s", field, t)
	}
	prg, err := env.Program(ast, c.programOptions()...)
	if err != nil {
		return nil, invalidf(InvalidExpression, err, "%s: %v", field, err)
	}
	return prg, nil
}

type evalFailure struct{ err error }

func (e evalFailure) Error() string { return e.err.Error() }
func (e evalFailure) Unwrap() error { return e.err }

func (c *Compiled) timeout() time.Duration {
	if c.lim.Timeout <= 0 {
		return 100 * time.Millisecond
	}
	return c.lim.Timeout
}

func isCostError(err error) bool {
	return err != nil && strings.Contains(err.Error(), "cost limit exceeded")
}

// run evaluates prg under the timeout. A parent ctx that ends is returned
// as itself; an expression that runs past the limits is an InvalidError
// wrapping ErrOverLimit; any other failure is an evalFailure.
func (c *Compiled) run(ctx context.Context, prg cel.Program, vars map[string]any) (ref.Val, error) {
	tctx, cancel := context.WithTimeout(ctx, c.timeout())
	defer cancel()
	val, _, err := prg.ContextEval(tctx, vars)
	return c.classify(ctx, tctx, val, err)
}

func (c *Compiled) classify(parent, own context.Context, val ref.Val, err error) (ref.Val, error) {
	if err == nil {
		return val, nil
	}
	if parent.Err() != nil {
		return nil, parent.Err()
	}
	if isCostError(err) || own.Err() != nil {
		return nil, invalidf(InvalidExpression, ErrOverLimit, "the expression ran past celCostLimit or celTimeout")
	}
	return nil, evalFailure{err}
}

// WatchWhen evaluates `when` over a watched object. A runtime error such as
// a missing key is false; an over-limit or non-bool result is an
// *InvalidError.
func (c *Compiled) WatchWhen(ctx context.Context, object map[string]any, now time.Time) (bool, error) {
	return c.boolResult(c.run(ctx, c.when, map[string]any{"object": object, "now": now}))
}

// WebhookWhen evaluates `when` over a parsed webhook payload.
func (c *Compiled) WebhookWhen(ctx context.Context, payload map[string]any) (bool, error) {
	return c.boolResult(c.run(ctx, c.when, map[string]any{"payload": payload}))
}

func (c *Compiled) boolResult(val ref.Val, err error) (bool, error) {
	if err != nil {
		var ef evalFailure
		if errors.As(err, &ef) {
			return false, nil
		}
		return false, err
	}
	b, ok := val.(types.Bool)
	if !ok {
		return false, invalidf(InvalidExpression, nil, "when returned %s, not a bool", val.Type().TypeName())
	}
	return bool(b), nil
}

// HasSubject reports whether the watch trigger sets a subject expression.
func (c *Compiled) HasSubject() bool { return c.owner != nil }

// WatchSubject evaluates the subject expression over a matched object.
// owners serves owner(). A result that is not an object reference is an
// *InvalidError; a failed owner lookup that says nothing about the trigger
// is ErrTransient. The time owner() spends reading does not count against
// the timeout.
func (c *Compiled) WatchSubject(ctx context.Context, object map[string]any, owners OwnerResolver) (Ref, error) {
	if c.subject == nil {
		return Ref{}, invalidf(InvalidExpression, nil, "the trigger has no subject expression")
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	dl := newDeadline(ctx, c.timeout())
	defer dl.stop()
	c.owner.begin(ctx, owners, dl)
	val, _, err := c.subject.ContextEval(dl.ctx, map[string]any{"object": object, "now": time.Now()})
	transient := c.owner.end()
	if transient != nil && err != nil {
		return Ref{}, fmt.Errorf("%w: %w", ErrTransient, transient)
	}
	if err != nil && dl.expired.Load() {
		return Ref{}, invalidf(InvalidExpression, ErrOverLimit, "the subject ran past celTimeout")
	}
	val, err = c.classify(ctx, dl.ctx, val, err)
	if err != nil {
		var ef evalFailure
		if errors.As(err, &ef) {
			return Ref{}, invalidf(InvalidExpression, err, "subject failed: %v", ef.err)
		}
		return Ref{}, err
	}
	m, ok := nativeMap(val)
	if !ok {
		return Ref{}, invalidf(InvalidExpression, nil, "subject returned %s, not an object reference", val.Type().TypeName())
	}
	r, ok := refOf(m)
	if !ok {
		return Ref{}, invalidf(InvalidExpression, nil, "subject must return apiVersion, kind and name")
	}
	return r, nil
}

// WebhookSubject evaluates the subject over a payload. A result that is
// missing, not a string, empty or over 253 characters is ok=false
// (suppression MissingName).
func (c *Compiled) WebhookSubject(ctx context.Context, payload map[string]any) (string, bool) {
	val, err := c.run(ctx, c.subject, map[string]any{"payload": payload})
	if err != nil {
		return "", false
	}
	s, ok := val.(types.String)
	if !ok || s == "" || len(s) > MaxWebhookNameLength {
		return "", false
	}
	return string(s), true
}

var mapType = reflect.TypeOf(map[string]any{})

func nativeMap(v ref.Val) (map[string]any, bool) {
	if m, ok := v.Value().(map[string]any); ok {
		return m, true
	}
	n, err := v.ConvertToNative(mapType)
	if err != nil {
		return nil, false
	}
	m, ok := n.(map[string]any)
	return m, ok
}

func str(m map[string]any, key string) string {
	s, _ := m[key].(string)
	return s
}

func refOf(m map[string]any) (Ref, bool) {
	r := Ref{APIVersion: str(m, "apiVersion"), Kind: str(m, "kind"), Namespace: str(m, "namespace"), Name: str(m, "name")}
	return r, r.APIVersion != "" && r.Kind != "" && r.Name != ""
}

// deadline is a timeout that can be paused while owner() reads.
type deadline struct {
	ctx     context.Context
	cancel  context.CancelFunc
	timer   *time.Timer
	left    time.Duration
	since   time.Time
	expired atomic.Bool
}

func newDeadline(parent context.Context, d time.Duration) *deadline {
	dl := &deadline{left: d, since: time.Now()}
	dl.ctx, dl.cancel = context.WithCancel(parent)
	dl.timer = time.AfterFunc(d, func() {
		dl.expired.Store(true)
		dl.cancel()
	})
	return dl
}

func (d *deadline) pause() {
	if d.timer.Stop() {
		d.left -= time.Since(d.since)
	}
}

func (d *deadline) resume() {
	d.since = time.Now()
	d.timer.Reset(max(d.left, time.Nanosecond))
}

func (d *deadline) stop() {
	d.timer.Stop()
	d.cancel()
}

// ownerCall carries the per-evaluation state of the owner() function. A
// Compiled holds one and serializes evaluations on it.
type ownerCall struct {
	ctx       context.Context
	resolver  OwnerResolver
	dl        *deadline
	transient error
}

func (o *ownerCall) begin(ctx context.Context, r OwnerResolver, dl *deadline) {
	o.ctx, o.resolver, o.dl, o.transient = ctx, r, dl, nil
}

func (o *ownerCall) end() error {
	err := o.transient
	o.ctx, o.resolver, o.dl, o.transient = nil, nil, nil, nil
	return err
}

func (o *ownerCall) call(arg ref.Val) ref.Val {
	m, ok := nativeMap(arg)
	if !ok {
		return types.NewErr("owner() takes an object or an object reference")
	}
	from, obj, ok := ownerInput(m)
	if !ok {
		return types.NewErr("owner() needs an object, or a reference with apiVersion, kind and name")
	}
	if o.resolver == nil {
		return types.NewErr("owner() is not available here")
	}
	o.dl.pause()
	r, err := o.resolver.Owner(o.ctx, from, obj)
	o.dl.resume()
	if err != nil {
		if errors.Is(err, ErrUnreadable) {
			return types.NewErr("owner(): not readable")
		}
		o.transient = err
		return types.NewErr("owner(): lookup failed")
	}
	return types.DefaultTypeAdapter.NativeToValue(map[string]any{
		"apiVersion": r.APIVersion, "kind": r.Kind, "namespace": r.Namespace, "name": r.Name,
	})
}

func ownerInput(m map[string]any) (Ref, map[string]any, bool) {
	if meta, ok := m["metadata"].(map[string]any); ok {
		r := Ref{APIVersion: str(m, "apiVersion"), Kind: str(m, "kind"), Namespace: str(meta, "namespace"), Name: str(meta, "name")}
		return r, m, r.Kind != "" && r.Name != ""
	}
	r, ok := refOf(m)
	return r, nil, ok
}
