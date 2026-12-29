// Package gitpush opens the pull request of each Git proposal that an operator
// approved (GitOps §9.2). It fetches the repository again, rebuilds the
// approved tree, pushes it as one commit on the base to a new branch, and
// records status.pr, or status.pushFailure when it may not push.
//
// It takes nothing from the render step but what the proposal records.
package gitpush

import (
	"context"
	"errors"
	"log/slog"
	"runtime/debug"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"k8s.io/apimachinery/pkg/api/equality"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/source"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitpush/template"
)

const (
	branchPrefix = "kaddie/"
	label        = "kaddie-generated"
	statusName   = "kaddie/static-checks"

	// maxChecks is how often one attempt starts over because its inputs changed.
	maxChecks = 3

	hostTimeout   = 2 * time.Minute
	writeTimeout  = 30 * time.Second
	writeAttempts = 5
)

type Config struct {
	// RepoBytes and RepoFiles cap the tree of the base commit.
	RepoBytes int64
	RepoFiles int
	// Expiry is proposals.expirySeconds; zero never expires.
	Expiry time.Duration
	// Cached says which proposals are worth a look. Live decides.
	Cached client.Reader
	Live   client.Client
	Hosts  *source.Hosts
	// Signer signs the commits. nil leaves them unsigned.
	Signer *Signer
	// WorkDir is a directory of the step's own. It is emptied around each push.
	WorkDir string
	Metrics *Metrics
	Log     *slog.Logger
}

// Step pushes one proposal at a time.
type Step struct{ Config }

func New(cfg Config) *Step { return &Step{cfg} }

// Pending reports whether p is approved and has no outcome yet.
func (s *Step) Pending(p *v1alpha1.SREProposal) bool {
	return p.Spec.Type == v1alpha1.ProposalTypeGit && p.Spec.Git != nil && p.DeletionTimestamp == nil &&
		p.Status.Approval != nil && p.Status.Approval.Phase == v1alpha1.ApprovalPhaseReadyForPR &&
		p.Status.PR == nil && p.Status.PushFailure == nil && !p.Expired(s.Expiry, time.Now())
}

// Reconcile opens the proposal's pull request if it is due. An error means
// that it is worth trying again later.
func (s *Step) Reconcile(ctx context.Context, key types.NamespacedName) (err error) {
	log := s.Log.With("proposal", key.Name)
	defer func() {
		// The step parses what a git host sends.
		if p := recover(); p != nil {
			log.Error("pushing panicked", "panic", "redacted", "stack", string(debug.Stack()))
			err = &source.Retry{Reason: source.Internal}
		}
		if err != nil && ctx.Err() == nil {
			retry := &source.Retry{Reason: source.Internal}
			errors.As(err, &retry)
			s.Metrics.failures.WithLabelValues(retry.Reason).Inc()
			log.Warn("no pull request yet, will try again", "reason", retry.Reason, "detail", retry.Detail)
		}
	}()

	var cached v1alpha1.SREProposal
	if err := s.Cached.Get(ctx, key, &cached); apierrors.IsNotFound(err) {
		return nil
	} else if err != nil {
		return source.KubeError(err)
	}
	if !s.Pending(&cached) {
		return nil
	}
	log = log.With("proposalUID", string(cached.UID), "sessionId", cached.Spec.SessionID, "repository", cached.Spec.Git.Repository)
	for range maxChecks {
		if done, err := s.attempt(ctx, key, log); done || err != nil {
			return err
		}
	}
	return &source.Retry{Reason: reasonInputsChanged}
}

// inputs are what a push is decided on.
type inputs struct {
	proposal *v1alpha1.SREProposal
	repo     v1alpha1.Repository
}

// read returns the inputs as they are now, or nil when the proposal may not be
// pushed. A later change that allows it brings the proposal here again, except
// for a git credential, which is an error to try again.
func (s *Step) read(ctx context.Context, key types.NamespacedName) (*inputs, error) {
	p, cfg := &v1alpha1.SREProposal{}, &v1alpha1.SREConfig{}
	if err := s.Live.Get(ctx, key, p); apierrors.IsNotFound(err) {
		return nil, nil
	} else if err != nil {
		return nil, source.KubeError(err)
	}
	if err := s.Live.Get(ctx, client.ObjectKey{Name: v1alpha1.SREConfigName}, cfg); apierrors.IsNotFound(err) {
		cfg = nil
	} else if err != nil {
		return nil, source.KubeError(err)
	}
	var credential error
	refusals := gitproposal.CanPush(cfg, p, s.Expiry, time.Now(), func(url string) bool {
		credential = s.Hosts.Credential(url)
		return credential == nil
	})
	if len(refusals) == 1 && refusals[0] == gitproposal.NoGitCredential {
		return nil, credential
	}
	if len(refusals) > 0 || p.DeletionTimestamp != nil {
		return nil, nil
	}
	repo, _ := gitproposal.RepositoryNamed(cfg.Spec.Repositories, p.Spec.Git.Repository)
	return &inputs{p, repo}, nil
}

// unchanged reports whether read would return in again.
func (s *Step) unchanged(ctx context.Context, in *inputs) (bool, error) {
	now, err := s.read(ctx, client.ObjectKeyFromObject(in.proposal))
	return now != nil && now.proposal.UID == in.proposal.UID && now.proposal.ResourceVersion == in.proposal.ResourceVersion &&
		equality.Semantic.DeepEqual(now.repo, in.repo), err
}

// attempt takes the proposal from its live inputs to a recorded outcome. It is
// not done when the inputs changed on the way, and starts over then (G13).
//
// An earlier attempt may have ended anywhere. The commit depends on the
// proposal alone, so this one builds the same commit, finds it on the branch,
// and goes on from there.
func (s *Step) attempt(ctx context.Context, key types.NamespacedName, log *slog.Logger) (done bool, err error) {
	in, err := s.read(ctx, key)
	if err != nil || in == nil {
		return true, err
	}
	host, err := s.Hosts.Open(in.repo)
	if err != nil {
		return false, err
	}
	// Before anything that sends the credential to the host's API.
	if err := within(ctx, host.Recognize); err != nil {
		return false, pushError(err)
	}
	tip, err := tipOf(ctx, host, in.repo.TargetBranch)
	if err != nil {
		return false, pushError(err)
	}
	made, err := s.check(ctx, host, in, tip)
	var failed *failure
	if err != nil && !errors.As(err, &failed) {
		return false, err
	}

	if same, err := s.unchanged(ctx, in); err != nil || !same {
		return false, err
	}
	if now, err := tipOf(ctx, host, in.repo.TargetBranch); err != nil {
		return false, pushError(err)
	} else if now != tip {
		return false, nil
	}
	if failed != nil {
		return s.recordFailure(ctx, in.proposal, failed, log)
	}
	branch := branchPrefix + string(in.proposal.UID)
	head, err := s.push(ctx, host, branch, made, log)
	if err != nil {
		return false, err
	}

	if same, err := s.unchanged(ctx, in); err != nil || !same {
		return false, err
	}
	title, body := template.PullRequest(in.proposal, made.findings)
	var pr githost.PullRequest
	if err := within(ctx, func(ctx context.Context) (err error) {
		pr, err = host.OpenPullRequest(ctx, githost.NewPullRequest{Branch: branch, Target: in.repo.TargetBranch, Title: title, Body: body, Label: label})
		return err
	}); err != nil {
		return false, pushError(err)
	}
	if err := within(ctx, func(ctx context.Context) error {
		return host.SetStatus(ctx, head, githost.Status{Context: statusName, State: githost.StatusSuccess, Description: template.ChecksPassed(made.findings)})
	}); err != nil {
		return false, pushError(err)
	}
	return true, s.recordPR(ctx, in.proposal, &v1alpha1.PRStatus{
		URL: pr.URL, Number: &pr.Number, Branch: branch, HeadSHA: head.String(),
		BaseSHA: in.proposal.Spec.Git.BaseSHA, HeadTreeSHA: made.commit.TreeHash.String(), State: v1alpha1.PRStateOpen,
		DeployPaths: deployPaths(in.proposal.Status.Render),
	}, made.findings, log)
}

func deployPaths(r *v1alpha1.RenderStatus) (out []v1alpha1.PRDeployPath) {
	if r == nil {
		return nil
	}
	for _, d := range r.DeployPaths {
		out = append(out, v1alpha1.PRDeployPath{Name: d.Name, Namespace: d.Namespace})
	}
	return out
}

func tipOf(ctx context.Context, host githost.Repository, branch string) (tip plumbing.Hash, err error) {
	err = within(ctx, func(ctx context.Context) (err error) {
		tip, err = host.Tip(ctx, branch)
		return err
	})
	return tip, err
}

// within gives one exchange with the git host its time.
func within(ctx context.Context, exchange func(context.Context) error) error {
	ctx, cancel := context.WithTimeout(ctx, hostTimeout)
	defer cancel()
	return exchange(ctx)
}

// recordFailure closes the proposal with status.pushFailure. A proposal that
// changed since it was read is checked again instead.
func (s *Step) recordFailure(ctx context.Context, p *v1alpha1.SREProposal, failed *failure, log *slog.Logger) (done bool, err error) {
	now := metav1.Now().Rfc3339Copy()
	next := p.DeepCopy()
	next.Status.PushFailure = &v1alpha1.PushFailure{Reason: failed.reason, Details: failed.details, At: &now}
	switch err := s.patchStatus(ctx, p, next); {
	case apierrors.IsConflict(err), apierrors.IsNotFound(err):
		return false, nil
	case err != nil:
		return false, source.KubeError(err)
	}
	s.Metrics.failures.WithLabelValues(failed.reason).Inc()
	log.Error("not pushed", "reason", failed.reason, "check", failed.check())
	return true, nil
}

// recordPR writes status.pr. The pull request is open, so nothing that
// happened to the proposal meanwhile, other than its deletion, stops that.
func (s *Step) recordPR(ctx context.Context, p *v1alpha1.SREProposal, pr *v1alpha1.PRStatus, findings []gitproposal.Finding, log *slog.Logger) error {
	log = log.With("prNumber", *pr.Number, "branch", pr.Branch, "headSHA", pr.HeadSHA, "headTreeSHA", pr.HeadTreeSHA)
	uid := p.UID
	for range writeAttempts {
		next := p.DeepCopy()
		next.Status.PR = pr
		err := s.patchStatus(ctx, p, next)
		if err == nil {
			s.Metrics.prs.WithLabelValues(actionOpened).Inc()
			for _, f := range findings {
				s.Metrics.findings.WithLabelValues(string(f.Reason)).Inc()
			}
			log.Info("pull request opened", "riskFindings", len(findings))
			return nil
		}
		if !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
			return source.KubeError(err)
		}
		fresh := &v1alpha1.SREProposal{}
		if err := s.Live.Get(ctx, client.ObjectKeyFromObject(p), fresh); err != nil && !apierrors.IsNotFound(err) {
			return source.KubeError(err)
		}
		if fresh.UID != uid {
			log.Warn("the proposal was deleted while its pull request was opened")
			return nil
		}
		if fresh.Status.PR != nil {
			return nil
		}
		p = fresh
	}
	return &source.Retry{Reason: source.APIServer, Detail: string(metav1.StatusReasonConflict)}
}

func (s *Step) patchStatus(ctx context.Context, p, next *v1alpha1.SREProposal) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return s.Live.Status().Patch(ctx, next, client.MergeFromWithOptions(p, client.MergeFromWithOptimisticLock{}))
}
