//go:build envtest

package envtest

import (
	"fmt"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/sessions/retention"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

// open renders, approves and pushes a change of the registered repository, and
// returns the proposal and its pull request.
func (r *adapterRig) open(t *testing.T, p *v1.SREProposal) (*v1.SREProposal, *v1.PRStatus) {
	t.Helper()
	approveTree(t, p, r.waitRender(t, p, anyRender).Status.Render.HeadTreeSHA)
	r.expectPushed(t, p)
	return p, stored(t, p).Status.PR
}

// waitPR waits until status.pr of p has the state and the reason.
func (r *adapterRig) waitPR(t *testing.T, p *v1.SREProposal, state v1.PRState, reason string) *v1.PRStatus {
	t.Helper()
	var got *v1.PRStatus
	eventually(t, fmt.Sprintf("status.pr %s %s", state, reason), func() error {
		if got = stored(t, p).Status.PR; got.State != state || got.ClosedReason != reason {
			return fmt.Errorf("status.pr is %+v\n%s", got, r.logs.String())
		}
		return nil
	})
	return got
}

// waitCheck waits until the newest commit status of the pull request has the
// state.
func (r *adapterRig) waitCheck(t *testing.T, pr *v1.PRStatus, state string) {
	t.Helper()
	eventually(t, "the commit status "+state, func() error {
		last := ""
		for _, s := range r.host.Statuses() {
			if s.SHA == pr.HeadSHA {
				last = s.State
			}
		}
		if last != state {
			return fmt.Errorf("the commit status is %q\n%s", last, r.logs.String())
		}
		return nil
	})
}

func (r *adapterRig) pull(pr *v1.PRStatus) githost.PullRequest {
	return r.host.PullRequests()[*pr.Number-1]
}

func TestGT26_GT27_AChangeOfTheModeReachesOpenPullRequests(t *testing.T) {
	r := newAdapterRig(t)
	base := r.repo.Commit(infraFiles()...).String()
	r.start(t)
	first, pr1 := r.open(t, r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "NodePort")))
	second, pr2 := r.open(t, r.propose(t, base, fileEdit("helm/values-prod.yaml", "3", "7")))

	setMode(t, v1.ModeExecutionPaused)
	for _, pr := range []*v1.PRStatus{pr1, pr2} {
		r.waitCheck(t, pr, "failure")
	}
	setMode(t, v1.ModeEnabled)
	for _, pr := range []*v1.PRStatus{pr1, pr2} {
		r.waitCheck(t, pr, "success")
		if got := r.pull(pr); got.State != "open" || len(got.Comments) != 1 {
			t.Errorf("after the pause the pull request is %s with the comments %+v, want it open with one", got.State, got.Comments)
		}
	}

	deleteSREConfig(t)
	for p, pr := range map[*v1.SREProposal]*v1.PRStatus{first: pr1, second: pr2} {
		r.waitPR(t, p, v1.PRStateClosed, "Halted")
		if got := r.pull(pr).State; got != "closed" {
			t.Errorf("the pull request is %s", got)
		}
	}
	setMode(t, v1.ModeEnabled)
	r.setDeployPaths(t, infraDeployPaths)
	_, pr3 := r.open(t, r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "LoadBalancer")))
	if a, b := r.pull(pr1).State, r.pull(pr2).State; a != "closed" || b != "closed" || *pr3.Number != 3 {
		t.Errorf("enabled again, the closed pull requests are %s and %s, and the new one is %d", a, b, *pr3.Number)
	}
}

func TestGT24_ExpiryClosesThePullRequestOnTime(t *testing.T) {
	r := newAdapterRig(t)
	r.config.Render.Expiry = 15 * time.Second
	base := r.repo.Commit(infraFiles()...).String()
	r.start(t)
	p, pr := r.open(t, r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "NodePort")))
	unapproved := r.propose(t, base, fileEdit("helm/values-prod.yaml", "3", "7"))
	r.waitPR(t, p, v1.PRStateClosed, "Expired")
	if early := time.Until(stored(t, p).CreationTimestamp.Add(r.config.Render.Expiry)); early > 0 || r.pull(pr).State != "closed" {
		t.Errorf("closed %s before the expiry, and the pull request is %s", early, r.pull(pr).State)
	}
	if s := stored(t, unapproved).Status; s.PR != nil || s.PushFailure != nil {
		t.Errorf("the unapproved proposal has status.pr %+v, status.pushFailure %+v", s.PR, s.PushFailure)
	}
}

func TestGT20_GT24_TheIntervalFindsWhatHappenedOnTheGitHost(t *testing.T) {
	r := newAdapterRig(t)
	r.config.RecheckInterval = time.Second
	base := r.repo.Commit(infraFiles()...).String()
	r.start(t)
	foreign, foreignPR := r.open(t, r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "NodePort")))
	merged, mergedPR := r.open(t, r.propose(t, base, fileEdit("helm/values-prod.yaml", "3", "7")))
	declined, declinedPR := r.open(t, r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "LoadBalancer")))
	untouched, untouchedPR := r.open(t, r.propose(t, base, fileEdit("helm/values-prod.yaml", "3", "8")))

	r.repo.Git("checkout", "-q", foreignPR.Branch)
	r.repo.Commit("plain/web.yaml", "{}\n")
	r.repo.Git("checkout", "-q", "main")
	mergedAt := time.Date(2026, 12, 2, 8, 0, 0, 0, time.UTC)
	r.host.Change(*mergedPR.Number, func(p *githost.PullRequest) {
		p.MergedAt = mergedAt
		p.State, p.ClosedBy, p.MergeCommit, p.Reviews = "merged", "dave", "478762dc", []githost.Review{{User: "erin", Official: true}}
	})
	r.host.Change(*declinedPR.Number, func(p *githost.PullRequest) { p.State, p.ClosedBy = "closed", "dave" })

	r.waitPR(t, foreign, v1.PRStateClosed, "ForeignCommit")
	if got := r.pull(foreignPR); got.State != "closed" || len(got.Comments) != 1 {
		t.Errorf("the pull request with a foreign commit is %+v", got)
	}
	r.waitPR(t, declined, v1.PRStateClosed, "ClosedByReviewer")
	if got := r.waitPR(t, merged, v1.PRStateMerged, ""); got.MergeCommitSHA != "478762dc" || got.MergedAt == nil || !got.MergedAt.Time.Equal(mergedAt) || got.MergedBy != "dave" || len(got.ApprovedBy) != 1 || got.ApprovedBy[0] != "erin" {
		t.Errorf("status.pr of the merged pull request is %+v", got)
	}
	if got := stored(t, untouched).Status.PR; got.State != v1.PRStateOpen || r.pull(untouchedPR).State != "open" {
		t.Errorf("status.pr of the untouched pull request is %+v", got)
	}
}

func TestGT34_AChangedEntryChecksOnlyItsOwnPullRequests(t *testing.T) {
	r := newAdapterRig(t)
	base := r.repo.Commit(infraFiles()...).String()
	other := r.host.Repo(t, "acme/other.git")
	other.ServeAnyCommit()
	otherBase := other.Commit(infraFiles()...).String()
	paths := infraDeployPaths[:1]
	entry := func(name string, paths []v1.DeployPath) v1.Repository {
		return v1.Repository{Name: name, URL: r.host.URL + "/acme/" + name + ".git", TargetBranch: "main", DeployPaths: paths}
	}
	register := func(repos ...v1.Repository) {
		t.Helper()
		var cfg v1.SREConfig
		if err := k8s.Get(ctx, client.ObjectKey{Name: v1.SREConfigName}, &cfg); err != nil {
			t.Fatal(err)
		}
		cfg.Spec.Repositories = repos
		if err := k8s.Update(ctx, &cfg); err != nil {
			t.Fatal(err)
		}
	}
	register(entry("infra", paths), entry("other", paths))
	r.start(t)
	r.open(t, r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "NodePort")))
	q := gitProposal(fileEdit("plain/web.yaml", "ClusterIP", "NodePort"))
	q.Spec.Git.Repository, q.Spec.Git.BaseSHA = "other", otherBase
	expectAdmitted(t, q)
	approveTree(t, q, r.waitRender(t, q, anyRender).Status.Render.HeadTreeSHA)
	r.waitOutcome(t, q)

	requests := func(repo string) (n int) {
		for _, q := range r.host.Requests() {
			if strings.Contains(q.URI, "/acme/"+repo) {
				n++
			}
		}
		return n
	}
	// settled waits until the worker is idle, and returns the requests so far.
	settled := func() (infra, other int) {
		t.Helper()
		for i := 0; i < 5; i++ {
			a, b := requests("infra"), requests("other")
			time.Sleep(500 * time.Millisecond)
			if a != requests("infra") || b != requests("other") {
				i = -1
			}
		}
		return requests("infra"), requests("other")
	}
	infraBefore, otherBefore := settled()
	register(entry("infra", nil), entry("other", paths))
	eventually(t, "a check of the pull request of infra", func() error {
		if requests("infra") == infraBefore {
			return fmt.Errorf("no request\n%s", r.logs.String())
		}
		return nil
	})
	infraAfter, otherAfter := settled()
	if otherAfter != otherBefore {
		t.Errorf("%d requests about the repository other, want none", otherAfter-otherBefore)
	}

	setMode(t, v1.ModeExecutionPaused)
	infraPaused, otherPaused := settled()
	if infraPaused == infraAfter || otherPaused == otherAfter {
		t.Error("the pause didn't reach both pull requests")
	}
	register(entry("infra", paths), entry("other", nil))
	if a, b := settled(); a != infraPaused || b != otherPaused {
		t.Errorf("%d and %d requests for changes made while paused, want none", a-infraPaused, b-otherPaused)
	}
	setMode(t, v1.ModeEnabled)
	if a, b := settled(); a == infraPaused || b == otherPaused {
		t.Error("the return to Enabled didn't check both pull requests")
	}
}

func TestGT25_RetentionRemovesClosedGitProposalsAndNoOpenOne(t *testing.T) {
	status := map[string]v1.SREProposalStatus{
		"ret-git-declined":  {PR: &v1.PRStatus{State: v1.PRStateClosed, ClosedReason: "ClosedByReviewer"}},
		"ret-git-dismissed": {Approval: &v1.ApprovalStatus{Phase: v1.ApprovalPhaseDismissed, ActedBy: "alice@example.com", ActedAt: &metav1.Time{Time: time.Now()}}},
		"ret-git-unpushed":  {PushFailure: &v1.PushFailure{Reason: "BaseTooOld", At: &metav1.Time{Time: time.Now()}}},
		"ret-git-pr-open":   {PR: &v1.PRStatus{State: v1.PRStateOpen}},
		"ret-git-rendering": {},
	}
	for name, s := range status {
		cleanRetentionProposals(t, name)
		p := gitProposal(fileEdit("a.yaml", "a", "b"))
		p.Name, p.GenerateName = name, ""
		if err := k8s.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
		p.Status = s
		if err := k8s.Status().Update(ctx, p); err != nil {
			t.Fatal(err)
		}
	}
	at := func(after time.Duration) {
		t.Helper()
		pass := &retention.Proposals{Client: k8s, Retention: time.Hour, Deleted: retention.NewDeletedCounter(), Now: func() time.Time { return time.Now().Add(after) }}
		if _, err := pass.Run(ctx); err != nil {
			t.Fatal(err)
		}
	}
	at(50 * time.Minute)
	for name := range status {
		if !exists(t, name) {
			t.Errorf("%s is gone before the retention time", name)
		}
	}
	at(1000 * time.Hour)
	for name := range status {
		if open := name == "ret-git-pr-open" || name == "ret-git-rendering"; exists(t, name) != open {
			t.Errorf("after the retention time %s exists: %v, want %v", name, !open, open)
		}
	}
}
