package gitadapter

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// A failed attempt is repeated after a pause that doubles from minBackoff.
// maxBackoff is also how late an added git credential can be noticed.
const (
	minBackoff = time.Second
	maxBackoff = time.Minute
)

// step is one part of what kaddie-git-adapter does with a proposal.
type step interface {
	// Pending reports whether the step may still act on the proposal.
	Pending(*v1alpha1.SREProposal) bool
	// Reconcile acts on the proposal if it is due. An error means that it is
	// worth trying again later.
	Reconcile(context.Context, types.NamespacedName) error
	// Next returns how long after a Reconcile without an error the proposal is
	// due again if nothing changes, or 0.
	Next(types.NamespacedName) time.Duration
}

// worker takes proposals through the steps, one proposal at a time: the work
// volume has room for the trees of one, and the sandbox can read all of it.
type worker struct {
	cache   cache.Cache
	steps   []step
	recheck chan struct{}
	log     *slog.Logger
}

func newWorker(c cache.Cache, log *slog.Logger, steps ...step) *worker {
	return &worker{cache: c, steps: steps, recheck: make(chan struct{}, 1), log: log}
}

// Recheck makes Run look at every proposal again.
func (w *worker) Recheck() {
	select {
	case w.recheck <- struct{}{}:
	default:
	}
}

// Run works until ctx ends. The informers of the cache are synced.
func (w *worker) Run(ctx context.Context) error {
	queue := workqueue.NewTypedRateLimitingQueue(
		workqueue.NewTypedItemExponentialFailureRateLimiter[types.NamespacedName](minBackoff, maxBackoff))
	defer queue.ShutDown()
	defer context.AfterFunc(ctx, queue.ShutDown)()

	proposal := func(o any) {
		if name, err := toolscache.DeletionHandlingObjectToName(o); err == nil {
			queue.Add(types.NamespacedName(name))
		}
	}
	for _, watched := range []struct {
		object client.Object
		notify func(any)
	}{
		{&v1alpha1.SREProposal{}, proposal},
		{&v1alpha1.SREConfig{}, func(any) { w.Recheck() }},
	} {
		informer, err := w.cache.GetInformer(ctx, watched.object)
		if err != nil {
			return fmt.Errorf("watch %T: %w", watched.object, err)
		}
		handler, err := informer.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
			AddFunc:    watched.notify,
			UpdateFunc: func(_, o any) { watched.notify(o) },
			DeleteFunc: watched.notify,
		})
		if err != nil {
			return fmt.Errorf("watch %T: %w", watched.object, err)
		}
		defer func() { _ = informer.RemoveEventHandler(handler) }()
	}
	go w.enqueueAll(ctx, queue)

	for {
		key, shutdown := queue.Get()
		if shutdown || ctx.Err() != nil {
			return nil
		}
		failed := false
		for _, s := range w.steps {
			failed = s.Reconcile(ctx, key) != nil || failed
		}
		if failed {
			queue.AddRateLimited(key)
		} else {
			queue.Forget(key)
			for _, s := range w.steps {
				if next := s.Next(key); next > 0 {
					queue.AddAfter(key, next)
				}
			}
		}
		queue.Done(key)
	}
}

func (w *worker) enqueueAll(ctx context.Context, queue workqueue.TypedInterface[types.NamespacedName]) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-w.recheck:
		}
		var list v1alpha1.SREProposalList
		if err := w.cache.List(ctx, &list); err != nil {
			w.log.Error("list the proposals", "reason", apierrors.ReasonForError(err))
			continue
		}
		for i := range list.Items {
			for _, s := range w.steps {
				if s.Pending(&list.Items[i]) {
					queue.Add(client.ObjectKeyFromObject(&list.Items[i]))
				}
			}
		}
	}
}
