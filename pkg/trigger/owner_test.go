package trigger_test

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/trigger"
)

type fakeGetter struct {
	mu      sync.Mutex
	objects map[trigger.Ref]map[string]any
	denied  map[trigger.Ref]bool
	failing bool
	gets    []trigger.Ref
}

func (g *fakeGetter) Get(_ context.Context, ref trigger.Ref) (map[string]any, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.gets = append(g.gets, ref)
	switch {
	case g.failing:
		return nil, fmt.Errorf("%w: api down", trigger.ErrTransient)
	case g.denied[ref]:
		return nil, trigger.ErrUnreadable
	}
	if o, ok := g.objects[ref]; ok {
		return o, nil
	}
	return nil, trigger.ErrUnreadable
}

func (g *fakeGetter) getCount() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return len(g.gets)
}

func object(apiVersion, kind, ns, name, uid string, owner map[string]any) map[string]any {
	meta := map[string]any{"name": name, "uid": uid}
	if ns != "" {
		meta["namespace"] = ns
	}
	if owner != nil {
		meta["ownerReferences"] = []any{
			map[string]any{"apiVersion": "v1", "kind": "ConfigMap", "name": "not-the-controller", "uid": "x", "controller": false},
			owner,
		}
	}
	return map[string]any{"apiVersion": apiVersion, "kind": kind, "metadata": meta}
}

func controllerRef(apiVersion, kind, name, uid string) map[string]any {
	return map[string]any{"apiVersion": apiVersion, "kind": kind, "name": name, "uid": uid, "controller": true}
}

var (
	podRef = trigger.Ref{APIVersion: "v1", Kind: "Pod", Namespace: "prod", Name: "web-1"}
	rsRef  = trigger.Ref{APIVersion: "apps/v1", Kind: "ReplicaSet", Namespace: "prod", Name: "web-abc"}
	depRef = trigger.Ref{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "prod", Name: "web"}
)

func chain() (*fakeGetter, map[string]any) {
	pod := object("v1", "Pod", "prod", "web-1", "p1", controllerRef("apps/v1", "ReplicaSet", "web-abc", "r1"))
	return &fakeGetter{
		objects: map[trigger.Ref]map[string]any{
			podRef: pod,
			rsRef:  object("apps/v1", "ReplicaSet", "prod", "web-abc", "r1", controllerRef("apps/v1", "Deployment", "web", "d1")),
			depRef: object("apps/v1", "Deployment", "prod", "web", "d1", nil),
		},
		denied: map[trigger.Ref]bool{},
	}, pod
}

func TestOwnerWalksPodToReplicaSetToDeployment(t *testing.T) {
	g, pod := chain()
	w := &trigger.Walker{Getter: g, TTL: time.Minute}

	got, err := w.Owner(context.Background(), podRef, pod)
	if err != nil || got != depRef {
		t.Fatalf("from the pod object: %+v, %v", got, err)
	}
	if n := g.getCount(); n != 2 {
		t.Fatalf("the first hop reads the object's own ownerReferences: want 2 GETs (ReplicaSet, Deployment), got %d", n)
	}

	g2, _ := chain()
	w = &trigger.Walker{Getter: g2, TTL: time.Minute}
	if got, err = w.Owner(context.Background(), podRef, nil); err != nil || got != depRef {
		t.Fatalf("from a reference: %+v, %v", got, err)
	}
	if n := g2.getCount(); n != 3 {
		t.Fatalf("a reference is read first: want 3 GETs, got %d", n)
	}
}

func TestOwnerStopsAtAnUnreadableOwner(t *testing.T) {
	g, pod := chain()
	g.denied[depRef] = true
	w := &trigger.Walker{Getter: g, TTL: time.Minute}
	got, err := w.Owner(context.Background(), podRef, pod)
	if err != nil || got != rsRef {
		t.Fatalf("Deployment unreadable: want the ReplicaSet, got %+v, %v", got, err)
	}

	g.denied[rsRef] = true
	w = &trigger.Walker{Getter: g, TTL: time.Minute}
	if got, err = w.Owner(context.Background(), podRef, pod); err != nil || got != podRef {
		t.Fatalf("ReplicaSet unreadable: want the pod itself, got %+v, %v", got, err)
	}
}

func TestOwnerOfAnObjectWithNoControllerIsTheObject(t *testing.T) {
	node := object("v1", "Node", "", "n1", "n1", nil)
	w := &trigger.Walker{Getter: &fakeGetter{}, TTL: time.Minute}
	ref := trigger.Ref{APIVersion: "v1", Kind: "Node", Name: "n1"}
	if got, err := w.Owner(context.Background(), ref, node); err != nil || got != ref {
		t.Fatalf("%+v, %v", got, err)
	}
}

func TestOwnerCachesEachHopByUIDUntilTheTTL(t *testing.T) {
	g, pod := chain()
	now := time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)
	w := &trigger.Walker{Getter: g, TTL: time.Minute, Now: func() time.Time { return now }}
	for i := range 200 {
		p := object("v1", "Pod", "prod", fmt.Sprintf("web-%d", i), fmt.Sprintf("p%d", i), controllerRef("apps/v1", "ReplicaSet", "web-abc", "r1"))
		if got, err := w.Owner(context.Background(), trigger.Ref{APIVersion: "v1", Kind: "Pod", Namespace: "prod", Name: fmt.Sprintf("web-%d", i)}, p); err != nil || got != depRef {
			t.Fatalf("pod %d: %+v, %v", i, got, err)
		}
	}
	if n := g.getCount(); n != 2 {
		t.Fatalf("200 pods of one Deployment need 2 GETs, got %d", n)
	}
	now = now.Add(2 * time.Minute)
	if _, err := w.Owner(context.Background(), podRef, pod); err != nil {
		t.Fatal(err)
	}
	if n := g.getCount(); n != 4 {
		t.Fatalf("after the TTL both hops are read again: want 4 GETs, got %d", n)
	}
}

func TestOwnerTransientFailureIsNotCachedAndIsNotUnreadable(t *testing.T) {
	g, pod := chain()
	g.failing = true
	w := &trigger.Walker{Getter: g, TTL: time.Minute}
	if _, err := w.Owner(context.Background(), podRef, pod); !errors.Is(err, trigger.ErrTransient) {
		t.Fatalf("want ErrTransient, got %v", err)
	}
	g.failing = false
	if got, err := w.Owner(context.Background(), podRef, pod); err != nil || got != depRef {
		t.Fatalf("after recovery: %+v, %v", got, err)
	}
}

func TestOwnerReferenceWithAStaleUIDDoesNotResolveToTheObjectOfThatName(t *testing.T) {
	g, pod := chain()
	w := &trigger.Walker{Getter: g, TTL: time.Minute}
	if got, err := w.Owner(context.Background(), podRef, pod); err != nil || got != depRef {
		t.Fatalf("warm the cache: %+v, %v", got, err)
	}

	orphanRef := trigger.Ref{APIVersion: "v1", Kind: "Pod", Namespace: "prod", Name: "web-old"}
	orphan := object("v1", "Pod", "prod", "web-old", "p0", controllerRef("apps/v1", "ReplicaSet", "web-abc", "r0"))
	for i := range 2 {
		if got, err := w.Owner(context.Background(), orphanRef, orphan); err != nil || got != orphanRef {
			t.Fatalf("walk %d: a ReplicaSet named web-abc with UID r1 is not the owner r0: got %+v, %v", i, got, err)
		}
	}
}

func TestForgedOwnerReferencesDoNotPoisonTheCache(t *testing.T) {
	g, pod := chain()
	w := &trigger.Walker{Getter: g, TTL: time.Minute}

	forgedRef := trigger.Ref{APIVersion: "v1", Kind: "Pod", Namespace: "prod", Name: "forged"}
	for _, owner := range []map[string]any{
		controllerRef("apps/v1", "ReplicaSet", "web-abc", "d1"),
		controllerRef("apps/v1", "Deployment", "missing", "d1"),
	} {
		forged := object("v1", "Pod", "prod", "forged", "f1", owner)
		if got, err := w.Owner(context.Background(), forgedRef, forged); err != nil || got != forgedRef {
			t.Fatalf("owner %v claims the Deployment's UID: want the pod itself, got %+v, %v", owner, got, err)
		}
		if got, err := w.Owner(context.Background(), podRef, pod); err != nil || got != depRef {
			t.Fatalf("after a forged owner %v the real chain resolves: want the Deployment, got %+v, %v", owner, got, err)
		}
	}
}
