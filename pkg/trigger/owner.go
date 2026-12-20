package trigger

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"time"

	"k8s.io/apimachinery/pkg/types"
)

const (
	maxOwnerHops    = 10
	maxOwnerEntries = 20000
)

// ObjectGetter reads one object as kaddie-sessions, the agent's read role.
// A 403 or 404 is ErrUnreadable; any other failure is ErrTransient.
type ObjectGetter interface {
	Get(ctx context.Context, ref Ref) (map[string]any, error)
}

// Walker implements OwnerResolver: it follows controller ownerReferences
// from an object to the topmost owner it can read, caching each hop by UID
// for TTL.
type Walker struct {
	Getter ObjectGetter
	TTL    time.Duration
	Now    func() time.Time

	mu    sync.Mutex
	cache map[cacheKey]hop
}

// cacheKey holds a readable hop under its object's UID, and an unreadable
// one under the reference that could not be read.
type cacheKey struct {
	uid types.UID
	ref Ref
}

type ownerLink struct {
	ref Ref
	uid types.UID
}

type hop struct {
	self       Ref
	owner      *ownerLink
	unreadable bool
	expires    time.Time
}

func (w *Walker) now() time.Time {
	if w.Now != nil {
		return w.Now()
	}
	return time.Now()
}

// Owner returns the last readable reference on the controller chain from
// `from`. It never returns an object body.
func (w *Walker) Owner(ctx context.Context, from Ref, object map[string]any) (Ref, error) {
	cur, uid, obj := from, uidOf(object), object
	if obj == nil {
		uid = ""
	}
	last := from
	for range maxOwnerHops {
		h, err := w.step(ctx, cur, uid, obj)
		if err != nil {
			return Ref{}, err
		}
		if h.unreadable {
			return last, nil
		}
		last = h.self
		if h.owner == nil {
			return last, nil
		}
		cur, uid, obj = h.owner.ref, h.owner.uid, nil
	}
	return last, nil
}

func (w *Walker) step(ctx context.Context, cur Ref, uid types.UID, obj map[string]any) (hop, error) {
	if uid != "" {
		if h, ok := w.cached(cacheKey{uid: uid}); ok && sameObject(h.self, cur) {
			return h, nil
		}
	}
	if obj == nil {
		if h, ok := w.cached(cacheKey{ref: cur}); ok {
			return h, nil
		}
		got, err := w.Getter.Get(ctx, cur)
		switch {
		case errors.Is(err, ErrUnreadable):
			h := hop{unreadable: true}
			w.store(cacheKey{ref: cur}, h)
			return h, nil
		case err != nil:
			if errors.Is(err, ErrTransient) {
				return hop{}, err
			}
			return hop{}, fmt.Errorf("%w: %w", ErrTransient, err)
		}
		obj = got
	}
	h := hop{self: selfRef(obj, cur)}
	h.owner = controllerOf(obj, h.self.Namespace)
	fetched := uidOf(obj)
	if fetched != "" {
		w.store(cacheKey{uid: fetched}, h)
	}
	if uid != "" && fetched != uid {
		return hop{unreadable: true}, nil
	}
	return h, nil
}

func sameObject(a, b Ref) bool {
	return a.Kind == b.Kind && a.Namespace == b.Namespace && a.Name == b.Name
}

func (w *Walker) cached(k cacheKey) (hop, bool) {
	w.mu.Lock()
	defer w.mu.Unlock()
	h, ok := w.cache[k]
	if !ok || !w.now().Before(h.expires) {
		delete(w.cache, k)
		return hop{}, false
	}
	return h, true
}

func (w *Walker) store(k cacheKey, h hop) {
	w.mu.Lock()
	defer w.mu.Unlock()
	now := w.now()
	h.expires = now.Add(w.TTL)
	if w.cache == nil || len(w.cache) >= maxOwnerEntries {
		for k, v := range w.cache {
			if !now.Before(v.expires) {
				delete(w.cache, k)
			}
		}
		if w.cache == nil || len(w.cache) >= maxOwnerEntries {
			w.cache = map[cacheKey]hop{}
		}
	}
	w.cache[k] = h
}

func uidOf(obj map[string]any) types.UID {
	meta, _ := obj["metadata"].(map[string]any)
	return types.UID(str(meta, "uid"))
}

func selfRef(obj map[string]any, fallback Ref) Ref {
	meta, _ := obj["metadata"].(map[string]any)
	r := Ref{APIVersion: str(obj, "apiVersion"), Kind: str(obj, "kind"), Namespace: str(meta, "namespace"), Name: str(meta, "name")}
	if r.APIVersion == "" {
		r.APIVersion = fallback.APIVersion
	}
	if r.Kind == "" {
		r.Kind = fallback.Kind
	}
	if r.Name == "" {
		r.Name = fallback.Name
	}
	return r
}

func controllerOf(obj map[string]any, namespace string) *ownerLink {
	meta, _ := obj["metadata"].(map[string]any)
	refs, _ := meta["ownerReferences"].([]any)
	for _, e := range refs {
		m, _ := e.(map[string]any)
		if c, _ := m["controller"].(bool); !c {
			continue
		}
		r := Ref{APIVersion: str(m, "apiVersion"), Kind: str(m, "kind"), Namespace: namespace, Name: str(m, "name")}
		if r.APIVersion == "" || r.Kind == "" || r.Name == "" {
			return nil
		}
		return &ownerLink{ref: r, uid: types.UID(str(m, "uid"))}
	}
	return nil
}
