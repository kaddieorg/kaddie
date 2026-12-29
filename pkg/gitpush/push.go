package gitpush

import (
	"context"
	"errors"
	"log/slog"
	"path/filepath"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/source"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitpush/template"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

const (
	authorName  = "kaddie-git-adapter"
	authorEmail = "noreply@kaddie.org"

	// maxEditBytes is more than a proposal's edits add to a pack.
	maxEditBytes = 4 << 20
)

// newCommit makes the commit of p with the tree head. Everything in it, the
// dates included, comes from the proposal, so every attempt makes the same.
func newCommit(p *v1alpha1.SREProposal, head plumbing.Hash, signer *Signer) (*object.Commit, error) {
	approved := p.Status.Approval.ActedAt
	if approved == nil {
		approved = &p.CreationTimestamp
	}
	who := object.Signature{Name: authorName, Email: authorEmail, When: approved.UTC()}
	c := &object.Commit{
		Author: who, Committer: who, Message: template.CommitMessage(p),
		TreeHash: head, ParentHashes: []plumbing.Hash{plumbing.NewHash(p.Spec.Git.BaseSHA)},
	}
	if signer != nil {
		if err := signer.sign(c); err != nil {
			return nil, err
		}
	}
	return c, nil
}

// push makes the branch at the commit, unless an earlier attempt did, and
// reads it back over git. It returns the commit's hash.
func (s *Step) push(ctx context.Context, host githost.Repository, branch string, made *checked, log *slog.Logger) (head plumbing.Hash, err error) {
	err = within(ctx, func(ctx context.Context) (err error) {
		head, err = host.Push(ctx, branch, made.commit, made.objects)
		return err
	})
	switch {
	case err == nil:
		log.Info("branch pushed", "branch", branch, "headSHA", head.String())
	case !errors.Is(err, githost.ErrBranchExists):
		return head, pushError(err)
	}
	at, err := tipOf(ctx, host, branch)
	if err != nil {
		return head, pushError(err)
	}
	if at != head {
		return head, &source.Retry{Reason: reasonForeignBranch, Detail: branch + " is at " + at.String() + ", not at " + head.String()}
	}

	if err := s.emptyWorkDir(); err != nil {
		return head, checkError(err)
	}
	defer func() { _ = s.emptyWorkDir() }()
	dir := filepath.Join(s.WorkDir, "head")
	if err := within(ctx, func(ctx context.Context) error { return host.Fetch(ctx, head, dir, s.RepoBytes+maxEditBytes) }); err != nil {
		return head, pushError(err)
	}
	tree, err := gitrepo.Open(dir, head)
	if err != nil || tree.Hash() != made.commit.TreeHash {
		return head, &source.Retry{Reason: reasonForeignBranch, Detail: branch + " doesn't hold the approved tree"}
	}
	return head, nil
}
