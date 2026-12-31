package githost

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/capability"
	"github.com/go-git/go-git/v5/plumbing/transport"
	"github.com/go-git/go-git/v5/storage/memory"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

// Refusal says whether a failed push was refused by a rule of the host, from
// the status of the ref and what the host's hooks said.
type Refusal func(status, said string) bool

// HookDeclined is the Refusal of a host that enforces its rules in a hook: a
// hook declined the branch and gave a reason. A branch rule of Gitea is a hook
// too. A hook that was killed says nothing, and Gitea's says "Internal Server
// ..." when Gitea couldn't check its rules.
func HookDeclined(status, said string) bool {
	return strings.TrimSpace(said) != "" && !strings.Contains(said, "Internal Server") &&
		strings.HasSuffix(status, "hook declined")
}

// Push makes branch at commit, over git's smart HTTP protocol. The commit has
// one parent, which the host has, and objects are the trees and blobs the
// parent's tree lacks.
//
// It sends one command, to create the branch. The host checks that the branch
// is absent while it holds the lock on it, so Push can't move a branch, not
// even one made at the same moment.
//
// Push returns the commit's hash with an error too, once it knows it. After an
// error other than ErrPushRejected the host may have made the branch: when
// its tip is that hash, an earlier Push did.
func Push(ctx context.Context, remote gitrepo.Remote, branch string, commit *object.Commit, objects []plumbing.EncodedObject, refused Refusal) (plumbing.Hash, error) {
	ref := plumbing.NewBranchReferenceName(branch)
	if err := ref.Validate(); err != nil {
		return plumbing.ZeroHash, fmt.Errorf("branch %q: %w", branch, err)
	}
	if n := len(commit.ParentHashes); n != 1 {
		return plumbing.ZeroHash, fmt.Errorf("the commit to push has %d parents, want 1", n)
	}
	head, pack, err := encode(commit, objects)
	if err != nil {
		return plumbing.ZeroHash, fmt.Errorf("encode the commit to push: %w", err)
	}

	session, adv, err := connect(ctx, remote)
	if err != nil {
		return head, err
	}
	if has(adv, ref) {
		return head, ErrBranchExists
	}
	if !adv.Capabilities.Supports(capability.ReportStatus) {
		return head, errors.New("the git host doesn't report the result of a push")
	}
	req := packp.NewReferenceUpdateRequestFromCapabilities(adv.Capabilities)
	req.Commands = []*packp.Command{{Name: ref, Old: plumbing.ZeroHash, New: head}}
	req.Packfile = io.NopCloser(pack)
	said := &hookOutput{}
	if adv.Capabilities.Supports(capability.Sideband64k) {
		if err := req.Capabilities.Set(capability.Sideband64k); err != nil {
			return head, err
		}
		req.Progress = said
	}
	// Without git's own progress, only hooks say something.
	if adv.Capabilities.Supports(capability.Quiet) {
		if err := req.Capabilities.Set(capability.Quiet); err != nil {
			return head, err
		}
	}
	// go-git leaves the response body open; ending the request's context
	// closes it.
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	report, err := session.ReceivePack(reqCtx, req)
	if report == nil {
		if err == nil {
			err = io.ErrUnexpectedEOF
		}
		return head, gitrepo.RequestError(ctx, "push the branch", err)
	}
	if err == nil {
		if !slices.ContainsFunc(report.CommandStatuses, func(s *packp.CommandStatus) bool { return s.ReferenceName == ref }) {
			return head, errors.New("push the branch: the git host's report doesn't name it")
		}
		return head, nil
	}

	// Hosts word the refusal of an existing branch differently.
	_, adv, readErr := connect(ctx, remote)
	if readErr != nil {
		return head, readErr
	}
	if has(adv, ref) {
		return head, ErrBranchExists
	}
	if slices.ContainsFunc(report.CommandStatuses, func(s *packp.CommandStatus) bool {
		return s.ReferenceName == ref && refused(s.Status, said.text.String())
	}) {
		return head, fmt.Errorf("%w: %w", ErrPushRejected, err)
	}
	return head, fmt.Errorf("%w: %w", ErrBranchNotMade, err)
}

// hookOutput keeps the start of what the host's hooks say.
type hookOutput struct{ text strings.Builder }

func (o *hookOutput) Write(p []byte) (int, error) {
	const maxBytes = 64 << 10
	o.text.Write(p[:min(len(p), maxBytes-o.text.Len())])
	return len(p), nil
}

func encode(commit *object.Commit, objects []plumbing.EncodedObject) (plumbing.Hash, *bytes.Buffer, error) {
	store := memory.NewStorage()
	encoded := store.NewEncodedObject()
	if err := commit.Encode(encoded); err != nil {
		return plumbing.ZeroHash, nil, err
	}
	for _, o := range append([]plumbing.EncodedObject{encoded}, objects...) {
		if _, err := store.SetEncodedObject(o); err != nil {
			return plumbing.ZeroHash, nil, err
		}
	}
	var pack bytes.Buffer
	const noDeltas = 0
	_, err := packfile.NewEncoder(&pack, store, false).Encode(slices.Collect(maps.Keys(store.Objects)), noDeltas)
	return encoded.Hash(), &pack, err
}

func connect(ctx context.Context, remote gitrepo.Remote) (transport.ReceivePackSession, *packp.AdvRefs, error) {
	git, ep, auth, err := remote.Transport()
	if err != nil {
		return nil, nil, err
	}
	session, err := git.NewReceivePackSession(ep, auth)
	if err != nil {
		return nil, nil, err
	}
	adv, err := session.AdvertisedReferencesContext(ctx)
	if err != nil {
		return nil, nil, gitrepo.RequestError(ctx, "read the repository's refs", err)
	}
	return session, adv, nil
}

func has(adv *packp.AdvRefs, ref plumbing.ReferenceName) bool {
	_, ok := adv.References[ref.String()]
	return ok
}
