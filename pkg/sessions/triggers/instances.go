package triggers

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// InstanceRetention is how long after lastFired a non-firing instance, or
// any instance of a deleted trigger, is kept (D13).
const InstanceRetention = 30 * 24 * time.Hour

type countKey struct {
	uid  types.UID
	mode v1alpha1.TriggerMode
}

// index is what the leader keeps of every instance: the whole document
// while it is firing, and otherwise everything but its signal, which no
// decision reads.
type index struct {
	byID    map[string]*trigger.Instance
	counts  map[countKey]int
	firings map[countKey]map[string]struct{}
}

func newIndex() *index {
	return &index{byID: map[string]*trigger.Instance{}, counts: map[countKey]int{}, firings: map[countKey]map[string]struct{}{}}
}

func (x *index) set(in trigger.Instance) {
	k := countKey{in.TriggerUID, in.Mode}
	if x.byID[in.ID] == nil {
		x.counts[k]++
	}
	if in.CurrentlyFiring {
		if x.firings[k] == nil {
			x.firings[k] = map[string]struct{}{}
		}
		x.firings[k][in.ID] = struct{}{}
	} else {
		delete(x.firings[k], in.ID)
		in.Signal = nil
	}
	x.byID[in.ID] = &in
}

func (x *index) remove(id string) {
	in := x.byID[id]
	if in == nil {
		return
	}
	k := countKey{in.TriggerUID, in.Mode}
	delete(x.byID, id)
	delete(x.firings[k], id)
	if x.counts[k]--; x.counts[k] <= 0 {
		delete(x.counts, k)
	}
}

func (x *index) count(uid types.UID, mode v1alpha1.TriggerMode) int {
	return x.counts[countKey{uid, mode}]
}

func (x *index) isFiring(id string) bool {
	in := x.byID[id]
	return in != nil && in.CurrentlyFiring
}

func (x *index) firing(id string) *trigger.Instance {
	if in := x.byID[id]; in != nil && in.CurrentlyFiring {
		c := *in
		return &c
	}
	return nil
}

func (x *index) firingIDs(uid types.UID, mode v1alpha1.TriggerMode) []string {
	ids := make([]string, 0, len(x.firings[countKey{uid, mode}]))
	for id := range x.firings[countKey{uid, mode}] {
		ids = append(ids, id)
	}
	return ids
}

// Load reads every stored instance (rebuild step 7): firing ones whole, the
// others without their signal. Every one counts against
// maxInstancesPerTrigger.
func (e *Evaluator) Load(ctx context.Context) error {
	all, err := e.cfg.Store.List(ctx)
	if err != nil {
		return fmt.Errorf("load trigger instances: %w", err)
	}
	x := newIndex()
	for _, in := range all {
		x.set(in)
	}
	e.idx = x
	return nil
}

// instance is the state of one instance as decisions need it, from memory.
func (e *Evaluator) instance(id string) *trigger.Instance {
	in := e.idx.byID[id]
	if in == nil {
		return nil
	}
	c := *in
	return &c
}

// put records an instance in memory and writes it. A failed write is
// retried every tick, and meanwhile the memory answer stands, so a session
// is not started twice for it.
func (e *Evaluator) put(in trigger.Instance) {
	e.idx.set(in)
	if err := e.cfg.Store.Put(e.ctx, in); err != nil {
		e.unwritten[in.ID] = in
		e.log.Warn("cannot write trigger instance, will retry", "trigger", in.Trigger, "instance", in.ID, "error", err.Error())
		return
	}
	delete(e.unwritten, in.ID)
}

func (e *Evaluator) retryUnwritten() {
	for id, in := range e.unwritten {
		if err := e.cfg.Store.Put(e.ctx, in); err == nil {
			delete(e.unwritten, id)
		}
	}
}

// PruneInstances deletes the instances retention no longer keeps: a
// non-firing one 30 days after lastFired, and one of a deleted trigger 30
// days after lastFired, firing or not. It does nothing until the SRETrigger
// list has been seen, so no live trigger's instances look orphaned. Each
// instance is checked again and deleted on the loop, so one that fires
// meanwhile is kept.
func (e *Evaluator) PruneInstances(ctx context.Context, now time.Time) (int, error) {
	ids, err := call(ctx, e, func() []string {
		if !e.triggersSynced {
			return nil
		}
		var out []string
		for id := range e.idx.byID {
			if e.expired(id, now) {
				out = append(out, id)
			}
		}
		return out
	})
	if err != nil {
		return 0, err
	}
	var errs []error
	n := 0
	for _, id := range ids {
		deleted, err := call(ctx, e, func() error {
			if !e.expired(id, now) {
				return errNotExpired
			}
			if err := e.cfg.Store.Delete(ctx, id); err != nil {
				return err
			}
			delete(e.unwritten, id)
			e.idx.remove(id)
			return nil
		})
		switch {
		case err != nil:
			return n, errors.Join(append(errs, err)...)
		case deleted == nil:
			n++
		case !errors.Is(deleted, errNotExpired):
			errs = append(errs, deleted)
		}
	}
	return n, errors.Join(errs...)
}

var errNotExpired = errors.New("triggers: instance is kept")

func (e *Evaluator) expired(id string, now time.Time) bool {
	in := e.idx.byID[id]
	if in == nil || in.LastFired == nil || now.Sub(*in.LastFired) < InstanceRetention {
		return false
	}
	return !in.CurrentlyFiring || !e.live(in.TriggerUID)
}

func (e *Evaluator) live(uid types.UID) bool {
	for _, ts := range e.triggers {
		if ts.uid == uid {
			return true
		}
	}
	return false
}

// Row is one instance in a listing: enough to filter, order and authorize
// it without reading its document.
type Row struct {
	ID        string
	Trigger   string
	Mode      v1alpha1.TriggerMode
	Firing    bool
	LastFired *time.Time
	// Namespace is the subject's namespace; empty means the cluster-wide
	// visibility check applies.
	Namespace string
	inst      *trigger.Instance
}

// Query filters instances; empty fields match everything.
type Query struct {
	Trigger string
	Mode    v1alpha1.TriggerMode
	// Firing is "true", "false" or "" for either.
	Firing string
}

// Rows returns the instances matching q, firing first, then newest
// lastFired first, then by ID. A trigger name means the live trigger of
// that name, since recreating a trigger starts new instances (harness §7.5);
// with none live, it means every earlier trigger of that name.
func (e *Evaluator) Rows(ctx context.Context, q Query) ([]Row, error) {
	return call(ctx, e, func() []Row {
		var uid types.UID
		if ts, ok := e.triggers[q.Trigger]; ok && q.Trigger != "" {
			uid = ts.uid
		}
		var rows []Row
		for _, in := range e.idx.byID {
			if (q.Trigger != "" && in.Trigger != q.Trigger) || (uid != "" && in.TriggerUID != uid) || (q.Mode != "" && in.Mode != q.Mode) ||
				(q.Firing != "" && (q.Firing == "true") != in.CurrentlyFiring) {
				continue
			}
			rows = append(rows, rowOf(in))
		}
		slices.SortFunc(rows, CompareRows)
		return rows
	})
}

func rowOf(in *trigger.Instance) Row {
	r := Row{ID: in.ID, Trigger: in.Trigger, Mode: in.Mode, Firing: in.CurrentlyFiring, LastFired: in.LastFired, Namespace: in.Subject.Namespace()}
	if r.Firing {
		c := *in
		r.inst = &c
	}
	return r
}

// CompareRows orders rows as listings show them.
func CompareRows(a, b Row) int {
	switch {
	case a.Firing != b.Firing:
		if a.Firing {
			return -1
		}
		return 1
	case !sameTime(a.LastFired, b.LastFired):
		if a.LastFired == nil || (b.LastFired != nil && a.LastFired.Before(*b.LastFired)) {
			return 1
		}
		return -1
	}
	return strings.Compare(a.ID, b.ID)
}

func sameTime(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// Document is the stored instance behind a row.
func (e *Evaluator) Document(ctx context.Context, r Row) (trigger.Instance, bool, error) {
	if r.inst != nil {
		return *r.inst, true, nil
	}
	if in, ok := e.pendingWrite(ctx, r.ID); ok {
		return in, true, nil
	}
	return e.cfg.Store.Get(ctx, r.ID)
}

func (e *Evaluator) pendingWrite(ctx context.Context, id string) (trigger.Instance, bool) {
	type res struct {
		in trigger.Instance
		ok bool
	}
	v, err := call(ctx, e, func() res { in, ok := e.unwritten[id]; return res{in, ok} })
	return v.in, err == nil && v.ok
}

// Lookup is the row of one instance ID.
func (e *Evaluator) Lookup(ctx context.Context, id string) (Row, bool, error) {
	type res struct {
		r  Row
		ok bool
	}
	v, err := call(ctx, e, func() res {
		if in := e.idx.byID[id]; in != nil {
			return res{rowOf(in), true}
		}
		return res{}
	})
	return v.r, v.ok, err
}

// SessionStoreInstances keeps trigger instances as tri_ documents in the
// session store, replaced whole and outside any chain (§15.6).
type SessionStoreInstances struct{ Store sessionstore.Store }

func (s SessionStoreInstances) Put(ctx context.Context, in trigger.Instance) error {
	b, err := in.JSON()
	if err != nil {
		return err
	}
	if len(b) > trigger.MaxInstanceBytes {
		return fmt.Errorf("trigger instance %s is %d bytes, over the %d byte limit", in.ID, len(b), trigger.MaxInstanceBytes)
	}
	return s.Store.PutSummary(ctx, sessionstore.SessionID(in.ID), b)
}

func (s SessionStoreInstances) Get(ctx context.Context, id string) (trigger.Instance, bool, error) {
	b, err := s.Store.GetSummary(ctx, sessionstore.SessionID(id))
	if errors.Is(err, sessionstore.ErrNotFound) {
		return trigger.Instance{}, false, nil
	}
	if err != nil {
		return trigger.Instance{}, false, err
	}
	var in trigger.Instance
	if err := json.Unmarshal(b, &in); err != nil {
		return trigger.Instance{}, false, fmt.Errorf("trigger instance %s: %w", id, err)
	}
	return in, true, nil
}

func (s SessionStoreInstances) List(ctx context.Context) ([]trigger.Instance, error) {
	var out []trigger.Instance
	page := sessionstore.PageRequest{}
	for {
		res, err := s.Store.ListSummaries(ctx, page)
		if err != nil {
			return nil, err
		}
		for _, it := range res.Items {
			if !strings.HasPrefix(string(it.ID), trigger.IDPrefix) {
				continue
			}
			var in trigger.Instance
			if err := json.Unmarshal(it.Summary, &in); err != nil {
				return nil, fmt.Errorf("trigger instance %s: %w", it.ID, err)
			}
			out = append(out, in)
		}
		if res.NextToken == "" {
			return out, nil
		}
		page.Token = res.NextToken
	}
}

func (s SessionStoreInstances) Delete(ctx context.Context, id string) error {
	return s.Store.Delete(ctx, sessionstore.SessionID(id))
}
