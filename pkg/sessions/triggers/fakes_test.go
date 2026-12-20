package triggers_test

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/sessions/triggers"
	"github.com/kaddieorg/kaddie/pkg/trigger"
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

type startCall struct {
	Trigger, Instance string
	Fire              int
	Signal            json.RawMessage
}

type resumeCall struct {
	Session string
	startCall
}

type fakeSessions struct {
	mu      sync.Mutex
	starts  []startCall
	resumes []resumeCall
	gone    map[string]bool
	budget  bool
}

func (f *fakeSessions) Start(_ context.Context, tr, id string, fire int, sig json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.budget {
		return triggers.ErrBudget
	}
	f.starts = append(f.starts, startCall{tr, id, fire, sig})
	return nil
}

func (f *fakeSessions) Resume(_ context.Context, sid, tr, id string, fire int, sig json.RawMessage) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.gone[sid] {
		return triggers.ErrSessionGone
	}
	f.resumes = append(f.resumes, resumeCall{sid, startCall{tr, id, fire, sig}})
	return nil
}

func (f *fakeSessions) startCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.starts)
}

func (f *fakeSessions) resumeCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.resumes)
}

type fakeStore struct {
	mu       sync.Mutex
	docs     map[string]trigger.Instance
	puts     int
	getErr   error
	onDelete func(id string)
}

func newStore() *fakeStore { return &fakeStore{docs: map[string]trigger.Instance{}} }

func (s *fakeStore) Put(_ context.Context, in trigger.Instance) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.puts++
	s.docs[in.ID] = in
	return nil
}

func (s *fakeStore) Get(_ context.Context, id string) (trigger.Instance, bool, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		return trigger.Instance{}, false, s.getErr
	}
	in, ok := s.docs[id]
	return in, ok, nil
}

func (s *fakeStore) failGets(err error) {
	s.mu.Lock()
	s.getErr = err
	s.mu.Unlock()
}

func (s *fakeStore) List(context.Context) ([]trigger.Instance, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	var out []trigger.Instance
	for _, in := range s.docs {
		out = append(out, in)
	}
	return out, nil
}

func (s *fakeStore) Delete(_ context.Context, id string) error {
	s.mu.Lock()
	hook := s.onDelete
	s.mu.Unlock()
	if hook != nil {
		hook(id)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.docs, id)
	return nil
}

func (s *fakeStore) all() []trigger.Instance {
	out, _ := s.List(context.Background())
	return out
}

func (s *fakeStore) putCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.puts
}

type fakeGate struct {
	mu      sync.Mutex
	stopped bool
}

func (g *fakeGate) TriggersRunning(context.Context) bool {
	g.mu.Lock()
	defer g.mu.Unlock()
	return !g.stopped
}

func (g *fakeGate) set(stopped bool) {
	g.mu.Lock()
	g.stopped = stopped
	g.mu.Unlock()
}

type fakeStatus struct {
	mu     sync.Mutex
	writes []v1alpha1.SRETriggerStatus
	last   map[string]v1alpha1.SRETriggerStatus
}

func (s *fakeStatus) UpdateStatus(_ context.Context, t *v1alpha1.SRETrigger) (*v1alpha1.SRETrigger, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.writes = append(s.writes, t.Status)
	if s.last == nil {
		s.last = map[string]v1alpha1.SRETriggerStatus{}
	}
	s.last[t.Name] = t.Status
	return t.DeepCopy(), nil
}

func (s *fakeStatus) status(name string) (v1alpha1.SRETriggerStatus, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	st, ok := s.last[name]
	return st, ok
}

func (s *fakeStatus) writeCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.writes)
}

var (
	podsGVR        = schema.GroupVersionResource{Version: "v1", Resource: "pods"}
	deploymentsGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "deployments"}
	proposalsGVR   = schema.GroupVersionResource{Group: "kaddie.org", Version: "v1alpha1", Resource: "sreproposals"}
	certsGVR       = schema.GroupVersionResource{Group: "cert-manager.io", Version: "v1", Resource: "certificates"}
	namespacesGVR  = schema.GroupVersionResource{Version: "v1", Resource: "namespaces"}
)

// fakeCluster is discovery, access, informers and owner reads in one.
type fakeCluster struct {
	mu        sync.Mutex
	resources map[string]triggers.Resource
	denied    map[schema.GroupVersionResource]bool
	objects   map[schema.GroupVersionResource]map[types.UID]*unstructured.Unstructured
	handlers  map[schema.GroupVersionResource][]*handlerReg
	byRef     map[trigger.Ref]map[string]any
	watches   map[schema.GroupVersionResource]int
	accessErr error
}

type handlerReg struct {
	h       triggers.Handler
	stopped bool
}

func newCluster() *fakeCluster {
	c := &fakeCluster{
		resources: map[string]triggers.Resource{},
		denied:    map[schema.GroupVersionResource]bool{},
		objects:   map[schema.GroupVersionResource]map[types.UID]*unstructured.Unstructured{},
		handlers:  map[schema.GroupVersionResource][]*handlerReg{},
		byRef:     map[trigger.Ref]map[string]any{},
		watches:   map[schema.GroupVersionResource]int{},
	}
	c.serve("v1", "Pod", podsGVR, true)
	c.serve("apps/v1", "Deployment", deploymentsGVR, true)
	c.serve("apps/v1", "ReplicaSet", schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"}, true)
	c.serve("kaddie.org/v1alpha1", "SREProposal", proposalsGVR, true)
	c.serve("v1", "Namespace", namespacesGVR, false)
	return c
}

func (c *fakeCluster) serve(apiVersion, kind string, gvr schema.GroupVersionResource, namespaced bool) {
	c.resources[apiVersion+"|"+gvr.Resource] = triggers.Resource{GVR: gvr, Kind: kind, Namespaced: namespaced}
	c.resources[apiVersion+"|kind|"+kind] = triggers.Resource{GVR: gvr, Kind: kind, Namespaced: namespaced}
}

func (c *fakeCluster) Resource(_ context.Context, apiVersion, resource string) (triggers.Resource, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.resources[apiVersion+"|"+resource]; ok {
		return r, nil
	}
	return triggers.Resource{}, triggers.ErrNotServed
}

func (c *fakeCluster) ResourceOfKind(_ context.Context, apiVersion, kind string) (triggers.Resource, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if r, ok := c.resources[apiVersion+"|kind|"+kind]; ok {
		return r, nil
	}
	return triggers.Resource{}, triggers.ErrNotServed
}

func (c *fakeCluster) CanListWatch(_ context.Context, gvr schema.GroupVersionResource) (bool, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.accessErr != nil {
		return false, c.accessErr
	}
	return !c.denied[gvr], nil
}

func (c *fakeCluster) setDenied(gvr schema.GroupVersionResource, denied bool) {
	c.mu.Lock()
	c.denied[gvr] = denied
	c.mu.Unlock()
}

func (c *fakeCluster) Watch(res triggers.Resource, _ time.Duration, h triggers.Handler) (func(), error) {
	c.mu.Lock()
	reg := &handlerReg{h: h}
	c.handlers[res.GVR] = append(c.handlers[res.GVR], reg)
	c.watches[res.GVR]++
	existing := make([]*unstructured.Unstructured, 0, len(c.objects[res.GVR]))
	for _, o := range c.objects[res.GVR] {
		existing = append(existing, o.DeepCopy())
	}
	c.mu.Unlock()
	for _, o := range existing {
		h.Add(o)
	}
	h.Synced()
	return func() { c.mu.Lock(); reg.stopped = true; c.mu.Unlock() }, nil
}

func (c *fakeCluster) activeHandlers(gvr schema.GroupVersionResource) int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, r := range c.handlers[gvr] {
		if !r.stopped {
			n++
		}
	}
	return n
}

// apply creates or updates an object and tells every live handler.
func (c *fakeCluster) apply(gvr schema.GroupVersionResource, obj map[string]any) {
	u := &unstructured.Unstructured{Object: obj}
	c.mu.Lock()
	if c.objects[gvr] == nil {
		c.objects[gvr] = map[types.UID]*unstructured.Unstructured{}
	}
	_, existed := c.objects[gvr][u.GetUID()]
	c.objects[gvr][u.GetUID()] = u.DeepCopy()
	c.byRef[trigger.Ref{APIVersion: u.GetAPIVersion(), Kind: u.GetKind(), Namespace: u.GetNamespace(), Name: u.GetName()}] = u.DeepCopy().Object
	regs := append([]*handlerReg(nil), c.handlers[gvr]...)
	c.mu.Unlock()
	for _, r := range regs {
		if r.stopped {
			continue
		}
		if existed {
			r.h.Update(u.DeepCopy())
		} else {
			r.h.Add(u.DeepCopy())
		}
	}
}

// Get serves owner(): the objects the cluster has applied, readable unless
// denied by kind.
func (c *fakeCluster) Get(_ context.Context, ref trigger.Ref) (map[string]any, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if o, ok := c.byRef[ref]; ok {
		return o, nil
	}
	return nil, trigger.ErrUnreadable
}

func obj(apiVersion, kind, ns, name, uid string, extra map[string]any) map[string]any {
	meta := map[string]any{"name": name, "uid": uid, "resourceVersion": "1"}
	if ns != "" {
		meta["namespace"] = ns
	}
	o := map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta}
	for k, v := range extra {
		o[k] = v
	}
	return o
}

func ownedBy(o map[string]any, apiVersion, kind, name, uid string) map[string]any {
	o["metadata"].(map[string]any)["ownerReferences"] = []any{map[string]any{
		"apiVersion": apiVersion, "kind": kind, "name": name, "uid": uid, "controller": true,
	}}
	return o
}

type env struct {
	t        *testing.T
	ev       *triggers.Evaluator
	clock    *clock
	sessions *fakeSessions
	store    *fakeStore
	gate     *fakeGate
	cluster  *fakeCluster
	status   *fakeStatus
	cancel   context.CancelFunc
	done     chan struct{}
	cfg      triggers.Config
}

type option func(*triggers.Config)

func newEnv(t *testing.T, opts ...option) *env {
	t.Helper()
	e := &env{
		t: t, clock: &clock{t: time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)}, sessions: &fakeSessions{gone: map[string]bool{}},
		store: newStore(), gate: &fakeGate{}, cluster: newCluster(), status: &fakeStatus{},
	}
	e.cfg = triggers.Config{
		Sessions: e.sessions, Store: e.store, Gate: e.gate, Discovery: e.cluster, Access: e.cluster, Informers: e.cluster,
		Status: e.status, Owners: e.cluster,
		Limits: trigger.Limits{CostLimit: 1_000_000, Timeout: time.Second},
		Resync: time.Minute, StatusMinInterval: 10 * time.Second, TickInterval: time.Hour,
		Now: e.clock.Now, Log: slog.New(slog.DiscardHandler),
	}
	for _, o := range opts {
		o(&e.cfg)
	}
	e.start()
	return e
}

func (e *env) start() {
	e.ev = triggers.New(e.cfg)
	if err := e.ev.Load(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	e.cancel, e.done = cancel, make(chan struct{})
	go func() { defer close(e.done); e.ev.Run(ctx) }()
	e.t.Cleanup(e.stop)
}

func (e *env) stop() {
	e.cancel()
	<-e.done
}

// restart is a failover: a new evaluator on the same store and cluster.
func (e *env) restart() {
	e.stop()
	e.sessions.mu.Lock()
	e.sessions.starts, e.sessions.resumes = nil, nil
	e.sessions.mu.Unlock()
	e.start()
}

func (e *env) tick() {
	e.t.Helper()
	if err := e.ev.Tick(context.Background()); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) advance(d time.Duration) {
	e.t.Helper()
	if err := e.ev.Settle(context.Background()); err != nil {
		e.t.Fatal(err)
	}
	e.clock.Advance(d)
	e.tick()
}

// install delivers the trigger as the SRETrigger informer would.
func (e *env) install(t *v1alpha1.SRETrigger) {
	e.ev.TriggerChanged(t)
	e.ev.TriggersSynced()
	e.tick()
}

func trig(name string, spec v1alpha1.SRETriggerSpec) *v1alpha1.SRETrigger {
	return &v1alpha1.SRETrigger{
		TypeMeta:   metav1.TypeMeta{APIVersion: "kaddie.org/v1alpha1", Kind: "SRETrigger"},
		ObjectMeta: metav1.ObjectMeta{Name: name, UID: types.UID("uid-" + name), ResourceVersion: "1"},
		Spec:       spec,
	}
}

func watchTrigger(name string, mode v1alpha1.TriggerMode, apiVersion, resource, when string) *v1alpha1.SRETrigger {
	return trig(name, v1alpha1.SRETriggerSpec{
		Mode:    mode,
		Watch:   &v1alpha1.WatchSource{APIVersion: apiVersion, Resource: resource, When: when},
		Session: v1alpha1.TriggerSession{Goal: "look into it"},
	})
}

func (e *env) instances() []trigger.Instance { return e.store.all() }

func (e *env) onlyInstance() trigger.Instance {
	e.t.Helper()
	all := e.instances()
	if len(all) != 1 {
		e.t.Fatalf("want exactly one instance, got %d: %+v", len(all), all)
	}
	return all[0]
}

func pod(name, uid string, restarts int) map[string]any {
	return obj("v1", "Pod", "prod", name, uid, map[string]any{"status": map[string]any{"restarts": int64(restarts)}})
}

func podName(i int) string { return fmt.Sprintf("web-%03d", i) }

type triggersConfig = triggers.Config

var rsGVR = schema.GroupVersionResource{Group: "apps", Version: "v1", Resource: "replicasets"}
