package gitpush

import (
	"context"
	"errors"
	"log/slog"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitpush/template"
)

// recheck runs the repository checks again for an open pull request (GitOps
// §9.4) and shows their result in its commit status and its body. It never
// closes the pull request: only what closeReason names does.
func (s *Step) recheck(ctx context.Context, host githost.Repository, in *inputs, found githost.PullRequest, k *progress, log *slog.Logger) error {
	made, err := s.checkAgain(ctx, host, in)
	var failed *failure
	if errors.As(err, &failed) {
		k.trouble = failed.reason
		log.Warn("the pull request no longer passes the checks", "reason", failed.reason, "check", failed.check())
		_, err := s.setStatus(ctx, host, found.Head, githost.StatusFailure, template.ChecksFailed(failed.reason), log)
		return err
	}
	if err != nil {
		return err
	}
	if _, body := template.PullRequest(in.proposal, made.findings); body != found.Body {
		if err := within(ctx, func(ctx context.Context) error { return host.SetPullRequestBody(ctx, found.Number, body) }); err != nil {
			return pushError(err)
		}
		log.Info("pull request text corrected", "riskFindings", len(made.findings))
	}
	_, err = s.setStatus(ctx, host, found.Head, githost.StatusSuccess, template.ChecksPassed(made.findings), log)
	return err
}

func (s *Step) checkAgain(ctx context.Context, host githost.Repository, in *inputs) (*checked, error) {
	if !in.registered {
		return nil, &failure{reason: string(gitproposal.UnregisteredRepository)}
	}
	// The base commit stands for the tip of the target branch: whether a pull
	// request that the target branch left behind may merge is the git host's
	// rule.
	return s.check(ctx, host, in, plumbing.NewHash(in.proposal.Spec.Git.BaseSHA))
}
