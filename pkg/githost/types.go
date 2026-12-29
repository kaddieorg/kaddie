package githost

import (
	"errors"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

var (
	// ErrTooLarge and ErrCommitGone are gitrepo's, for callers that don't
	// import it.
	ErrTooLarge   = gitrepo.ErrTooLarge
	ErrCommitGone = gitrepo.ErrCommitGone

	// ErrBranchExists: the host has the branch already, whoever made it.
	ErrBranchExists = errors.New("the branch already exists")
	// ErrPushRejected: the host refused the push for another reason, such as a
	// protection rule.
	ErrPushRejected = errors.New("the git host rejected the push")
	// ErrPullRequestExists: another pull request is open from the branch.
	ErrPullRequestExists = errors.New("another pull request is open from the branch")
	// ErrMerged: the pull request is merged, so it can't be closed.
	ErrMerged = errors.New("the pull request is merged")
)

type NewPullRequest struct {
	Branch string
	Target string
	Title  string
	Body   string
	// Label is made in the repository when it is missing.
	Label string
}

type PullRequest struct {
	Number int64
	URL    string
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
}
