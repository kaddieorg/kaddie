package renderstep

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"syscall"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// Reasons of a Failed render that no other package names.
const (
	reasonBaseTooOld    = "BaseTooOld"
	reasonMalformedTree = "MalformedTree"
)

// Reasons why an attempt is repeated. Nothing is recorded for them: they say
// nothing about the proposal, and go away without it.
const (
	reasonNoCredential       = string(gitproposal.NoGitCredential)
	reasonCredentialRefused  = "GitCredentialRefused" //nolint:gosec // G101: a reason code, not a credential.
	reasonURLNotSupported    = "RepositoryURLNotSupported"
	reasonRepositoryNotFound = "RepositoryNotFound"
	reasonBranchNotFound     = "BranchNotFound"
	reasonGitHost            = "GitHostUnavailable"
	reasonSandbox            = "SandboxUnavailable"
	reasonInterrupted        = "SandboxInterrupted"
	reasonDiscovery          = "DiscoveryUnavailable"
	reasonAPIServer          = "APIServerError"
	reasonInternal           = "Internal"
)

var errHalted = errors.New("kaddie is halted")

// failedError makes the render Failed.
type failedError struct{ reason string }

func (e *failedError) Error() string { return e.reason }

// retryError ends an attempt that is worth repeating.
type retryError struct {
	reason string
	// detail goes to the log, so it never holds text that a repository, a
	// render or a git host wrote.
	detail string
}

func (e *retryError) Error() string { return e.reason }

// treeError is a failure to read, change or write the fetched tree.
func treeError(err error) error {
	var refused *gitproposal.EditError
	switch {
	case errors.As(err, &refused):
		return &failedError{string(refused.Reason)}
	case errors.Is(err, gitrepo.ErrTooLarge):
		return &failedError{preview.ReasonTooLarge}
	case errors.Is(err, gitrepo.ErrMalformedTree):
		return &failedError{reasonMalformedTree}
	}
	return &retryError{reason: reasonInternal, detail: cause(err)}
}

// hostError is a failure to get something from the git host.
func hostError(err error) error {
	switch {
	case errors.Is(err, gitrepo.ErrTooLarge), errors.Is(err, gitrepo.ErrMalformedTree):
		return treeError(err)
	case errors.Is(err, gitrepo.ErrCommitGone):
		return &failedError{reasonBaseTooOld}
	case errors.Is(err, gitrepo.ErrNoCredential):
		return &retryError{reason: reasonNoCredential, detail: err.Error()}
	}
	for _, known := range []struct {
		err    error
		reason string
	}{
		{gitrepo.ErrAppCredential, reasonCredentialRefused},
		{gitrepo.ErrUnauthorized, reasonCredentialRefused},
		{gitrepo.ErrRepoNotFound, reasonRepositoryNotFound},
		{gitrepo.ErrBranchNotFound, reasonBranchNotFound},
	} {
		if errors.Is(err, known.err) {
			return &retryError{reason: known.reason, detail: known.err.Error()}
		}
	}
	return &retryError{reason: reasonGitHost, detail: cause(err)}
}

func kubeError(err error) error {
	detail := string(apierrors.ReasonForError(err))
	if detail == "" {
		detail = cause(err)
	}
	return &retryError{reason: reasonAPIServer, detail: detail}
}

// cause describes a failure that this process or its system reports, or
// returns "". The whole error can quote the other side.
func cause(err error) string {
	var refused *api.Error
	var certificate *tls.CertificateVerificationError
	var network *net.OpError
	var system syscall.Errno
	switch {
	case errors.As(err, &refused):
		return refused.Message
	case errors.As(err, &certificate):
		return certificate.Error()
	case errors.As(err, &network):
		return network.Error()
	case errors.As(err, &system):
		return system.Error()
	case errors.Is(err, context.DeadlineExceeded):
		return context.DeadlineExceeded.Error()
	}
	return ""
}
