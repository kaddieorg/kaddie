package triggers

import (
	"context"
	"fmt"
	"log/slog"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

const (
	// ProposalOutcomeName is the SRETrigger kaddie-sessions installs itself.
	ProposalOutcomeName = "proposal-outcome"

	managedByLabel = "app.kubernetes.io/managed-by"
	managedByValue = "kaddie-sessions"

	retryMin = time.Second
	retryMax = time.Minute
)

// ProposalOutcomeSpec is the spec of the proposal-outcome trigger, the text
// of test/fixtures/yaml-samples/crds/sretrigger-watch-proposal-outcome.yaml
// (harness 7.4). A test keeps the two equal.
func ProposalOutcomeSpec() v1alpha1.SRETriggerSpec {
	return v1alpha1.SRETriggerSpec{
		Mode: v1alpha1.TriggerModeActive,
		Watch: &v1alpha1.WatchSource{
			APIVersion: "kaddie.org/v1alpha1",
			Resource:   "sreproposals",
			When:       "(has(object.status.execution) && has(object.status.execution.phase)) || (has(object.status.approval) && object.status.approval.phase == 'Dismissed') || (has(object.status.render) && object.status.render.phase == 'Failed') || (has(object.status.pr) && object.status.pr.state in ['Merged', 'Closed']) || has(object.status.pushFailure)",
		},
		Session: v1alpha1.TriggerSession{
			Resume: resumeProposalSession,
			Goal:   "A proposal from this session has an outcome, was dismissed by an operator, or couldn't be pushed, so no PR was opened. Check whether the problem is resolved. If it isn't, investigate further; if it couldn't be pushed, read the reason before redrafting.",
		},
		Controls: &v1alpha1.TriggerControls{Cooldown: "10m"},
	}
}

// ProposalOutcome keeps the proposal-outcome trigger in step with
// triggers.proposalOutcome.enabled. It creates the trigger when it is
// missing and never updates it, so an operator's edits survive. When
// disabled it deletes the trigger only if it carries the managed-by label
// kaddie-sessions put on it.
type ProposalOutcome struct {
	Client  client.Client
	Enabled bool
	Log     *slog.Logger
	// Retry is the first wait after a failure; it doubles up to a minute.
	// Zero means one second.
	Retry time.Duration
}

// Run reconciles until it succeeds or ctx ends, retrying failures on a
// backoff. It runs in the background: a failure never blocks serving.
func (p *ProposalOutcome) Run(ctx context.Context) {
	wait := p.Retry
	if wait <= 0 {
		wait = retryMin
	}
	for {
		err := p.Reconcile(ctx)
		if err == nil || ctx.Err() != nil {
			return
		}
		p.Log.Warn("proposal-outcome trigger not reconciled, retrying", "error", err.Error(), "retryIn", wait.String())
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
		wait = min(wait*2, retryMax)
	}
}

// Reconcile makes one attempt.
func (p *ProposalOutcome) Reconcile(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, getTimeout)
	defer cancel()
	if p.Enabled {
		t := &v1alpha1.SRETrigger{
			ObjectMeta: metav1.ObjectMeta{Name: ProposalOutcomeName, Labels: map[string]string{managedByLabel: managedByValue}},
			Spec:       ProposalOutcomeSpec(),
		}
		if err := p.Client.Create(ctx, t); err != nil && !apierrors.IsAlreadyExists(err) {
			return fmt.Errorf("create SRETrigger %s: %w", ProposalOutcomeName, err)
		}
		return nil
	}
	var t v1alpha1.SRETrigger
	if err := p.Client.Get(ctx, client.ObjectKey{Name: ProposalOutcomeName}, &t); err != nil {
		if apierrors.IsNotFound(err) {
			return nil
		}
		return fmt.Errorf("get SRETrigger %s: %w", ProposalOutcomeName, err)
	}
	if t.Labels[managedByLabel] != managedByValue {
		return nil
	}
	uid := t.UID
	if err := p.Client.Delete(ctx, &t, client.Preconditions{UID: &uid}); err != nil && !apierrors.IsNotFound(err) {
		return fmt.Errorf("delete SRETrigger %s: %w", ProposalOutcomeName, err)
	}
	return nil
}
