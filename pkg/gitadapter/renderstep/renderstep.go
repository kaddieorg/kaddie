// Package renderstep renders each Git proposal that awaits approval, before
// and after its edits, and records the difference in status.render (GitOps
// §8). It writes nothing else.
package renderstep

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"runtime/debug"
	"slices"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/version"
	toolscache "k8s.io/client-go/tools/cache"
	"k8s.io/client-go/util/workqueue"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
)

// A failed attempt is repeated after a pause that doubles from minBackoff.
// maxBackoff is also how late an added git credential can be noticed.
const (
	minBackoff = time.Second
	maxBackoff = time.Minute
)

const (
	writeTimeout  = 30 * time.Second
	writeAttempts = 5
)

// Settings are the render step's keys of config.yaml.
type Settings struct {
	Limits sandbox.Limits
	// RepoBytes and RepoFiles cap the tree of the base commit.
	RepoBytes int64
	RepoFiles int
	Status    preview.Limits
	// RerenderOnConfigChange renders a proposal again when its repository entry
	// or an affected deploy path changes.
	RerenderOnConfigChange bool
	// Expiry is proposals.expirySeconds; zero never expires.
	Expiry time.Duration
}

type Config struct {
	Settings
	// Cached reads the SREProposals and the SREConfig that Run watches.
	Cached client.Reader
	// Live writes status.render, and reads a proposal again after a conflict.
	Live client.Client
	Mode interface {
		Mode(context.Context) (v1alpha1.Mode, error)
	}
	Discovery interface {
		ServerVersionWithContext(context.Context) (*version.Info, error)
		ServerGroupsAndResourcesWithContext(context.Context) ([]*metav1.APIGroup, []*metav1.APIResourceList, error)
	}
	Sandbox interface {
		Render(context.Context, sandbox.Request) ([]unstructured.Unstructured, error)
	}
	Credentials gitrepo.Credentials
	// NewClient builds the client of a git host's origin.
	NewClient func(*url.URL) (*egress.Client, error)
	// WorkDir is a directory of the step's own, at the same absolute path in the
	// sandbox. It is emptied around each render.
	WorkDir string
	Metrics *Metrics
	Log     *slog.Logger
}

// Step renders one proposal at a time: WorkDir holds one, and the sandbox's
// memory limit is for one.
type Step struct {
	Config
	recheck chan struct{}
	known   map[types.NamespacedName]*progress
	clients map[string]*egress.Client
}

// progress is what this process knows of a proposal. status.render doesn't
// say what it was rendered from, so another process renders once more.
type progress struct {
	uid    types.UID
	inputs [sha256.Size]byte
	// done: status.render holds the render of inputs.
	done bool
	// interruptions counts the renders during which the sandbox went away.
	interruptions int
}

func New(cfg Config) *Step {
	return &Step{
		Config:  cfg,
		recheck: make(chan struct{}, 1),
		known:   map[types.NamespacedName]*progress{},
		clients: map[string]*egress.Client{},
	}
}

// Recheck makes Run look at every proposal again. Call it when the mode
// changes.
func (s *Step) Recheck() {
	select {
	case s.recheck <- struct{}{}:
	default:
	}
}

// Run renders until ctx ends. informers are those Cached reads, synced.
func (s *Step) Run(ctx context.Context, informers cache.Informers) error {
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
		{&v1alpha1.SREConfig{}, func(any) { s.Recheck() }},
	} {
		informer, err := informers.GetInformer(ctx, watched.object)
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
	go s.enqueueAll(ctx, queue)

	for {
		key, shutdown := queue.Get()
		if shutdown || ctx.Err() != nil {
			return nil
		}
		if err := s.Reconcile(ctx, key); err != nil {
			queue.AddRateLimited(key)
		} else {
			queue.Forget(key)
		}
		queue.Done(key)
	}
}

func (s *Step) enqueueAll(ctx context.Context, queue workqueue.TypedInterface[types.NamespacedName]) {
	for {
		select {
		case <-ctx.Done():
			return
		case <-s.recheck:
		}
		var list v1alpha1.SREProposalList
		if err := s.Cached.List(ctx, &list); err != nil {
			s.Log.Error("list the proposals", "reason", apierrors.ReasonForError(err))
			continue
		}
		for i := range list.Items {
			if s.awaitsApproval(&list.Items[i]) {
				queue.Add(client.ObjectKeyFromObject(&list.Items[i]))
			}
		}
	}
}

// awaitsApproval reports whether p is a Git proposal whose status.render may
// still change (GitOps §7.2, §8.1).
func (s *Step) awaitsApproval(p *v1alpha1.SREProposal) bool {
	return p.Spec.Type == v1alpha1.ProposalTypeGit && p.Spec.Git != nil &&
		p.Status.Approval == nil && p.Status.PR == nil && p.Status.PushFailure == nil &&
		p.DeletionTimestamp == nil && !p.Expired(s.Expiry, time.Now())
}

// Reconcile renders the proposal if it needs it. An error means that it is
// worth trying again later.
func (s *Step) Reconcile(ctx context.Context, key types.NamespacedName) (err error) {
	log := s.Log.With("proposal", key.Name)
	started := time.Now()
	defer func() {
		// The step parses what a git host and the sandbox send.
		if p := recover(); p != nil {
			log.Error("rendering panicked", "panic", "redacted", "stack", string(debug.Stack()))
			err = &retryError{reason: reasonInternal}
		}
		if err != nil && ctx.Err() == nil {
			retry := &retryError{reason: reasonInternal}
			errors.As(err, &retry)
			s.Metrics.renders.WithLabelValues(phaseRetried, retry.reason).Inc()
			log.Warn("render not recorded, will try again", "reason", retry.reason, "detail", retry.detail)
		}
	}()

	var p v1alpha1.SREProposal
	if err := s.Cached.Get(ctx, key, &p); err != nil {
		if !apierrors.IsNotFound(err) {
			return kubeError(err)
		}
		delete(s.known, key)
		return nil
	}
	if !s.awaitsApproval(&p) {
		delete(s.known, key)
		return nil
	}
	log = log.With("proposalUID", string(p.UID), "sessionId", p.Spec.SessionID, "repository", p.Spec.Git.Repository)

	repo, err := s.repository(ctx, p.Spec.Git)
	if err != nil {
		return err
	}
	if repo == nil {
		log.Info("not rendered", "reason", string(gitproposal.UnregisteredRepository))
		return nil
	}
	known := s.known[key]
	if inputs := inputsOf(repo, p.Spec.Git); known == nil || known.uid != p.UID || known.inputs != inputs {
		known = &progress{uid: p.UID, inputs: inputs}
		s.known[key] = known
	}
	if p.Status.Render != nil && (known.done || !s.RerenderOnConfigChange) {
		return nil
	}

	status, err := s.render(ctx, &p, *repo, known)
	if errors.Is(err, errHalted) {
		return nil
	}
	if err != nil {
		return err
	}
	known.interruptions = 0
	s.Metrics.renders.WithLabelValues(string(status.Phase), status.Reason).Inc()
	s.Metrics.requests.Observe(float64(len(status.Requests)))
	outcome, err := s.record(ctx, &p, status, known.inputs)
	if err != nil {
		return err
	}
	known.done = outcome == outcomeWritten || outcome == outcomeUnchanged
	log.Info("rendered", "outcome", outcome, "phase", string(status.Phase), "reason", status.Reason, "headTreeSHA", status.HeadTreeSHA,
		"deployPaths", len(status.DeployPaths), "requests", len(status.Requests), "seconds", time.Since(started).Seconds())
	return nil
}

// repository returns the registered entry that g names, or nil.
func (s *Step) repository(ctx context.Context, g *v1alpha1.GitProposal) (*v1alpha1.Repository, error) {
	var cfg v1alpha1.SREConfig
	if err := s.Cached.Get(ctx, client.ObjectKey{Name: v1alpha1.SREConfigName}, &cfg); err != nil {
		if apierrors.IsNotFound(err) {
			return nil, nil
		}
		return nil, kubeError(err)
	}
	i := slices.IndexFunc(cfg.Spec.Repositories, func(r v1alpha1.Repository) bool { return r.Name == g.Repository })
	if i < 0 {
		return nil, nil
	}
	return &cfg.Spec.Repositories[i], nil
}

// inputsOf identifies what a render depends on besides the proposal's spec,
// which can't change.
func inputsOf(repo *v1alpha1.Repository, g *v1alpha1.GitProposal) [sha256.Size]byte {
	used := v1alpha1.Repository{URL: repo.URL, TargetBranch: repo.TargetBranch, DeployPaths: gitproposal.AffectedDeployPaths(repo.DeployPaths, g.Edits)}
	encoded, _ := json.Marshal(used) // Strings only, so it can't fail.
	return sha256.Sum256(encoded)
}

// checkMode returns errHalted when nothing may be rendered (GitOps §11.1).
// The change back starts a Recheck.
func (s *Step) checkMode(ctx context.Context) error {
	mode, err := s.Mode.Mode(ctx)
	if err != nil {
		return kubeError(err)
	}
	if mode != v1alpha1.ModeEnabled && mode != v1alpha1.ModeExecutionPaused {
		return errHalted
	}
	return nil
}

const (
	outcomeWritten   = "written"
	outcomeUnchanged = "unchanged"
	// outcomeDropped: the proposal, its inputs or the mode changed meanwhile.
	// That change brings the proposal back if it still needs a render.
	outcomeDropped = "dropped"
)

// record writes status to status.render of p, as it was read before the
// render, unless p has been decided on since.
func (s *Step) record(ctx context.Context, p *v1alpha1.SREProposal, status v1alpha1.RenderStatus, inputs [sha256.Size]byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	uid := p.UID
	for range writeAttempts {
		if p.UID != uid || !s.awaitsApproval(p) {
			return outcomeDropped, nil
		}
		repo, err := s.repository(ctx, p.Spec.Git)
		if err != nil {
			return "", err
		}
		if repo == nil || inputsOf(repo, p.Spec.Git) != inputs {
			return outcomeDropped, nil
		}
		if sameRender(p.Status.Render, status) {
			return outcomeUnchanged, nil
		}
		if err := s.checkMode(ctx); errors.Is(err, errHalted) {
			return outcomeDropped, nil
		} else if err != nil {
			return "", err
		}
		next := p.DeepCopy()
		next.Status.Render = &status
		err = s.Live.Status().Patch(ctx, next, client.MergeFromWithOptions(p, client.MergeFromWithOptimisticLock{}))
		switch {
		case err == nil:
			return outcomeWritten, nil
		case !apierrors.IsConflict(err) && !apierrors.IsNotFound(err):
			return "", kubeError(err)
		}
		fresh := &v1alpha1.SREProposal{}
		if err := s.Live.Get(ctx, client.ObjectKeyFromObject(p), fresh); apierrors.IsNotFound(err) {
			return outcomeDropped, nil
		} else if err != nil {
			return "", kubeError(err)
		}
		p = fresh
	}
	return "", &retryError{reason: reasonAPIServer, detail: string(metav1.StatusReasonConflict)}
}

func sameRender(recorded *v1alpha1.RenderStatus, status v1alpha1.RenderStatus) bool {
	if recorded == nil {
		return false
	}
	old := *recorded
	old.RenderedAt, status.RenderedAt = nil, nil
	return equality.Semantic.DeepEqual(old, status)
}
