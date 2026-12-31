package gitpush

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/source"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitproposal/gitbase"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

// Reasons of status.pushFailure.
const (
	reasonBaseTooOld       = "BaseTooOld"
	reasonEditsDontApply   = "EditsDontApply"
	reasonTreeMismatch     = "TreeMismatch"
	reasonTooLarge         = "TooLarge"
	reasonPushRejected     = "PushRejected"
	reasonForeignBranch    = "ForeignBranch"
	reasonHostNotSupported = "HostNotSupported"
)

// checkMalformedTree is a detail's check for a base whose tree can't be read.
const checkMalformedTree = "MalformedTree"

// Reasons why an attempt is repeated, besides those of package source.
const (
	reasonInputsChanged     = "InputsChanged"
	reasonBranchNotMade     = "BranchNotMade"
	reasonPullRequestExists = "PullRequestExists"
	reasonNoPullRequest     = "PullRequestNotFound"
	reasonOtherCommit       = "PullRequestOfAnotherCommit"
)

// failure is why the proposal can't be pushed, now or later.
type failure struct {
	reason  string
	details []v1alpha1.PushFailureDetail
}

func (e *failure) Error() string { return e.reason }

func (e *failure) check() string {
	if len(e.details) == 0 {
		return ""
	}
	return e.details[0].Check
}

// checkError is a failure to fetch, read or change the base's tree.
func checkError(err error) error {
	var refused *gitproposal.EditError
	switch {
	case errors.Is(err, source.ErrBaseTooOld):
		return &failure{reason: reasonBaseTooOld}
	case errors.Is(err, gitrepo.ErrTooLarge):
		return &failure{reason: reasonTooLarge}
	case errors.Is(err, gitrepo.ErrMalformedTree):
		return &failure{reason: reasonEditsDontApply, details: []v1alpha1.PushFailureDetail{{Check: checkMalformedTree}}}
	case errors.As(err, &refused):
		edit := int64(refused.Edit)
		return &failure{reason: reasonEditsDontApply, details: []v1alpha1.PushFailureDetail{{Edit: &edit, Check: string(refused.Reason)}}}
	case errors.As(err, new(*source.Retry)):
		return err
	}
	return &source.Retry{Reason: source.Internal, Detail: source.Cause(err)}
}

// pushError is a failure of the git host that says nothing about the proposal.
func pushError(err error) error {
	for _, known := range []struct {
		err    error
		reason string
	}{
		{githost.ErrOtherHost, reasonHostNotSupported},
		{githost.ErrBranchNotMade, reasonBranchNotMade},
		{githost.ErrPullRequestExists, reasonPullRequestExists},
		{githost.ErrNoPullRequest, reasonNoPullRequest},
	} {
		if errors.Is(err, known.err) {
			return &source.Retry{Reason: known.reason, Detail: known.err.Error()}
		}
	}
	err = source.HostError(err)
	if errors.As(err, new(*source.Retry)) {
		return err
	}
	return &source.Retry{Reason: source.GitHost}
}

// checked is a commit that may be pushed.
type checked struct {
	commit *object.Commit
	// objects are the trees and blobs that the base lacks.
	objects  []plumbing.EncodedObject
	findings []gitproposal.Finding
}

// check runs the repository checks, items 1 to 7 of GitOps §7.1.2, on a fetch
// of its own, and builds the commit. It fails with a *failure for a
// precondition; the findings of the risk checks stop nothing.
func (s *Step) check(ctx context.Context, host githost.Repository, in *inputs, tip plumbing.Hash) (*checked, error) {
	defer func(started time.Time) { s.Metrics.duration.Observe(time.Since(started).Seconds()) }(time.Now())
	if err := s.emptyWorkDir(); err != nil {
		return nil, checkError(err)
	}
	defer func() { _ = s.emptyWorkDir() }()

	g := in.proposal.Spec.Git
	var tree *gitrepo.Tree
	err := within(ctx, func(ctx context.Context) (err error) {
		tree, err = source.FetchBase(ctx, host, tip, g.BaseSHA, filepath.Join(s.WorkDir, "base"), s.RepoBytes)
		return err
	})
	if err != nil {
		return nil, checkError(err)
	}
	if err := tree.CheckSize(s.RepoBytes, s.RepoFiles); err != nil {
		return nil, checkError(err)
	}
	changes, err := gitproposal.Apply(g.Edits, gitbase.Of(tree))
	if err != nil {
		return nil, checkError(err)
	}
	head, objects, err := gitbase.HeadTree(tree, changes)
	if err != nil {
		return nil, checkError(err)
	}
	// An approval that names no tree approved none.
	if a := in.proposal.Status.Approval; a == nil || head.String() != a.HeadTreeSHA {
		return nil, &failure{reason: reasonTreeMismatch}
	}
	commit, err := newCommit(in.proposal, head, s.Signer)
	if err != nil {
		return nil, &source.Retry{Reason: source.Internal, Detail: "the commit can't be signed"}
	}
	return &checked{commit, objects, gitproposal.EvaluateChanges(g.Edits, changes)}, nil
}

func (s *Step) emptyWorkDir() error {
	return errors.Join(os.RemoveAll(s.WorkDir), os.MkdirAll(s.WorkDir, 0o700))
}
