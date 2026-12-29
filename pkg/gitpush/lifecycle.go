package gitpush

import (
	"context"
	"errors"
	"log/slog"
	"net/url"
	"slices"
	"strings"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"k8s.io/apimachinery/pkg/api/equality"
	"k8s.io/apimachinery/pkg/types"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitpush/template"
	"github.com/kaddieorg/kaddie/pkg/killswitch"
)

// Values of status.pr.closedReason.
const (
	closedForeignCommit = "ForeignCommit"
	closedExpired       = "Expired"
	closedHalted        = "Halted"
	// closedByReviewer is the only one that stands for a person's decision:
	// kaddie-tools then refuses the same edits.
	closedByReviewer = "ClosedByReviewer"
)

// situation is what decides, besides the git host, what becomes of a pull
// request. A change of it is a reason to look at the pull request again.
type situation struct {
	mode    v1alpha1.Mode
	expired bool
	// entry is the proposal's repository entry. It is set only while the mode is
	// Enabled, because in any other mode a change of it causes no check.
	entry v1alpha1.Repository
}

func (s *Step) situationOf(cfg *v1alpha1.SREConfig, p *v1alpha1.SREProposal) situation {
	out := situation{mode: killswitch.Effective(cfg), expired: p.Expired(s.Expiry, time.Now())}
	if out.mode == v1alpha1.ModeEnabled {
		out.entry, _ = gitproposal.RepositoryNamed(cfg.Spec.Repositories, p.Spec.Git.Repository)
	}
	return out
}

func (s situation) equal(other situation) bool {
	return s.mode == other.mode && s.expired == other.expired && equality.Semantic.DeepEqual(s.entry, other.entry)
}

// closeReason is why kaddie-git-adapter closes an open pull request whose
// branch is at head, or "". pushed is the commit that it pushed.
func (s situation) closeReason(pushed, head string) string {
	switch {
	case s.mode == v1alpha1.ModeHalted:
		return closedHalted
	case s.expired:
		return closedExpired
	case head != pushed:
		return closedForeignCommit
	}
	return ""
}

// progress is what this process knows of an approved proposal. Another process
// starts without it, and looks once more.
type progress struct {
	uid types.UID
	// open: status.pr says that the pull request is open.
	open bool
	// settled: nothing is left to do in the situation seen, until next.
	settled bool
	seen    situation
	next    time.Time
	// home is the repository entry that the pull request was opened with. It
	// stays when the entry changes or goes away.
	home v1alpha1.Repository
	// told is when the commit got the status that a comment explains.
	told time.Time
}

// locate returns where the pull request with the recorded URL is, and whether
// the entry of its repository still names that place.
func (k *progress) locate(cfg *v1alpha1.SREConfig, p *v1alpha1.SREProposal) (home v1alpha1.Repository, registered bool) {
	var entry v1alpha1.Repository
	if cfg != nil {
		entry, registered = gitproposal.RepositoryNamed(cfg.Spec.Repositories, p.Spec.Git.Repository)
	}
	recorded, _, _ := strings.Cut(p.Status.PR.URL, "/pulls/")
	switch {
	case k.home.URL == "" && registered && ownerAndName(entry.URL) == ownerAndName(recorded):
		// The git host can give its pages another origin than the entry has.
		k.home = entry
	case k.home.URL == "":
		k.home = v1alpha1.Repository{Name: p.Spec.Git.Repository, URL: recorded}
	}
	return k.home, registered && entry.URL == k.home.URL
}

func ownerAndName(repositoryURL string) string {
	u, err := url.Parse(repositoryURL)
	if err != nil {
		return ""
	}
	parts := strings.Split(strings.ToLower(strings.TrimSuffix(strings.Trim(u.Path, "/"), ".git")), "/")
	return strings.Join(parts[max(0, len(parts)-2):], "/")
}

// track brings the pull request in line with the proposal and the mode, and
// status.pr in line with the pull request. st is status.pr, or what it will be
// for a pull request that isn't recorded yet. It is not done when the pull
// request was merged on the way.
//
// An earlier attempt may have ended anywhere, so each step reads the state on
// the git host before it changes it.
func (s *Step) track(ctx context.Context, host githost.Repository, in *inputs, st *v1alpha1.PRStatus, found githost.PullRequest, k *progress, log *slog.Logger) (done bool, err error) {
	st = st.DeepCopy()
	log = log.With("prNumber", found.Number, "branch", st.Branch, "headSHA", st.HeadSHA)
	head := found.Head.String()
	reason := in.closeReason(st.HeadSHA, head)
	switch {
	case found.State == githost.PullRequestMerged:
		if head != st.HeadSHA {
			log.Warn("merged with a commit that kaddie-git-adapter didn't push", "foundSHA", head)
		}
		st.State, st.MergeCommitSHA, st.MergedBy, st.ApprovedBy = v1alpha1.PRStateMerged, found.MergeCommit, found.MergedBy, found.ApprovedBy
		return true, s.recordPR(ctx, in.proposal, st, k, log)
	case found.State == githost.PullRequestClosed && found.ClosedBy != found.Author:
		reason = closedByReviewer
	case found.State == githost.PullRequestClosed && reason == "":
		// An earlier attempt closed it and didn't record that. Of its reasons
		// only this one can have passed.
		reason = closedHalted
	case reason == "":
		if in.mode == v1alpha1.ModeEnabled {
			err = s.recheck(ctx, host, in, found, log)
		} else {
			err = s.pause(ctx, host, found, k, log)
		}
		if err != nil {
			return false, err
		}
		return true, s.recordPR(ctx, in.proposal, st, k, log)
	}

	var failedAt time.Time
	if reason == closedForeignCommit {
		if failedAt, err = s.setStatus(ctx, host, found.Head, githost.StatusFailure, template.ForeignCommitStatus, log); err != nil {
			return false, err
		}
	}
	if found.State == githost.PullRequestOpen {
		if err := within(ctx, func(ctx context.Context) error { return host.ClosePullRequest(ctx, found.Number) }); errors.Is(err, githost.ErrMerged) {
			return false, nil
		} else if err != nil {
			return false, pushError(err)
		}
	}
	if reason == closedForeignCommit {
		if err := s.tell(ctx, host, found, failedAt, template.ForeignCommitComment(st.HeadSHA, head), k); err != nil {
			return false, err
		}
	}
	st.State, st.ClosedReason = v1alpha1.PRStateClosed, reason
	return true, s.recordPR(ctx, in.proposal, st, k, log)
}

func (s *Step) pause(ctx context.Context, host githost.Repository, found githost.PullRequest, k *progress, log *slog.Logger) error {
	failedAt, err := s.setStatus(ctx, host, found.Head, githost.StatusFailure, template.PausedStatus, log)
	if err != nil {
		return err
	}
	return s.tell(ctx, host, found, failedAt, template.PausedComment(), k)
}

// setStatus gives a commit the status unless it has it, and returns since
// when it does.
func (s *Step) setStatus(ctx context.Context, host githost.Repository, sha plumbing.Hash, state githost.StatusState, description string, log *slog.Logger) (since time.Time, err error) {
	err = within(ctx, func(ctx context.Context) error {
		now, err := host.Status(ctx, sha, statusName)
		if err != nil {
			return err
		}
		if now.State != state || now.Description != description {
			if err := host.SetStatus(ctx, sha, githost.Status{Context: statusName, State: state, Description: description}); err != nil {
				return err
			}
			log.Info("commit status set", "sha", sha.String(), "state", string(state))
			if now, err = host.Status(ctx, sha, statusName); err != nil {
				return err
			}
		}
		since = now.At
		return nil
	})
	if err != nil {
		return since, pushError(err)
	}
	return since, nil
}

// tell posts the comment that explains the commit status set at since, once.
// Any comment by kaddie-git-adapter from then on is that one, even if someone
// edited it: it posts no others.
func (s *Step) tell(ctx context.Context, host githost.Repository, found githost.PullRequest, since time.Time, body string, k *progress) error {
	if k.told.Equal(since) {
		return nil
	}
	err := within(ctx, func(ctx context.Context) error {
		comments, err := host.CommentsSince(ctx, found.Number, since)
		if err != nil || slices.ContainsFunc(comments, func(c githost.Comment) bool { return c.Author == found.Author }) {
			return err
		}
		return host.Comment(ctx, found.Number, body)
	})
	if err != nil {
		return pushError(err)
	}
	k.told = since
	return nil
}
