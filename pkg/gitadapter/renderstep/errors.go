package renderstep

import (
	"errors"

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
