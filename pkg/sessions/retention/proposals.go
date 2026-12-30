// Package retention is the retention pass of kaddie-sessions: the only place
// it touches SREProposal objects (base §5.3, Session Store §14.5).
//
// The pass never evaluates risk. Whether a proposal is high risk neither
// closes it nor protects it, so this package must not import pkg/proposal.
package retention

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// Namespace is the only namespace that holds SREProposals.
const Namespace = "kaddie-system"

const listPageSize = 500

// Reason says why a proposal closed. The values are metric labels, so they
// are a closed, stable set.
type Reason string

const (
	ReasonExecuted          Reason = "Executed"
	ReasonPartiallyExecuted Reason = "PartiallyExecuted"
	ReasonFailed            Reason = "Failed"
	ReasonDismissed         Reason = "Dismissed"
	ReasonPRMerged          Reason = "PRMerged"
	ReasonPRClosed          Reason = "PRClosed"
	ReasonPushFailure       Reason = "PushFailure"
	ReasonExpired           Reason = "Expired"
)

// Reasons lists every Reason, for pre-creating metric series.
var Reasons = []Reason{
	ReasonExecuted, ReasonPartiallyExecuted, ReasonFailed, ReasonDismissed,
	ReasonPRMerged, ReasonPRClosed, ReasonPushFailure, ReasonExpired,
}

// NewDeletedCounter returns kaddie_sessions_retention_deleted_total{reason}.
// The caller registers it.
func NewDeletedCounter() *prometheus.CounterVec {
	return prometheus.NewCounterVec(prometheus.CounterOpts{
		Name: "kaddie_sessions_retention_deleted_total",
		Help: "Closed SREProposals deleted by retention, by the reason they closed.",
	}, []string{"reason"})
}

// ClosedAt reports whether p is closed at now and, if so, when it closed and
// why. An open proposal is never closed, whatever its content. A proposal
// with several closure facts closed at the earliest one.
//
// expiry is proposals.expirySeconds as a duration; zero or less means
// proposals never expire. A proposal expires at creationTimestamp+expiry,
// unless one of its requests was applied.
//
// A Merged or Closed PR is timed by when kaddie recorded it, not by
// status.pr.mergedAt. It, and any outcome recorded without a time, takes the
// latest status-subresource write in managedFields, then creationTimestamp.
func ClosedAt(p *v1alpha1.SREProposal, expiry time.Duration, now time.Time) (time.Time, Reason, bool) {
	var (
		at     time.Time
		reason Reason
		closed bool
	)
	consider := func(t time.Time, r Reason) {
		if !closed || t.Before(at) {
			at, reason, closed = t, r, true
		}
	}

	st := &p.Status
	if e := st.Execution; e != nil {
		if r, ok := executionReasons[e.Phase]; ok {
			consider(recordedAt(p, e.ActedAt), r)
		}
	}
	if a := st.Approval; a != nil && a.Phase == v1alpha1.ApprovalPhaseDismissed {
		consider(recordedAt(p, a.ActedAt), ReasonDismissed)
	}
	if pr := st.PR; pr != nil {
		switch pr.State {
		case v1alpha1.PRStateMerged:
			consider(recordedAt(p, nil), ReasonPRMerged)
		case v1alpha1.PRStateClosed:
			consider(recordedAt(p, nil), ReasonPRClosed)
		}
	}
	if f := st.PushFailure; f != nil {
		consider(recordedAt(p, f.At), ReasonPushFailure)
	}
	if p.Expired(expiry, now) {
		consider(p.CreationTimestamp.Add(expiry), ReasonExpired)
	}
	return at, reason, closed
}

var executionReasons = map[v1alpha1.ExecutionPhase]Reason{
	"Executed":          ReasonExecuted,
	"PartiallyExecuted": ReasonPartiallyExecuted,
	"Failed":            ReasonFailed,
	"Dismissed":         ReasonDismissed,
}

func recordedAt(p *v1alpha1.SREProposal, recorded *metav1.Time) time.Time {
	if recorded != nil {
		return recorded.Time
	}
	var latest time.Time
	for _, mf := range p.ManagedFields {
		if mf.Subresource == "status" && mf.Time != nil && mf.Time.After(latest) {
			latest = mf.Time.Time
		}
	}
	if latest.IsZero() {
		return p.CreationTimestamp.Time
	}
	return latest
}

// Proposals is one retention pass over the SREProposals in Namespace.
type Proposals struct {
	Client client.Client
	// Retention is how long after closing a proposal is kept. Zero deletes a
	// proposal as soon as it is closed.
	Retention time.Duration
	// Expiry is proposals.expirySeconds as a duration; zero means never.
	Expiry time.Duration
	// Deleted counts deletions by reason; the caller registers it.
	Deleted *prometheus.CounterVec
	// Now is the clock; nil means time.Now.
	Now func() time.Time
}

// Result counts what one pass did.
type Result struct {
	// Deleted is the proposals this pass removed.
	Deleted int
	// AlreadyGone is the proposals that vanished or were replaced between
	// the list and the delete.
	AlreadyGone int
}

// Run deletes every proposal whose closure plus Retention is not after now.
// Each delete carries a UID precondition. A proposal that is already gone, or
// whose UID no longer matches, is not an error. Other delete failures don't
// stop the pass; Run returns them joined.
func (r *Proposals) Run(ctx context.Context) (Result, error) {
	if r.Client == nil || r.Deleted == nil {
		return Result{}, errors.New("retention pass needs a client and a deleted counter")
	}
	if r.Retention < 0 {
		return Result{}, fmt.Errorf("retention must not be negative, got %s", r.Retention)
	}
	nowFn := r.Now
	if nowFn == nil {
		nowFn = time.Now
	}
	now := nowFn()

	var (
		res  Result
		errs []error
		next string
	)
	for {
		var list v1alpha1.SREProposalList
		if err := r.Client.List(ctx, &list, client.InNamespace(Namespace), client.Limit(listPageSize), client.Continue(next)); err != nil {
			return res, errors.Join(append(errs, fmt.Errorf("listing sreproposals: %w", err))...)
		}
		for i := range list.Items {
			p := &list.Items[i]
			at, reason, closed := ClosedAt(p, r.Expiry, now)
			if !closed || at.Add(r.Retention).After(now) {
				continue
			}
			uid := p.UID
			err := r.Client.Delete(ctx, p, client.Preconditions{UID: &uid})
			switch {
			case err == nil:
				res.Deleted++
				r.Deleted.WithLabelValues(string(reason)).Inc()
			case apierrors.IsNotFound(err) || apierrors.IsConflict(err):
				res.AlreadyGone++
			default:
				errs = append(errs, fmt.Errorf("deleting sreproposal %s: %w", p.Name, err))
			}
		}
		if next = list.Continue; next == "" {
			return res, errors.Join(errs...)
		}
	}
}
