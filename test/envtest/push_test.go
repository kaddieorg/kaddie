//go:build envtest

package envtest

import (
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

// approveTree records alice's approval of the tree on p, as kaddie-ui would.
func approveTree(t *testing.T, p *v1.SREProposal, tree string) *v1.SREProposal {
	t.Helper()
	got := stored(t, p)
	now := metav1.Now()
	got.Status.Approval = &v1.ApprovalStatus{Phase: v1.ApprovalPhaseReadyForPR, ActedBy: "alice@example.com", ActedAt: &now, HeadTreeSHA: tree}
	if err := k8s.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}
	return got
}

// waitOutcome waits until the push step has recorded what came of p.
func (r *adapterRig) waitOutcome(t *testing.T, p *v1.SREProposal) *v1.SREProposal {
	t.Helper()
	var got *v1.SREProposal
	eventually(t, "status.pr or status.pushFailure", func() error {
		if got = stored(t, p); got.Status.PR == nil && got.Status.PushFailure == nil {
			return errors.New(r.logs.String())
		}
		return nil
	})
	return got
}

func (r *adapterRig) expectPushed(t *testing.T, p *v1.SREProposal) {
	t.Helper()
	got := r.waitOutcome(t, p)
	branch := "kaddie/" + string(p.UID)
	if pr := got.Status.PR; pr == nil || pr.State != v1.PRStateOpen || pr.Branch != branch || pr.HeadTreeSHA != got.Status.Approval.HeadTreeSHA ||
		pr.HeadSHA != r.repo.Git("rev-parse", branch) || pr.HeadTreeSHA != r.repo.Git("rev-parse", branch+"^{tree}") {
		t.Fatalf("status.pr %+v, status.pushFailure %+v", pr, got.Status.PushFailure)
	}
	var want []v1.PRDeployPath
	for _, d := range got.Status.Render.DeployPaths {
		want = append(want, v1.PRDeployPath{Name: d.Name, Namespace: d.Namespace})
	}
	if diff := cmp.Diff(want, got.Status.PR.DeployPaths); diff != "" || len(want) == 0 {
		t.Errorf("status.pr.deployPaths (-status.render +got):\n%s", diff)
	}
	if statuses := r.host.Statuses(); !slices.ContainsFunc(statuses, func(s githost.Status) bool {
		return s.SHA == got.Status.PR.HeadSHA && s.Context == "kaddie/static-checks" && s.State == "success"
	}) {
		t.Errorf("the commit statuses are %+v", statuses)
	}
}

func TestGT16_GT17_OnlyApprovedProposalsArePushed(t *testing.T) {
	r := newAdapterRig(t)
	base := r.repo.Commit(infraFiles()...).String()
	approved := r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "NodePort"))
	dismissed := r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "LoadBalancer"))
	open := r.propose(t, base, fileEdit("helm/values-prod.yaml", "3", "7"))
	r.start(t)
	for _, p := range []*v1.SREProposal{approved, dismissed, open} {
		r.waitRender(t, p, anyRender)
	}
	dismissed = stored(t, dismissed)
	dismissed.Status.Approval = &v1.ApprovalStatus{Phase: v1.ApprovalPhaseDismissed, ActedBy: "alice@example.com"}
	if err := k8s.Status().Update(ctx, dismissed); err != nil {
		t.Fatal(err)
	}
	before := approveTree(t, approved, stored(t, approved).Status.Render.HeadTreeSHA)
	r.expectPushed(t, approved)

	after := stored(t, approved)
	after.Status.PR = nil
	after.ResourceVersion, after.ManagedFields = before.ResourceVersion, before.ManagedFields
	if diff := cmp.Diff(before, after); diff != "" {
		t.Errorf("more than status.pr changed (-before +after):\n%s", diff)
	}
	if got := r.host.PullRequests(); len(got) != 1 {
		t.Errorf("%d pull requests, want one", len(got))
	}
}

func TestGT13_GT42_ThePushChecksTheBaseAndTheTreeAgain(t *testing.T) {
	r := newAdapterRig(t)
	base := r.repo.Commit(infraFiles()...).String()
	r.repo.Git("checkout", "-q", "--orphan", "elsewhere")
	unrelated := r.repo.Commit("README.md", "unrelated\n").String()
	r.repo.Git("checkout", "-q", "main")
	good := fileEdit("helm/values-prod.yaml", "3", "7")
	proposals := map[string]*v1.SREProposal{
		"TreeMismatch":   r.propose(t, base, good),
		"BaseTooOld":     r.propose(t, unrelated, good),
		"EditsDontApply": r.propose(t, base, good, fileEdit("plain/web.yaml", "gone", "x")),
	}
	r.start(t)
	for reason, p := range proposals {
		r.waitRender(t, p, anyRender)
		approveTree(t, p, strings.Repeat("a", 40))
		got := r.waitOutcome(t, p).Status
		if got.PushFailure == nil || got.PushFailure.Reason != reason || got.PushFailure.At == nil || got.PR != nil {
			t.Errorf("status.pushFailure %+v, status.pr %+v, want %s", got.PushFailure, got.PR, reason)
			continue
		}
		if d := got.PushFailure.Details; reason == "EditsDontApply" && (len(d) != 1 || d[0].Edit == nil || *d[0].Edit != 1 || d[0].Check != "NoMatch") {
			t.Errorf("details %+v, want NoMatch of edit 1", d)
		}
	}
	if got := r.repo.Git("for-each-ref", "refs/heads/kaddie"); got != "" || len(r.host.PullRequests()) != 0 {
		t.Errorf("branches %q and pull requests %+v", got, r.host.PullRequests())
	}
}

func TestGT26_NothingIsPushedWhilePaused(t *testing.T) {
	r := newAdapterRig(t)
	setMode(t, v1.ModeExecutionPaused)
	base := r.repo.Commit(infraFiles()...).String()
	p := r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "NodePort"))
	r.start(t)
	approveTree(t, p, r.waitRender(t, p, anyRender).Status.Render.HeadTreeSHA)
	// One worker takes the proposals in turn, so p has had its turn after this.
	r.waitRender(t, r.propose(t, base, fileEdit("helm/values-prod.yaml", "3", "7")), anyRender)
	if s := stored(t, p).Status; s.PR != nil || s.PushFailure != nil || len(r.host.PullRequests()) != 0 {
		t.Fatalf("while paused: status.pr %+v, status.pushFailure %+v", s.PR, s.PushFailure)
	}
	setMode(t, v1.ModeEnabled)
	r.expectPushed(t, p)
}

func TestGT17_ANewProcessFinishesAnInterruptedPush(t *testing.T) {
	r := newAdapterRig(t)
	pushed := make(chan struct{}, 100)
	r.host.Intercept = func(w http.ResponseWriter, q *http.Request) bool {
		if q.Method != http.MethodPost || !strings.HasSuffix(q.URL.Path, "/pulls") {
			return false
		}
		pushed <- struct{}{}
		w.WriteHeader(http.StatusBadGateway)
		return true
	}
	p := r.propose(t, r.repo.Commit(infraFiles()...).String(), fileEdit("plain/web.yaml", "ClusterIP", "NodePort"))
	r.start(t)
	approveTree(t, p, r.waitRender(t, p, anyRender).Status.Render.HeadTreeSHA)
	eventually(t, "the branch", func() error {
		if len(pushed) == 0 {
			return fmt.Errorf("no pull request was asked for\n%s", r.logs.String())
		}
		return nil
	})
	r.stop()
	head := r.repo.Git("rev-parse", "kaddie/"+string(p.UID))
	r.host.Intercept = nil

	r.start(t)
	r.expectPushed(t, p)
	if got := stored(t, p).Status.PR.HeadSHA; got != head || len(r.host.PullRequests()) != 1 {
		t.Errorf("headSHA %s and %d pull requests, want %s and one", got, len(r.host.PullRequests()), head)
	}
}
