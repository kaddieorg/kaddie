package triggers

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	authv1 "k8s.io/api/authorization/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/dynamic"
	"k8s.io/client-go/dynamic/dynamicinformer"
	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

const (
	getTimeout   = 5 * time.Second
	discoveryTTL = 30 * time.Second
)

// KubeDiscovery maps names to resources through the API server's discovery
// documents, cached briefly.
type KubeDiscovery struct {
	Client discovery.DiscoveryInterface
	Now    func() time.Time

	mu    sync.Mutex
	cache map[string]cachedList
}

type cachedList struct {
	list *metav1.APIResourceList
	at   time.Time
}

func (d *KubeDiscovery) list(apiVersion string) (*metav1.APIResourceList, error) {
	d.mu.Lock()
	defer d.mu.Unlock()
	now := time.Now
	if d.Now != nil {
		now = d.Now
	}
	if c, ok := d.cache[apiVersion]; ok && now().Sub(c.at) < discoveryTTL {
		return c.list, nil
	}
	l, err := d.Client.ServerResourcesForGroupVersion(apiVersion)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return nil, ErrNotServed
		}
		return nil, err
	}
	if d.cache == nil {
		d.cache = map[string]cachedList{}
	}
	d.cache[apiVersion] = cachedList{l, now()}
	return l, nil
}

func (d *KubeDiscovery) find(apiVersion string, match func(metav1.APIResource) bool) (Resource, error) {
	gv, err := schema.ParseGroupVersion(apiVersion)
	if err != nil {
		return Resource{}, ErrNotServed
	}
	l, err := d.list(apiVersion)
	if err != nil {
		return Resource{}, err
	}
	for _, r := range l.APIResources {
		if !strings.ContainsRune(r.Name, '/') && match(r) {
			return Resource{GVR: gv.WithResource(r.Name), Kind: r.Kind, Namespaced: r.Namespaced}, nil
		}
	}
	return Resource{}, ErrNotServed
}

func (d *KubeDiscovery) Resource(ctx context.Context, apiVersion, resource string) (Resource, error) {
	return d.find(apiVersion, func(r metav1.APIResource) bool { return r.Name == resource })
}

func (d *KubeDiscovery) ResourceOfKind(ctx context.Context, apiVersion, kind string) (Resource, error) {
	return d.find(apiVersion, func(r metav1.APIResource) bool { return r.Kind == kind })
}

// KubeAccess asks the API server with SelfSubjectAccessReviews, each under
// its own deadline, since the evaluator's loop waits for the answer.
type KubeAccess struct{ Client kubernetes.Interface }

func (a KubeAccess) CanListWatch(ctx context.Context, gvr schema.GroupVersionResource) (bool, error) {
	for _, verb := range []string{"list", "watch"} {
		allowed, err := a.review(ctx, gvr, verb)
		if err != nil || !allowed {
			return false, err
		}
	}
	return true, nil
}

func (a KubeAccess) review(ctx context.Context, gvr schema.GroupVersionResource, verb string) (bool, error) {
	ctx, cancel := context.WithTimeout(ctx, getTimeout)
	defer cancel()
	res, err := a.Client.AuthorizationV1().SelfSubjectAccessReviews().Create(ctx, &authv1.SelfSubjectAccessReview{
		Spec: authv1.SelfSubjectAccessReviewSpec{ResourceAttributes: &authv1.ResourceAttributes{
			Verb: verb, Group: gvr.Group, Version: gvr.Version, Resource: gvr.Resource,
		}},
	}, metav1.CreateOptions{})
	if err != nil {
		return false, err
	}
	return res.Status.Allowed, nil
}

// KubeOwners reads the objects owner() walks, as kaddie-sessions.
type KubeOwners struct {
	Dynamic   dynamic.Interface
	Discovery Discovery
}

func (k KubeOwners) Get(ctx context.Context, ref trigger.Ref) (map[string]any, error) {
	ctx, cancel := context.WithTimeout(ctx, getTimeout)
	defer cancel()
	res, err := k.Discovery.ResourceOfKind(ctx, ref.APIVersion, ref.Kind)
	switch {
	case errors.Is(err, ErrNotServed):
		return nil, trigger.ErrUnreadable
	case err != nil:
		return nil, fmt.Errorf("%w: %w", trigger.ErrTransient, err)
	}
	r := k.Dynamic.Resource(res.GVR)
	var obj *unstructured.Unstructured
	if res.Namespaced {
		obj, err = r.Namespace(ref.Namespace).Get(ctx, ref.Name, metav1.GetOptions{})
	} else {
		obj, err = r.Get(ctx, ref.Name, metav1.GetOptions{})
	}
	switch {
	case apierrors.IsForbidden(err) || apierrors.IsNotFound(err):
		return nil, trigger.ErrUnreadable
	case err != nil:
		return nil, fmt.Errorf("%w: %w", trigger.ErrTransient, err)
	}
	return obj.Object, nil
}

// KubeStatus writes sretriggers/status as the field owner FieldOwner.
type KubeStatus struct{ Client client.Client }

func (k KubeStatus) UpdateStatus(ctx context.Context, t *v1alpha1.SRETrigger) (*v1alpha1.SRETrigger, error) {
	ctx, cancel := context.WithTimeout(ctx, getTimeout)
	defer cancel()
	if err := k.Client.Status().Update(ctx, t, client.FieldOwner(FieldOwner)); err != nil {
		return nil, err
	}
	return t, nil
}

// KubeInformers runs shared dynamic informers, one per resource, stopped
// when their last handler goes.
type KubeInformers struct {
	Client dynamic.Interface

	mu     sync.Mutex
	shared map[schema.GroupVersionResource]*sharedInformer
}

type sharedInformer struct {
	informer cache.SharedIndexInformer
	cancel   context.CancelFunc
	refs     int
}

func (k *KubeInformers) Watch(res Resource, resync time.Duration, h Handler) (func(), error) {
	k.mu.Lock()
	si := k.shared[res.GVR]
	if si == nil {
		inf := dynamicinformer.NewFilteredDynamicInformer(k.Client, res.GVR, metav1.NamespaceAll, resync, cache.Indexers{}, nil).Informer()
		ctx, cancel := context.WithCancel(context.Background())
		si = &sharedInformer{informer: inf, cancel: cancel}
		if k.shared == nil {
			k.shared = map[schema.GroupVersionResource]*sharedInformer{}
		}
		k.shared[res.GVR] = si
		go inf.Run(ctx.Done())
	}
	si.refs++
	k.mu.Unlock()

	reg, err := si.informer.AddEventHandlerWithResyncPeriod(cache.ResourceEventHandlerFuncs{
		AddFunc:    func(o any) { h.Add(asUnstructured(o)) },
		UpdateFunc: func(_, o any) { h.Update(asUnstructured(o)) },
		DeleteFunc: func(o any) {
			if t, ok := o.(cache.DeletedFinalStateUnknown); ok {
				o = t.Obj
			}
			h.Delete(asUnstructured(o))
		},
	}, resync)
	if err != nil {
		k.release(res.GVR)
		return nil, err
	}
	stopped := make(chan struct{})
	go func() {
		if cache.WaitForCacheSync(stopped, reg.HasSynced) {
			h.Synced()
		}
	}()
	return func() {
		close(stopped)
		_ = si.informer.RemoveEventHandler(reg)
		k.release(res.GVR)
	}, nil
}

func (k *KubeInformers) release(gvr schema.GroupVersionResource) {
	k.mu.Lock()
	defer k.mu.Unlock()
	si := k.shared[gvr]
	if si == nil {
		return
	}
	if si.refs--; si.refs <= 0 {
		si.cancel()
		delete(k.shared, gvr)
	}
}

func asUnstructured(o any) *unstructured.Unstructured {
	u, _ := o.(*unstructured.Unstructured)
	if u == nil {
		return &unstructured.Unstructured{Object: map[string]any{}}
	}
	return u
}

var sreTriggers = Resource{GVR: v1alpha1.GroupVersion.WithResource("sretriggers"), Kind: "SRETrigger"}

// WatchTriggers feeds SRETrigger adds, updates and deletes to the evaluator
// until the returned stop is called.
func WatchTriggers(inf Informers, resync time.Duration, e *Evaluator) (func(), error) {
	return inf.Watch(sreTriggers, resync, triggerFeed{e})
}

type triggerFeed struct{ e *Evaluator }

func (f triggerFeed) typed(o *unstructured.Unstructured) *v1alpha1.SRETrigger {
	var t v1alpha1.SRETrigger
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(o.Object, &t); err != nil {
		f.e.log.Warn("cannot read SRETrigger", "name", o.GetName(), "error", err.Error())
		return nil
	}
	return &t
}

func (f triggerFeed) Add(o *unstructured.Unstructured)    { f.change(o) }
func (f triggerFeed) Update(o *unstructured.Unstructured) { f.change(o) }

func (f triggerFeed) change(o *unstructured.Unstructured) {
	if t := f.typed(o); t != nil {
		f.e.TriggerChanged(t)
	}
}

func (f triggerFeed) Delete(o *unstructured.Unstructured) {
	f.e.TriggerDeleted(o.GetName(), o.GetUID())
}
func (f triggerFeed) Synced() { f.e.TriggersSynced() }
