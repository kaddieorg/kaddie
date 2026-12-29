// Package gitbase lets pkg/gitproposal read a fetched commit. It is apart
// from pkg/gitproposal so that kaddie-agent and kaddie-ui, which link that
// package through pkg/proposal, link no git client.
package gitbase

import (
	"errors"

	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

// Of returns the tree as the base of a proposal's edits.
func Of(tree *gitrepo.Tree) gitproposal.Base { return base{tree} }

type base struct{ tree *gitrepo.Tree }

func (b base) Kind(path string) (gitproposal.Kind, error) {
	kind := gitproposal.Directory
	_, err := b.tree.List(path, 1, func(e gitrepo.Entry) bool {
		switch {
		case e.Path != path:
		case e.Kind == gitrepo.KindFile:
			kind = gitproposal.File
		default:
			kind = gitproposal.Irregular
		}
		return false
	})
	if errors.Is(err, gitrepo.ErrPathNotFound) {
		return gitproposal.Missing, nil
	}
	return kind, err
}

func (b base) Read(path string) (string, error) {
	content, err := b.tree.ReadText(path, gitproposal.MaxFileBytes)
	switch {
	case errors.Is(err, gitrepo.ErrEncrypted):
		return "", gitproposal.ErrEncrypted
	case errors.Is(err, gitrepo.ErrBinary):
		return "", gitproposal.ErrBinary
	case errors.Is(err, gitrepo.ErrTooLarge):
		return "", gitproposal.ErrTooLarge
	}
	return string(content), err
}
