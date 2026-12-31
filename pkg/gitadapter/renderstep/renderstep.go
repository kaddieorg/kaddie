// Package renderstep renders each Git proposal that awaits approval, before
// and after its edits, and records the difference in status.render (GitOps
// §8). It writes nothing else.
package renderstep

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"log/slog"
	"runtime/debug"
	"time"

	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/version"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/source"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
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
	// or a deploy path that was rendered for it changes.
	RerenderOnConfigChange bool
	// Expiry is proposals.expirySeconds; zero never expires.
	Expiry time.Duration
}

type Config struct {
	Settings
	// Cached reads the SREProposals and the SREConfig.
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
		Render(context.Context, sandbox.Request) (sandbox.Rendered, error)
	}
	Hosts *source.Hosts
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
	known map[types.NamespacedName]*progress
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
	return &Step{Config: cfg, known: map[types.NamespacedName]*progress{}}
}

// Pending reports whether p is a Git proposal whose status.render may
// still change (GitOps §7.2, §8.1).
func (s *Step) Pending(p *v1alpha1.SREProposal) bool {
	return p.Spec.Type == v1alpha1.ProposalTypeGit && p.Spec.Git != nil &&
		p.Status.Approval == nil && p.Status.PR == nil && p.Status.PushFailure == nil &&
		p.DeletionTimestamp == nil && !p.Expired(s.Expiry, time.Now())
}

// Next returns 0: only a change makes a proposal due.
func (s *Step) Next(types.NamespacedName) time.Duration { return 0 }

// Reconcile renders the proposal if it needs it. An error means that it is
// worth trying again later.
func (s *Step) Reconcile(ctx context.Context, key types.NamespacedName) (err error) {
	log := s.Log.With("proposal", key.Name)
	started := time.Now()
	defer func() {
		// The step parses what a git host and the sandbox send.
		if p := recover(); p != nil {
			log.Error("rendering panicked", "panic", "redacted", "stack", string(debug.Stack()))
			err = &source.Retry{Reason: source.Internal}
		}
		if err != nil && ctx.Err() == nil {
			retry := &source.Retry{Reason: source.Internal}
			errors.As(err, &retry)
			s.Metrics.renders.WithLabelValues(phaseRetried, retry.Reason).Inc()
			log.Warn("render not recorded, will try again", "reason", retry.Reason, "detail", retry.Detail)
		}
	}()

	var p v1alpha1.SREProposal
	if err := s.Cached.Get(ctx, key, &p); err != nil {
		if !apierrors.IsNotFound(err) {
			return source.KubeError(err)
		}
		delete(s.known, key)
		return nil
	}
	if !s.Pending(&p) {
		delete(s.known, key)
		return nil
	}
	log = log.With("proposalUID", string(p.UID), "sessionId", p.Spec.SessionID, "repository", p.Spec.Git.Repository)

	repo, err := s.repository(ctx, p.Spec.Git)
	if err != nil {
		return err
	}
	if repo == nil {
		// A change of SREConfig brings the proposal here again.
		log.Info("not rendered", "reason", string(gitproposal.UnregisteredRepository))
		_, err := s.record(ctx, &p, unregistered(p.Spec.Git.Repository), inputsOf(nil, p.Spec.Git))
		return err
	}
	known := s.known[key]
	if inputs := inputsOf(repo, p.Spec.Git); known == nil || known.uid != p.UID || known.inputs != inputs {
		known = &progress{uid: p.UID, inputs: inputs}
		s.known[key] = known
	}
	if hasRender(&p) && (known.done || !s.RerenderOnConfigChange) {
		return nil
	}

	status, err := s.render(ctx, &p, *repo, known)
	if errors.Is(err, errHalted) {
		return nil
	}
	if err != nil {
		var retry *source.Retry
		if errors.As(err, &retry) {
			if waiting := waitingFor(retry, *repo, s.Hosts.Secret()); waiting != nil {
				if _, err := s.record(ctx, &p, *waiting, known.inputs); err != nil {
					return err
				}
			}
		}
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
		return nil, source.KubeError(err)
	}
	repo, ok := gitproposal.RepositoryNamed(cfg.Spec.Repositories, g.Repository)
	if !ok {
		return nil, nil
	}
	return &repo, nil
}

// inputsOf identifies what a render depends on besides the proposal's spec,
// which can't change. It is zero without a registered repository.
func inputsOf(repo *v1alpha1.Repository, g *v1alpha1.GitProposal) [sha256.Size]byte {
	if repo == nil {
		return [sha256.Size]byte{}
	}
	paths, _ := toRender(repo.DeployPaths, g.Edits)
	used := v1alpha1.Repository{URL: repo.URL, TargetBranch: repo.TargetBranch, DeployPaths: paths}
	encoded, _ := json.Marshal(used) // Strings only, so it can't fail.
	return sha256.Sum256(encoded)
}

// checkMode returns errHalted when nothing may be rendered (GitOps §11.1).
// The change back brings the proposal here again.
func (s *Step) checkMode(ctx context.Context) error {
	mode, err := s.Mode.Mode(ctx)
	if err != nil {
		return source.KubeError(err)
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

// hasRender reports whether status.render of p holds the outcome of a render.
func hasRender(p *v1alpha1.SREProposal) bool {
	return p.Status.Render != nil && p.Status.Render.Phase != v1alpha1.RenderPhaseWaiting
}

// record writes status to status.render of p, as it was read before the
// render, unless p has been decided on since. Waiting replaces no outcome: an
// operator can still review the last render while the next one can't start.
func (s *Step) record(ctx context.Context, p *v1alpha1.SREProposal, status v1alpha1.RenderStatus, inputs [sha256.Size]byte) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	uid := p.UID
	for range writeAttempts {
		if p.UID != uid || !s.Pending(p) {
			return outcomeDropped, nil
		}
		repo, err := s.repository(ctx, p.Spec.Git)
		if err != nil {
			return "", err
		}
		if inputsOf(repo, p.Spec.Git) != inputs {
			return outcomeDropped, nil
		}
		if status.Phase == v1alpha1.RenderPhaseWaiting && hasRender(p) {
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
			return "", source.KubeError(err)
		}
		fresh := &v1alpha1.SREProposal{}
		if err := s.Live.Get(ctx, client.ObjectKeyFromObject(p), fresh); apierrors.IsNotFound(err) {
			return outcomeDropped, nil
		} else if err != nil {
			return "", source.KubeError(err)
		}
		p = fresh
	}
	return "", &source.Retry{Reason: source.APIServer, Detail: string(metav1.StatusReasonConflict)}
}

func sameRender(recorded *v1alpha1.RenderStatus, status v1alpha1.RenderStatus) bool {
	if recorded == nil {
		return false
	}
	old := *recorded
	old.RenderedAt, status.RenderedAt = nil, nil
	return equality.Semantic.DeepEqual(old, status)
}
