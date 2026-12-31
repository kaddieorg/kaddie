package source

import (
	"context"
	"crypto/tls"
	"errors"
	"net"
	"syscall"

	apierrors "k8s.io/apimachinery/pkg/api/errors"

	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// Reasons why either step repeats an attempt.
const (
	NoCredential       = string(gitproposal.NoGitCredential)
	CredentialRefused  = "GitCredentialRefused" //nolint:gosec // G101: a reason code, not a credential.
	URLNotSupported    = "RepositoryURLNotSupported"
	RepositoryNotFound = "RepositoryNotFound"
	BranchNotFound     = "BranchNotFound"
	GitHost            = "GitHostUnavailable"
	APIServer          = "APIServerError"
	Internal           = "Internal"
	// HostNotSupported: the git host has no kind, or lacks the API of its kind.
	HostNotSupported = "HostNotSupported"
)

// Retry ends an attempt that is worth repeating. It says nothing about the
// proposal, and goes away without it.
type Retry struct {
	Reason string
	// Detail goes to the log, so it never holds text that a repository, a
	// render or a git host wrote.
	Detail string
}

func (e *Retry) Error() string { return e.Reason }

// HostError sorts a failure to get something from the git host. It returns
// gitrepo.ErrTooLarge and gitrepo.ErrMalformedTree, which are about the
// repository, as they are. Any other becomes a *Retry.
func HostError(err error) error {
	switch {
	case errors.Is(err, gitrepo.ErrTooLarge), errors.Is(err, gitrepo.ErrMalformedTree):
		return err
	case errors.Is(err, gitrepo.ErrNoCredential):
		return &Retry{Reason: NoCredential, Detail: err.Error()}
	}
	for _, known := range []struct {
		err    error
		reason string
	}{
		{gitrepo.ErrAppCredential, CredentialRefused},
		{gitrepo.ErrUnauthorized, CredentialRefused},
		{gitrepo.ErrRepoNotFound, RepositoryNotFound},
		{gitrepo.ErrBranchNotFound, BranchNotFound},
	} {
		if errors.Is(err, known.err) {
			return &Retry{Reason: known.reason, Detail: known.err.Error()}
		}
	}
	return &Retry{Reason: GitHost, Detail: Cause(err)}
}

func KubeError(err error) error {
	detail := string(apierrors.ReasonForError(err))
	if detail == "" {
		detail = Cause(err)
	}
	return &Retry{Reason: APIServer, Detail: detail}
}

// Cause describes a failure that this process or its system reports, or
// returns "". The whole error can quote the other side.
func Cause(err error) string {
	var refused *api.Error
	var status githost.StatusError
	var appStatus gitrepo.StatusError
	var certificate *tls.CertificateVerificationError
	var network *net.OpError
	var system syscall.Errno
	switch {
	case errors.As(err, &refused):
		return refused.Message
	case errors.As(err, &status):
		return status.Error()
	case errors.As(err, &appStatus):
		return appStatus.Error()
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
