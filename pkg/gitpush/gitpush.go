// Package gitpush opens the pull request of each Git proposal that an operator
// approved (GitOps §9.2) and follows it until it is merged or closed (§9.4). It
// fetches the repository again, rebuilds the approved tree, pushes it as one
// commit on the base to a new branch, and records status.pr, or
// status.pushFailure when it can't push.
//
// It takes nothing from the render step but what the proposal records.
package gitpush

import (
	"cmp"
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
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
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
	// RecheckInterval is how often an open pull request is looked at when
	// nothing changes in the cluster.
	RecheckInterval time.Duration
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
type Step struct {
	Config
	known map[types.NamespacedName]*progress
}

func New(cfg Config) *Step { return &Step{cfg, map[types.NamespacedName]*progress{}} }

// Pending reports whether p is approved, and has no outcome yet or an open pull
// request.
func (s *Step) Pending(p *v1alpha1.SREProposal) bool {
	if p.Spec.Type != v1alpha1.ProposalTypeGit || p.Spec.Git == nil || p.DeletionTimestamp != nil {
		return false
	}
	if a := p.Status.Approval; a == nil || a.Phase != v1alpha1.ApprovalPhaseReadyForPR || a.ActedBy == "" {
		return false
	}
	if p.Status.PR != nil {
		return p.Status.PR.State == v1alpha1.PRStateOpen && p.Status.PR.Number != nil
	}
	return p.Status.PushFailure == nil
}

// Next returns how long the proposal can wait for its next Reconcile when
// nothing changes, or 0 when it can wait forever.
func (s *Step) Next(key types.NamespacedName) time.Duration {
	k := s.known[key]
	if k == nil || !k.settled || k.next.IsZero() {
		return 0
	}
	return max(time.Until(k.next), time.Millisecond)
}

// due reports whether p has to be looked at. now is the situation of p.
func (k *progress) due(now situation) bool {
	if !k.open && now.mode == v1alpha1.ModeEnabled && !now.expired {
		return true
	}
	return !k.settled || !k.seen.equal(now) || !k.next.IsZero() && !time.Now().Before(k.next)
}

// Reconcile opens the proposal's pull request if it is due, and brings an open
// one up to date. An error means that it is worth trying again later.
func (s *Step) Reconcile(ctx context.Context, key types.NamespacedName) (err error) {
	log := s.Log.With("proposal", key.Name)
	var k *progress
	defer func() {
		// The step parses what a git host sends.
		if p := recover(); p != nil {
			log.Error("pushing panicked", "panic", "redacted", "stack", string(debug.Stack()))
			err = &source.Retry{Reason: source.Internal}
		}
		if err != nil && ctx.Err() == nil {
			retry := &source.Retry{Reason: source.Internal}
			errors.As(err, &retry)
			switch {
			case k != nil && k.open:
				s.Metrics.failures.WithLabelValues(retry.Reason).Inc()
				log.Warn("the pull request is not up to date, will try again", "reason", retry.Reason, "detail", retry.Detail)
			case k != nil && k.stopped:
				log.Warn("could not look for a pull request that an earlier attempt opened, will try again", "reason", retry.Reason, "detail", retry.Detail)
			default:
				s.Metrics.failures.WithLabelValues(retry.Reason).Inc()
				log.Warn("no pull request yet, will try again", "reason", retry.Reason, "detail", retry.Detail)
			}
		}
		open := 0
		for _, k := range s.known {
			if k.open {
				open++
			}
		}
		s.Metrics.open.Set(float64(open))
	}()

	var cached v1alpha1.SREProposal
	if err := s.Cached.Get(ctx, key, &cached); client.IgnoreNotFound(err) != nil {
		return source.KubeError(err)
	} else if err != nil || !s.Pending(&cached) {
		delete(s.known, key)
		return nil
	}
	log = log.With("proposalUID", string(cached.UID), "sessionId", cached.Spec.SessionID, "repository", cached.Spec.Git.Repository)
	if k = s.known[key]; k == nil || k.uid != cached.UID {
		k = &progress{uid: cached.UID}
		s.known[key] = k
	}
	k.open = k.open || cached.Status.PR != nil
	cfg, err := configOf(ctx, s.Cached)
	if err != nil {
		return err
	}
	if !k.due(s.situationOf(cfg, &cached)) {
		return nil
	}

	k.settled = false
	before := k.trouble
	for range maxChecks {
		in, err := s.read(ctx, key)
		if err != nil || in == nil {
			return err
		}
		k.trouble = ""
		done, err := s.attempt(ctx, in, k, log)
		if err != nil {
			k.trouble = before
			return err
		}
		if done {
			if k.trouble != "" && k.trouble != before {
				s.Metrics.failures.WithLabelValues(k.trouble).Inc()
			}
			k.settled, k.seen, k.next = true, in.situation, time.Time{}
			if k.open {
				k.next = time.Now().Add(s.RecheckInterval)
				if at := in.proposal.CreationTimestamp.Add(s.Expiry); s.Expiry > 0 && !in.expired && at.Before(k.next) {
					k.next = at
				}
			}
			return nil
		}
	}
	return &source.Retry{Reason: reasonInputsChanged}
}

func configOf(ctx context.Context, from client.Reader) (*v1alpha1.SREConfig, error) {
	cfg := &v1alpha1.SREConfig{}
	if err := from.Get(ctx, client.ObjectKey{Name: v1alpha1.SREConfigName}, cfg); apierrors.IsNotFound(err) {
		return nil, nil
	} else if err != nil {
		return nil, source.KubeError(err)
	}
	return cfg, nil
}

// inputs are what an attempt is decided on.
type inputs struct {
	situation
	proposal *v1alpha1.SREProposal
	cfg      *v1alpha1.SREConfig
	// registered: entry is where the pull request is.
	registered bool
}

// read returns the inputs as they are now, or nil when nothing is left to do
// for the proposal.
func (s *Step) read(ctx context.Context, key types.NamespacedName) (*inputs, error) {
	p := &v1alpha1.SREProposal{}
	if err := s.Live.Get(ctx, key, p); apierrors.IsNotFound(err) {
		return nil, nil
	} else if err != nil {
		return nil, source.KubeError(err)
	}
	cfg, err := configOf(ctx, s.Live)
	if err != nil || !s.Pending(p) {
		return nil, err
	}
	return &inputs{situation: s.situationOf(cfg, p), proposal: p, cfg: cfg}, nil
}

// unchanged reports whether read would return in again.
func (s *Step) unchanged(ctx context.Context, in *inputs) (bool, error) {
	now, err := s.read(ctx, client.ObjectKeyFromObject(in.proposal))
	return now != nil && now.proposal.UID == in.proposal.UID && now.proposal.ResourceVersion == in.proposal.ResourceVersion &&
		now.equal(in.situation), err
}

// attempt takes the proposal from its live inputs to a recorded outcome, or its
// open pull request to where it should be. It is not done when the inputs
// changed on the way, and starts over then (G13).
//
// An earlier attempt may have ended anywhere, even after it opened the pull
// request and before it recorded that. So the pull request is looked for
// first, also when none may be opened now: an open one is still subject to the
// kill switch and to expiry.
func (s *Step) attempt(ctx context.Context, in *inputs, k *progress, log *slog.Logger) (done bool, err error) {
	p := in.proposal
	if p.Status.PR != nil {
		return s.follow(ctx, in, k, log)
	}

	refusal, err := s.mayPush(in, k)
	k.stopped = refusal != ""
	if err != nil || refusal != "" && !stops(refusal) || k.home.URL == "" {
		return true, err
	}
	in.registered = true
	host, err := s.open(ctx, k.home)
	if err != nil {
		var retry *source.Retry
		if !errors.As(err, &retry) {
			return false, err
		}
		switch {
		case (retry.Reason == source.HostNotSupported || retry.Reason == source.URLNotSupported) && refusal != "":
			// No pull request was opened there.
			return true, nil
		case retry.Reason == source.HostNotSupported:
			if same, err := s.unchanged(ctx, in); err != nil || !same {
				return false, err
			}
			return s.recordFailure(ctx, p, &failure{reason: source.HostNotSupported}, log)
		case retry.Reason == source.NoCredential && refusal != "":
			log.Warn("not pushed, and not known whether an earlier attempt opened a pull request", "reason", string(refusal), "detail", retry.Detail)
			return true, nil
		}
		return false, err
	}
	branch := branchOf(p)
	found, err := pullRequest(ctx, func(ctx context.Context) (githost.PullRequest, error) {
		return host.PullRequestFrom(ctx, branch, k.home.TargetBranch)
	})
	switch {
	case err == nil:
		return s.adopt(ctx, host, in, found, k, log)
	case !errors.Is(err, githost.ErrNoPullRequest):
		return false, pushError(err)
	case refusal != "":
		return true, s.warnOfBranch(ctx, host, branch, string(refusal), log)
	}
	return s.pushAndOpen(ctx, host, in, k, log)
}

// follow brings the recorded pull request up to date. Whoever may update
// sreproposals/status can write status.pr, so what it says only has to match:
// the branch and the commit come from the approved proposal, and the repository
// from SREConfig.
func (s *Step) follow(ctx context.Context, in *inputs, k *progress, log *slog.Logger) (done bool, err error) {
	st := in.proposal.Status.PR
	leave := func(reason, detail string) (bool, error) {
		k.trouble = reason
		log.Warn("the recorded pull request is left alone", "reason", reason, "detail", detail)
		return true, nil
	}
	pushed, err := approvedCommit(in.proposal, s.Signer)
	if err != nil {
		return false, checkError(err)
	}
	if st.HeadSHA != pushed.String() {
		return leave(reasonOtherCommit, "status.pr.headSHA is not the commit that the approval leads to, "+pushed.String())
	}
	home, registered := k.place(in.cfg, in.proposal)
	if home.URL == "" {
		return leave(string(gitproposal.UnregisteredRepository), "no entry of SREConfig says where the pull request is")
	}
	in.registered = registered
	host, err := s.open(ctx, home)
	if err != nil {
		return false, err
	}
	found, err := pullRequest(ctx, func(ctx context.Context) (githost.PullRequest, error) { return host.PullRequest(ctx, *st.Number) })
	if errors.Is(err, githost.ErrNoPullRequest) || err == nil && found.Branch != branchOf(in.proposal) {
		return leave(reasonNoPullRequest, "the registered repository shows no pull request with status.pr.number from the proposal's branch")
	}
	if err != nil {
		return false, pushError(err)
	}
	k.home = home
	return s.track(ctx, host, in, found, pushed, k, log)
}

// stops reports whether refusal leaves an open pull request of the proposal
// subject to the kill switch or to expiry.
func stops(refusal gitproposal.Refusal) bool {
	return refusal == gitproposal.Halted || refusal == gitproposal.ExecutionPaused || refusal == gitproposal.Expired
}

// mayPush returns why the proposal may not be pushed now, or "". It returns an
// error when only the git credential is missing, whose arrival nothing
// announces.
func (s *Step) mayPush(in *inputs, k *progress) (gitproposal.Refusal, error) {
	if in.cfg != nil {
		if entry, ok := gitproposal.RepositoryNamed(in.cfg.Spec.Repositories, in.proposal.Spec.Git.Repository); ok {
			k.home = entry
		}
	}
	var credential error
	refusals := gitproposal.CanPush(in.cfg, in.proposal, s.Expiry, time.Now(), func(url string) bool {
		credential = s.Hosts.Credential(url)
		return credential == nil
	})
	var stop gitproposal.Refusal
	for _, r := range refusals {
		switch {
		case stops(r):
			stop = cmp.Or(stop, r)
		case r == gitproposal.NoGitCredential:
		case r == gitproposal.RepositoryNotRegistered && k.home.URL != "":
			// k.home still says where a pull request would be.
		default:
			return r, nil
		}
	}
	switch {
	case stop != "":
		return stop, nil
	case credential != nil || len(refusals) == 0:
		return "", credential
	}
	return refusals[0], nil
}

// open returns the git host of repo once it is known to have the API that the
// credential is for.
func (s *Step) open(ctx context.Context, repo v1alpha1.Repository) (githost.Repository, error) {
	var host githost.Repository
	err := within(ctx, func(ctx context.Context) (err error) {
		host, err = s.Hosts.Open(ctx, repo)
		return err
	})
	if err != nil {
		return nil, err
	}
	if err := within(ctx, host.Recognize); err != nil {
		return nil, pushError(err)
	}
	return host, nil
}

// adopt goes on with a pull request that an earlier attempt opened and didn't
// record.
func (s *Step) adopt(ctx context.Context, host githost.Repository, in *inputs, found githost.PullRequest, k *progress, log *slog.Logger) (done bool, err error) {
	if title, _ := template.PullRequest(in.proposal, nil); found.Title != title {
		return false, pushError(githost.ErrPullRequestExists)
	}
	head, err := approvedCommit(in.proposal, s.Signer)
	if err != nil {
		return false, checkError(err)
	}
	return s.track(ctx, host, in, found, head, k, log)
}

// warnOfBranch logs that the branch exists and has no pull request, if so.
// kaddie-git-adapter deletes no branch: the credential needn't allow it.
func (s *Step) warnOfBranch(ctx context.Context, host githost.Repository, branch, reason string, log *slog.Logger) error {
	head, err := tipOf(ctx, host, branch)
	if errors.Is(err, gitrepo.ErrBranchNotFound) {
		return nil
	}
	if err != nil {
		return pushError(err)
	}
	log.Warn("the branch stays on the git host without a pull request", "reason", reason, "branch", branch, "headSHA", head.String())
	return nil
}

func (s *Step) pushAndOpen(ctx context.Context, host githost.Repository, in *inputs, k *progress, log *slog.Logger) (done bool, err error) {
	branch := branchOf(in.proposal)
	tip, err := tipOf(ctx, host, in.entry.TargetBranch)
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
	if now, err := tipOf(ctx, host, in.entry.TargetBranch); err != nil {
		return false, pushError(err)
	} else if now != tip {
		return false, nil
	}
	if failed != nil {
		if err := s.warnOfBranch(ctx, host, branch, failed.reason, log); err != nil {
			return false, err
		}
		return s.recordFailure(ctx, in.proposal, failed, log)
	}
	head, err := s.push(ctx, host, branch, made, log)
	if err != nil && !errors.As(err, &failed) {
		return false, err
	}

	if same, err := s.unchanged(ctx, in); err != nil || !same {
		return false, err
	}
	if failed != nil {
		return s.recordFailure(ctx, in.proposal, failed, log)
	}
	title, body := template.PullRequest(in.proposal, made.findings)
	pr, err := pullRequest(ctx, func(ctx context.Context) (githost.PullRequest, error) {
		return host.OpenPullRequest(ctx, githost.NewPullRequest{Branch: branch, Target: in.entry.TargetBranch, Title: title, Body: body, Label: label})
	})
	if err != nil {
		return false, pushError(err)
	}
	if err := within(ctx, func(ctx context.Context) error {
		return host.SetStatus(ctx, head, githost.Status{Context: statusName, State: githost.StatusSuccess, Description: template.ChecksPassed(made.findings)})
	}); err != nil {
		return false, pushError(err)
	}
	log = log.With("prNumber", pr.Number, "branch", branch, "headSHA", head.String())
	if err := s.recordPR(ctx, in.proposal, opened(in.proposal, pr, head), k, log); err != nil {
		return false, err
	}
	for _, f := range made.findings {
		s.Metrics.findings.WithLabelValues(string(f.Reason)).Inc()
	}
	return true, nil
}

func branchOf(p *v1alpha1.SREProposal) string { return branchPrefix + string(p.UID) }

func pullRequest(ctx context.Context, exchange func(context.Context) (githost.PullRequest, error)) (pr githost.PullRequest, err error) {
	err = within(ctx, func(ctx context.Context) (err error) {
		pr, err = exchange(ctx)
		return err
	})
	return pr, err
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

// recordPR makes st status.pr. It says what is on the git host, so nothing that
// happened to the proposal meanwhile, other than its deletion, stops that.
func (s *Step) recordPR(ctx context.Context, p *v1alpha1.SREProposal, st *v1alpha1.PRStatus, k *progress, log *slog.Logger) error {
	for range writeAttempts {
		if equality.Semantic.DeepEqual(p.Status.PR, st) {
			k.open = st.State == v1alpha1.PRStateOpen
			return nil
		}
		next := p.DeepCopy()
		next.Status.PR = st
		err := s.patchStatus(ctx, p, next)
		if err == nil {
			k.open = st.State == v1alpha1.PRStateOpen
			s.announce(p.Status.PR, st, log)
			return nil
		}
		if !apierrors.IsConflict(err) && !apierrors.IsNotFound(err) {
			return source.KubeError(err)
		}
		fresh := &v1alpha1.SREProposal{}
		if err := s.Live.Get(ctx, client.ObjectKeyFromObject(p), fresh); err != nil && !apierrors.IsNotFound(err) {
			return source.KubeError(err)
		}
		if fresh.UID != p.UID {
			k.open = false
			log.Warn("the proposal was deleted before its pull request was recorded", "state", string(st.State))
			return nil
		}
		if pr := fresh.Status.PR; pr != nil && pr.State != v1alpha1.PRStateOpen {
			k.open = false
			return nil
		}
		p = fresh
	}
	return &source.Retry{Reason: source.APIServer, Detail: string(metav1.StatusReasonConflict)}
}

// announce counts and logs the change of status.pr from before to after.
func (s *Step) announce(before, after *v1alpha1.PRStatus, log *slog.Logger) {
	if before == nil {
		s.Metrics.prs.WithLabelValues(actionOpened).Inc()
		log.Info("pull request opened", "headTreeSHA", after.HeadTreeSHA)
	}
	switch after.State {
	case v1alpha1.PRStateMerged:
		s.Metrics.prs.WithLabelValues(actionMerged).Inc()
		log.Info("pull request merged", "mergeCommitSHA", after.MergeCommitSHA)
	case v1alpha1.PRStateClosed:
		s.Metrics.prs.WithLabelValues(actionClosed).Inc()
		log.Info("pull request closed", "reason", after.ClosedReason)
	}
}

func (s *Step) patchStatus(ctx context.Context, p, next *v1alpha1.SREProposal) error {
	ctx, cancel := context.WithTimeout(ctx, writeTimeout)
	defer cancel()
	return s.Live.Status().Patch(ctx, next, client.MergeFromWithOptions(p, client.MergeFromWithOptimisticLock{}))
}
