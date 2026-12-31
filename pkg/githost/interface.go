// Package githost writes to a git host: one new branch with one commit, its
// pull request, and commit statuses. It reads back what became of them. Each supported host has a package below
// this one that implements Repository.
//
// Reading and credentials are pkg/gitrepo's. No package here builds an HTTP
// client: every request goes through the caller's gitrepo.Remote.
package githost

import (
	"context"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// Repository is one repository on a git host.
type Repository interface {
	// Recognize fails with ErrOtherHost unless the host answers the API of its
	// kind.
	Recognize(ctx context.Context) error
	// Tip returns the commit at the tip of branch.
	Tip(ctx context.Context, branch string) (plumbing.Hash, error)
	// Fetch writes the tree of commit sha to dir, for gitrepo.Open to read.
	Fetch(ctx context.Context, sha plumbing.Hash, dir string, maxPackBytes int64) error
	// Distance says whether base is an ancestor of tip, or tip itself, and
	// then how many commits tip has that base lacks, those of merged branches
	// included. A base that the host doesn't have is no ancestor; a tip it
	// doesn't have is an error.
	Distance(ctx context.Context, base, tip plumbing.Hash) (commits int, ancestor bool, err error)
	// Push makes branch, which must not exist, at commit. See the function Push.
	Push(ctx context.Context, branch string, commit *object.Commit, objects []plumbing.EncodedObject) (plumbing.Hash, error)
	// OpenPullRequest fails with ErrPullRequestExists when one is open from the
	// branch.
	OpenPullRequest(ctx context.Context, pr NewPullRequest) (PullRequest, error)
	// PullRequest fails with ErrNoPullRequest when the host shows none with
	// the number, as when it doesn't show the repository.
	PullRequest(ctx context.Context, number int64) (PullRequest, error)
	// PullRequestFrom returns the pull request from branch to target in any
	// state, also when the branch is gone. It fails with ErrNoPullRequest.
	PullRequestFrom(ctx context.Context, branch, target string) (PullRequest, error)
	SetPullRequestBody(ctx context.Context, pullRequest int64, body string) error
	Comment(ctx context.Context, pullRequest int64, body string) error
	// CommentsSince returns the comments made at or after since, which has the
	// host's clock.
	CommentsSince(ctx context.Context, pullRequest int64, since time.Time) ([]Comment, error)
	// ClosePullRequest does nothing to a closed pull request, and fails with
	// ErrMerged for a merged one.
	ClosePullRequest(ctx context.Context, pullRequest int64) error
	// SetStatus sets the commit status named status.Context on commit sha.
	SetStatus(ctx context.Context, sha plumbing.Hash, status Status) error
	// Status returns the newest commit status named name on commit sha, or the
	// zero Status.
	Status(ctx context.Context, sha plumbing.Hash, name string) (Status, error)
}
