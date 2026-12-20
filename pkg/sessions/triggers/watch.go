package triggers

import (
	"errors"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/labels"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// watchHandler delivers one trigger generation's informer events to the
// loop. A generation that has been replaced is ignored.
type watchHandler struct {
	e    *Evaluator
	name string
	uid  types.UID
	gen  int
}

func (h watchHandler) Add(o *unstructured.Unstructured)    { h.deliver(o, false) }
func (h watchHandler) Update(o *unstructured.Unstructured) { h.deliver(o, false) }
func (h watchHandler) Delete(o *unstructured.Unstructured) { h.deliver(o, true) }

func (h watchHandler) Synced() {
	_ = h.e.post(h.e.ctx, func() {
		if ts := h.current(); ts != nil {
			ts.synced = true
			h.e.settle(ts, h.e.now())
		}
	})
}

func (h watchHandler) deliver(o *unstructured.Unstructured, deleted bool) {
	_ = h.e.post(h.e.ctx, func() {
		if ts := h.current(); ts != nil {
			h.e.onObject(ts, o, deleted)
		}
	})
}

func (h watchHandler) current() *tstate {
	ts := h.e.triggers[h.name]
	if ts == nil || ts.uid != h.uid || ts.gen != h.gen || !ts.active {
		return nil
	}
	return ts
}

func (e *Evaluator) startWatch(ts *tstate) {
	ts.gen++
	ts.synced = false
	stop, err := e.cfg.Informers.Watch(ts.res, e.cfg.Resync, watchHandler{e: e, name: ts.name, uid: ts.uid, gen: ts.gen})
	if err != nil {
		e.log.Warn("cannot watch resource", "trigger", ts.name, "resource", ts.res.GVR.String(), "error", err.Error())
		ts.active = false
		ts.inv = &trigger.InvalidError{Reason: trigger.Unreadable, Message: "cannot watch " + ts.res.GVR.Resource}
		ts.status.force = true
		return
	}
	ts.stop = stop
	if ts.selector != nil {
		e.acquireNamespaces()
	}
}

func (e *Evaluator) stopWatch(ts *tstate) {
	if ts.stop != nil {
		ts.stop()
		ts.stop = nil
		if ts.selector != nil {
			e.releaseNamespaces()
		}
	}
	ts.synced = false
}

type nsHandler struct{ e *Evaluator }

func (h nsHandler) Add(o *unstructured.Unstructured)    { h.set(o) }
func (h nsHandler) Update(o *unstructured.Unstructured) { h.set(o) }
func (h nsHandler) Delete(o *unstructured.Unstructured) {
	name := o.GetName()
	_ = h.e.post(h.e.ctx, func() { delete(h.e.nsLabels, name) })
}

func (h nsHandler) Synced() {
	_ = h.e.post(h.e.ctx, func() {
		h.e.nsSynced = true
		h.e.recheckAwaiting(func(*unstructured.Unstructured) bool { return true })
	})
}

func (h nsHandler) set(o *unstructured.Unstructured) {
	name, lbls := o.GetName(), labels.Set(o.GetLabels())
	_ = h.e.post(h.e.ctx, func() {
		h.e.nsLabels[name] = lbls
		h.e.recheckAwaiting(func(o *unstructured.Unstructured) bool { return o.GetNamespace() == name })
	})
}

// recheckAwaiting evaluates again the objects that arrived before their
// namespace's labels.
func (e *Evaluator) recheckAwaiting(pick func(*unstructured.Unstructured) bool) {
	for _, ts := range e.triggers {
		for _, o := range ts.awaiting {
			if !ts.active {
				break
			}
			if pick(o) {
				e.onObject(ts, o, false)
			}
		}
	}
}

var namespacesResource = Resource{GVR: schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}, Kind: "Namespace"}

func (e *Evaluator) acquireNamespaces() {
	e.nsUsers++
	if e.nsStop != nil {
		return
	}
	e.nsSynced = false
	stop, err := e.cfg.Informers.Watch(namespacesResource, e.cfg.Resync, nsHandler{e})
	if err != nil {
		e.log.Warn("cannot watch namespaces", "error", err.Error())
		return
	}
	e.nsStop = stop
}

func (e *Evaluator) releaseNamespaces() {
	if e.nsUsers--; e.nsUsers > 0 || e.nsStop == nil {
		return
	}
	e.nsStop()
	e.nsStop, e.nsSynced = nil, false
	clear(e.nsLabels)
}

// selected applies the namespaceSelector. known is false while the labels
// of the object's namespace have not arrived and the namespace list has not
// been seen whole.
func (e *Evaluator) selected(ts *tstate, obj *unstructured.Unstructured) (selected, known bool) {
	if ts.selector == nil {
		return true, true
	}
	ns := obj.GetNamespace()
	if ns == "" {
		return false, true
	}
	lbls, ok := e.nsLabels[ns]
	if !ok {
		return false, e.nsSynced
	}
	return ts.selector.Matches(lbls), true
}

// onObject evaluates `when` for one add, update, resync or delete.
func (e *Evaluator) onObject(ts *tstate, obj *unstructured.Unstructured, deleted bool) {
	uid := obj.GetUID()
	if deleted {
		delete(ts.awaiting, uid)
		e.unmatch(ts, uid)
		return
	}
	sel, known := e.selected(ts, obj)
	if !known {
		ts.awaiting[uid] = obj
		return
	}
	delete(ts.awaiting, uid)
	now := e.now()
	held := false
	if sel {
		ok, err := ts.comp.WatchWhen(e.ctx, obj.Object, now)
		if err != nil {
			if e.ctx.Err() == nil {
				e.invalidate(ts, err)
			}
			return
		}
		held = ok
	}
	if !held {
		e.unmatch(ts, uid)
		return
	}
	since, _ := e.holds.Observe(trigger.HoldKey{Trigger: ts.uid, Object: uid}, true, now)
	m := ts.matched[uid]
	if m == nil {
		m = &match{uid: uid}
		ts.matched[uid] = m
		ts.pending++
	}
	m.obj = retain(obj)
	if m.subject == nil {
		e.resolve(ts, m)
	}
	if ts.active {
		e.tryFire(ts, m, since, now)
	}
}

// retain keeps a matched object for the signal and the subject, without its
// managed fields.
func retain(obj *unstructured.Unstructured) map[string]any {
	c := obj.DeepCopy()
	c.SetManagedFields(nil)
	return c.Object
}

func (e *Evaluator) unmatch(ts *tstate, uid types.UID) {
	e.holds.Forget(trigger.HoldKey{Trigger: ts.uid, Object: uid})
	m := ts.matched[uid]
	if m == nil {
		return
	}
	delete(ts.matched, uid)
	if m.subject == nil {
		ts.pending--
		return
	}
	e.leave(ts, m.id, uid)
}

func (e *Evaluator) join(ts *tstate, id string, uid types.UID) {
	set := ts.members[id]
	if set == nil {
		set = map[types.UID]struct{}{}
		ts.members[id] = set
	}
	set[uid] = struct{}{}
}

// leave removes an object from an instance's members and clears the
// instance when none is left (harness §7.5).
func (e *Evaluator) leave(ts *tstate, id string, uid types.UID) {
	set := ts.members[id]
	delete(set, uid)
	if len(set) > 0 {
		return
	}
	delete(ts.members, id)
	if e.running() {
		e.clearInstance(id)
	}
}

// resolve computes the match's subject and instance ID. It reports whether
// the match has one; a transient owner failure leaves it for the next try.
func (e *Evaluator) resolve(ts *tstate, m *match) bool {
	sub, picked, err := e.subjectOf(ts, m.obj)
	if err != nil {
		if errors.Is(err, trigger.ErrTransient) || e.ctx.Err() != nil {
			return false
		}
		e.invalidate(ts, err)
		return false
	}
	id := trigger.InstanceID(ts.name, ts.uid, ts.mode, sub)
	if m.subject == nil {
		ts.pending--
	} else if m.id != id {
		e.leave(ts, m.id, m.uid)
	}
	m.subject, m.picked, m.id = &sub, picked, id
	e.join(ts, id, m.uid)
	return true
}

// subjectOf is the instance subject of a matched object: the object itself,
// or what the trigger's subject expression picked, mapped to its resource.
func (e *Evaluator) subjectOf(ts *tstate, obj map[string]any) (trigger.Subject, *trigger.Ref, error) {
	u := unstructured.Unstructured{Object: obj}
	if !ts.comp.HasSubject() {
		apiVersion := u.GetAPIVersion()
		if apiVersion == "" {
			apiVersion = ts.spec.Watch.APIVersion
		}
		return trigger.Subject{Object: &trigger.ObjectSubject{
			APIVersion: apiVersion, Resource: ts.res.GVR.Resource, Namespace: u.GetNamespace(), Name: u.GetName(),
		}}, nil, nil
	}
	ref, err := ts.comp.WatchSubject(e.ctx, obj, e.walker)
	if err != nil {
		return trigger.Subject{}, nil, err
	}
	res, err := e.cfg.Discovery.ResourceOfKind(e.ctx, ref.APIVersion, ref.Kind)
	switch {
	case errors.Is(err, ErrNotServed):
		return trigger.Subject{}, nil, &trigger.InvalidError{Reason: trigger.InvalidExpression, Message: "subject names kind " + ref.Kind + " in " + ref.APIVersion + ", which the API server does not serve", Err: err}
	case err != nil:
		return trigger.Subject{}, nil, errors.Join(trigger.ErrTransient, err)
	}
	if !res.Namespaced {
		ref.Namespace = ""
	}
	sub := trigger.Subject{Object: &trigger.ObjectSubject{APIVersion: ref.APIVersion, Resource: res.GVR.Resource, Namespace: ref.Namespace, Name: ref.Name}}
	matched := trigger.Ref{APIVersion: u.GetAPIVersion(), Kind: u.GetKind(), Namespace: u.GetNamespace(), Name: u.GetName()}
	if ref == matched {
		return sub, nil, nil
	}
	return sub, &ref, nil
}

// settle does the work that follows any change to what is matched: fires
// the holds that have reached `for`, then clears firing instances nothing
// matches (the first evaluation after a takeover, HS11).
func (e *Evaluator) settle(ts *tstate, now time.Time) {
	if !ts.active || ts.comp.Source != trigger.SourceWatch || !e.running() {
		return
	}
	for uid, m := range ts.matched {
		if !ts.active {
			return
		}
		since, held := e.holds.Observe(trigger.HoldKey{Trigger: ts.uid, Object: uid}, true, now)
		if held {
			e.tryFire(ts, m, since, now)
		}
	}
	e.sweep(ts)
}

func (e *Evaluator) sweep(ts *tstate) {
	if !ts.active || !ts.synced || ts.pending > 0 || len(ts.awaiting) > 0 || (ts.selector != nil && !e.nsSynced) {
		return
	}
	for _, id := range e.idx.firingIDs(ts.uid, ts.mode) {
		if len(ts.members[id]) == 0 {
			e.clearInstance(id)
		}
	}
	e.clearOtherMode(ts)
}

// tryFire fires the match's instance once the hold has reached `for`.
func (e *Evaluator) tryFire(ts *tstate, m *match, since, now time.Time) {
	if now.Sub(since) < ts.comp.For || !e.running() {
		return
	}
	if m.subject == nil && !e.resolve(ts, m) {
		return
	}
	if e.idx.isFiring(m.id) {
		m.suppressed = ""
		return
	}
	if ts.comp.HasSubject() && !e.resolve(ts, m) {
		return
	}
	req := fireReq{id: m.id, subject: *m.subject, sig: e.watchSignal(ts, m, since, now)}
	if ts.spec.Session.Resume == resumeProposalSession {
		req.resume = true
		req.sessionID = sessionIDOf(m.obj)
	}
	e.note(ts, m, e.fire(ts, req, now))
}

func (e *Evaluator) note(ts *tstate, m *match, o outcome) {
	if o.suppressed == "" {
		m.suppressed = ""
		return
	}
	if m.suppressed != o.suppressed {
		m.suppressed = o.suppressed
		e.count(ts, o.suppressed)
	}
}

func sessionIDOf(obj map[string]any) string {
	spec, _ := obj["spec"].(map[string]any)
	s, _ := spec["sessionId"].(string)
	return s
}

func (e *Evaluator) watchSignal(ts *tstate, m *match, since, now time.Time) trigger.Signal {
	ref := trigger.ObjectRefOf(m.obj, ts.res.GVR.Resource)
	sig := trigger.Signal{
		Trigger: ts.name, Mode: ts.mode, Goal: ts.spec.Session.Goal, MatchedAt: now,
		HeldFor: now.Sub(since).Round(time.Second).String(), Object: &ref,
	}
	if ref.Kind == "SREProposal" && ref.APIGroup == v1alpha1.Group {
		if p, ok := trigger.ProposalOutcomeOf(m.obj); ok {
			sig.Proposal = &p
		}
	}
	if m.picked != nil && m.subject != nil && m.subject.Object != nil {
		sig = sig.WithSubject(*m.subject.Object)
	}
	return sig
}
