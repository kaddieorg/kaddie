package renderstep

import (
	"errors"
	"fmt"
	"net/url"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/source"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
)

// Reasons of a Failed render that no other package names.
const (
	reasonBaseTooOld    = "BaseTooOld"
	reasonMalformedTree = "MalformedTree"
)

// Reasons why an attempt is repeated, besides those of package source.
const (
	reasonSandbox     = "SandboxUnavailable"
	reasonInterrupted = "SandboxInterrupted"
	reasonDiscovery   = "DiscoveryUnavailable"
)

var errHalted = errors.New("kaddie is halted")

// failedError makes the render Failed.
type failedError struct{ reason string }

func (e *failedError) Error() string { return e.reason }

// treeError is a failure to fetch, read, change or write the tree.
func treeError(err error) error {
	var refused *gitproposal.EditError
	switch {
	case errors.As(err, &refused):
		return &failedError{string(refused.Reason)}
	case errors.Is(err, source.ErrBaseTooOld):
		return &failedError{reasonBaseTooOld}
	case errors.Is(err, gitrepo.ErrTooLarge):
		return &failedError{preview.ReasonTooLarge}
	case errors.Is(err, gitrepo.ErrMalformedTree):
		return &failedError{reasonMalformedTree}
	case errors.As(err, new(*source.Retry)):
		return err
	}
	return &source.Retry{Reason: source.Internal, Detail: source.Cause(err)}
}

// waitingFor returns the status that names what a person must fix before repo
// can be rendered, or nil if the attempt ended for a cause that can pass by
// itself.
func waitingFor(retry *source.Retry, repo v1alpha1.Repository, hosts *source.Hosts) *v1alpha1.RenderStatus {
	key := ""
	if u, err := url.Parse(repo.URL); err == nil {
		key = strings.ToLower(u.Hostname())
	}
	var message string
	switch retry.Reason {
	case source.NoCredential:
		message = fmt.Sprintf("The Secret %s has no key %s.", hosts.Secret(), key)
	case source.CredentialRefused:
		message = fmt.Sprintf("The key %s of the Secret %s can't be used: %s.", key, hosts.Secret(), retry.Detail)
	case source.URLNotSupported:
		message = fmt.Sprintf("The url of %s in SREConfig can't be used.", repo.Name)
	case source.RepositoryNotFound:
		message = fmt.Sprintf("The git host shows no repository at the url of %s in SREConfig.", repo.Name)
	case source.BranchNotFound:
		message = fmt.Sprintf("The repository %s has no branch %s.", repo.Name, repo.TargetBranch)
	case source.HostNotSupported:
		if kind, ok := hosts.Kind(key); ok {
			message = fmt.Sprintf("The git host of %s doesn't answer the API of its kind, %s.", repo.Name, kind)
		} else {
			message = fmt.Sprintf("The git host of %s has no kind. Add %s to gitAdapter.hostKinds.", repo.Name, key)
		}
	default:
		return nil
	}
	return &v1alpha1.RenderStatus{Phase: v1alpha1.RenderPhaseWaiting, Reason: retry.Reason, Message: message}
}

// unregistered is the status while SREConfig has no repository of that name.
func unregistered(name string) v1alpha1.RenderStatus {
	return v1alpha1.RenderStatus{
		Phase: v1alpha1.RenderPhaseWaiting, Reason: string(gitproposal.UnregisteredRepository),
		Message: fmt.Sprintf("SREConfig has no repository %s.", name),
	}
}
