// Package gitrepo reads git repositories over smart HTTP, in process and
// without a git binary: a branch's tip, the depth-1 tree of one commit, the
// text files in it, and a checkout of it.
//
// It never builds an HTTP client. Remote.HTTP is the caller's, so the
// caller's destination rules hold for every request. Tree.ReadText returns no
// content of a file that is encrypted or binary; Tree.Checkout writes every
// file as it is.
package gitrepo

import (
	"errors"

	"github.com/go-git/go-git/v5/plumbing/object"
)

var (
	// ErrNoCredential: the host has no credential.
	ErrNoCredential = errors.New("no git credential for the host")
	// ErrAppCredential: the host's credential is a JSON document that isn't a
	// usable GitHub App credential.
	ErrAppCredential = errors.New("it is not a GitHub App's appID and PEM private key")
	// ErrUnauthorized: the host answered 401 or 403.
	ErrUnauthorized = errors.New("the git host refused the credential")
	// ErrRepoNotFound: the host answered 404. Many hosts also say so for a
	// repository the credential can't read.
	ErrRepoNotFound = errors.New("repository not found on the git host")
	// ErrBranchNotFound: the repository has no such branch.
	ErrBranchNotFound = errors.New("branch not found in the repository")
	// ErrCommitGone: the host no longer serves the commit, as after a force
	// push. Resolving the tip again gives one it does.
	ErrCommitGone = errors.New("the git host no longer serves the commit")
	// ErrTooLarge: a pack, an object in it, a file or a checkout is over its
	// limit.
	ErrTooLarge = errors.New("over the size limit")
	// ErrMalformedTree: the commit holds a directory that can't be read, or a
	// name or symlink that is unsafe or impossible to check out.
	ErrMalformedTree = object.ErrMalformedTree

	ErrPathNotFound = errors.New("path not found in the repository")
	// ErrNotAFile: the path is a directory, a symlink or a submodule.
	ErrNotAFile  = errors.New("not a file")
	ErrEncrypted = errors.New("the file is encrypted")
	// ErrBinary: the file holds a NUL byte or isn't UTF-8.
	ErrBinary = errors.New("the file is not text")
)
