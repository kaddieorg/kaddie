package githost

import (
	"errors"
	"fmt"
	"time"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

var (
	// ErrTooLarge and ErrCommitGone are gitrepo's, for callers that don't
	// import it.
	ErrTooLarge   = gitrepo.ErrTooLarge
	ErrCommitGone = gitrepo.ErrCommitGone

	// ErrBranchExists: the host has the branch already, whoever made it.
	ErrBranchExists = errors.New("the branch already exists")
	// ErrPushRejected: a branch rule or a hook of the host refuses the push.
	ErrPushRejected = errors.New("the git host rejected the push")
	// ErrBranchNotMade: the host reported a failed push and no rule that
	// refuses it, so the same push may work later.
	ErrBranchNotMade = errors.New("the git host didn't make the branch and named no rule against it")
	// ErrOtherHost: the host doesn't have the API that the adapter speaks.
	ErrOtherHost = errors.New("the git host is of another kind")
	// ErrPullRequestExists: another pull request is open from the branch.
	ErrPullRequestExists = errors.New("another pull request is open from the branch")
	// ErrNoPullRequest: the host shows no such pull request.
	ErrNoPullRequest = errors.New("the git host shows no such pull request")
	// ErrMerged: the pull request is merged, so it can't be closed.
	ErrMerged = errors.New("the pull request is merged")
)

// StatusError is an answer the call doesn't expect. It leaves out the host's
// text, which can repeat what was sent.
type StatusError int

func (e StatusError) Error() string { return fmt.Sprintf("the git host answered HTTP %d", int(e)) }

type NewPullRequest struct {
	Branch string
	Target string
	Title  string
	Body   string
	// Label is made in the repository when it is missing.
	Label string
}

type PullRequestState string

const (
	PullRequestOpen   PullRequestState = "open"
	PullRequestMerged PullRequestState = "merged"
	// PullRequestClosed is closed without a merge.
	PullRequestClosed PullRequestState = "closed"
)

// PullRequest names users by their login.
type PullRequest struct {
	Number int64
	URL    string
	Author string
	Title  string
	Body   string
	State  PullRequestState
	// Branch is a branch of the repository, or empty for one of a fork.
	Branch string
	// Head is the commit at the tip of Branch, whoever pushed it.
	Head plumbing.Hash

	// ClosedBy is who closed a PullRequestClosed last.
	ClosedBy string

	// These are of a PullRequestMerged. ApprovedBy are the users whose approval
	// counts on the host and stands.
	MergeCommit string
	// MergedAt has the host's clock. It is zero when the host names no time.
	MergedAt   time.Time
	MergedBy   string
	ApprovedBy []string
}

type Comment struct {
	Author string
	Body   string
	At     time.Time
}

type StatusState string

const (
	StatusSuccess StatusState = "success"
	StatusFailure StatusState = "failure"
)

type Status struct {
	Context     string
	State       StatusState
	Description string
	// At is when the host recorded it. SetStatus ignores it.
	At time.Time
}
