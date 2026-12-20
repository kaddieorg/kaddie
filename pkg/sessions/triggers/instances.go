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

// entry is what the leader keeps of one instance: its header, and the whole
// document while it is firing.
type entry struct {
	id        string
	trigger   string
	uid       types.UID
	mode      v1alpha1.TriggerMode
	source    trigger.Source
	namespace string
	firing    bool
	lastFired *time.Time
	inst      *trigger.Instance
}

type index struct {
	byID    map[string]*entry
	counts  map[countKey]int
	firings map[countKey]map[string]struct{}
}

func newIndex() *index {
	return &index{byID: map[string]*entry{}, counts: map[countKey]int{}, firings: map[countKey]map[string]struct{}{}}
}

func (x *index) set(in trigger.Instance) {
	k := countKey{in.TriggerUID, in.Mode}
	old := x.byID[in.ID]
	if old == nil {
		x.counts[k]++
	}
	en := &entry{
		id: in.ID, trigger: in.Trigger, uid: in.TriggerUID, mode: in.Mode, source: in.Source,
		namespace: in.Subject.Namespace(), firing: in.CurrentlyFiring, lastFired: in.LastFired,
	}
	if in.CurrentlyFiring {
		c := in
		en.inst = &c
		if x.firings[k] == nil {
			x.firings[k] = map[string]struct{}{}
		}
		x.firings[k][in.ID] = struct{}{}
	} else {
		delete(x.firings[k], in.ID)
	}
	x.byID[in.ID] = en
}

func (x *index) remove(id string) {
	en := x.byID[id]
	if en == nil {
		return
	}
	k := countKey{en.uid, en.mode}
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
	en := x.byID[id]
	return en != nil && en.firing
}

func (x *index) firing(id string) *trigger.Instance {
	if en := x.byID[id]; en != nil && en.inst != nil {
		c := *en.inst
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
// others as headers that count against maxInstancesPerTrigger.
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

// instance is the stored state of one instance: memory when firing,
// otherwise the store.
func (e *Evaluator) instance(id string) (*trigger.Instance, error) {
	en := e.idx.byID[id]
	if en == nil {
		return nil, nil
	}
	if in := e.idx.firing(id); in != nil {
		return in, nil
	}
	if in, ok := e.unwritten[id]; ok {
		return &in, nil
	}
	in, ok, err := e.cfg.Store.Get(e.ctx, id)
	if err != nil || !ok {
		return nil, err
	}
	return &in, nil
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
// list has been seen, so no live trigger's instances look orphaned.
func (e *Evaluator) PruneInstances(ctx context.Context, now time.Time) (int, error) {
	ids, err := call(ctx, e, func() []string {
		if !e.triggersSynced {
			return nil
		}
		live := map[types.UID]bool{}
		for _, ts := range e.triggers {
			live[ts.uid] = true
		}
		var out []string
		for id, en := range e.idx.byID {
			if en.lastFired == nil || now.Sub(*en.lastFired) < InstanceRetention {
				continue
			}
			if !en.firing || !live[en.uid] {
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
		if err := e.cfg.Store.Delete(ctx, id); err != nil {
			errs = append(errs, err)
			continue
		}
		n++
		_ = e.post(ctx, func() {
			delete(e.unwritten, id)
			e.idx.remove(id)
		})
	}
	return n, errors.Join(errs...)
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
// lastFired first, then by ID.
func (e *Evaluator) Rows(ctx context.Context, q Query) ([]Row, error) {
	return call(ctx, e, func() []Row {
		var rows []Row
		for _, en := range e.idx.byID {
			if (q.Trigger != "" && en.trigger != q.Trigger) || (q.Mode != "" && en.mode != q.Mode) ||
				(q.Firing != "" && (q.Firing == "true") != en.firing) {
				continue
			}
			rows = append(rows, Row{ID: en.id, Trigger: en.trigger, Mode: en.mode, Firing: en.firing, LastFired: en.lastFired, Namespace: en.namespace, inst: en.inst})
		}
		slices.SortFunc(rows, CompareRows)
		return rows
	})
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
	rows, err := e.Rows(ctx, Query{})
	if err != nil {
		return Row{}, false, err
	}
	for _, r := range rows {
		if r.ID == id {
			return r, true, nil
		}
	}
	return Row{}, false, nil
}

// SessionStoreInstances keeps trigger instances as tri_ documents in the
// session store, replaced whole and outside any chain (§15.6).
type SessionStoreInstances struct{ Store sessionstore.Store }

func (s SessionStoreInstances) Put(ctx context.Context, in trigger.Instance) error {
	b, err := json.Marshal(in)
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
