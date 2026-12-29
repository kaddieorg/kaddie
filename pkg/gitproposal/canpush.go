package gitproposal

import (
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// Refusal is why kaddie-git-adapter may not act on a proposal.
type Refusal string

const (
	// Halted: SREConfig is missing, or its mode is neither Enabled nor
	// ExecutionPaused.
	Halted                  Refusal = "Halted"
	ExecutionPaused         Refusal = "ExecutionPaused"
	NotGit                  Refusal = "NotGit"
	Expired                 Refusal = "Expired"
	NotApproved             Refusal = "NotApproved"
	AlreadyPushed           Refusal = "AlreadyPushed"
	PushFailed              Refusal = "PushFailed"
	RepositoryNotRegistered Refusal = "RepositoryNotRegistered"
	NoGitCredential         Refusal = "NoGitCredential" //nolint:gosec // G101: a reason code, not a credential.
)

// CanPush returns every precondition of GitOps §9.2 that the proposal fails;
// none means kaddie-git-adapter may open its PR. A nil cfg is a missing
// SREConfig. expiry is proposals.expirySeconds, and zero never expires.
// hasCredential says whether kaddie-git-credentials has a key for the host of
// a repository URL.
//
// Risk findings are not an input: they never stop a push.
func CanPush(cfg *v1alpha1.SREConfig, p *v1alpha1.SREProposal, expiry time.Duration, now time.Time, hasCredential func(url string) bool) []Refusal {
	var out []Refusal
	switch {
	case cfg != nil && cfg.Spec.Mode == v1alpha1.ModeEnabled:
	case cfg != nil && cfg.Spec.Mode == v1alpha1.ModeExecutionPaused:
		out = append(out, ExecutionPaused)
	default:
		out = append(out, Halted)
	}
	if p.Spec.Type != v1alpha1.ProposalTypeGit || p.Spec.Git == nil {
		return append(out, NotGit)
	}
	if p.Expired(expiry, now) {
		out = append(out, Expired)
	}
	if a := p.Status.Approval; a == nil || a.Phase != v1alpha1.ApprovalPhaseReadyForPR || a.ActedBy == "" {
		out = append(out, NotApproved)
	}
	if p.Status.PR != nil {
		out = append(out, AlreadyPushed)
	}
	if p.Status.PushFailure != nil {
		out = append(out, PushFailed)
	}
	if cfg != nil {
		if repo, ok := repositoryNamed(cfg.Spec.Repositories, p.Spec.Git.Repository); !ok {
			out = append(out, RepositoryNotRegistered)
		} else if !hasCredential(repo.URL) {
			out = append(out, NoGitCredential)
		}
	}
	return out
}
