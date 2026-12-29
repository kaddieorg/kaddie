package gitpush_test

import (
	"errors"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/source"
	"github.com/kaddieorg/kaddie/pkg/gitpush"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

const pausedDescription = "kaddie is paused. This check runs again when the mode returns to Enabled."

func (r *rig) setMode(mode v1alpha1.Mode) {
	r.t.Helper()
	r.setConfig(func(s *v1alpha1.SREConfigSpec) { s.Mode = mode })
}

func (r *rig) deleteConfig() {
	r.t.Helper()
	if err := r.kube.Delete(r.t.Context(), &v1alpha1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.SREConfigName}}); err != nil {
		r.t.Fatal(err)
	}
}

// commit adds a commit to the pull request's branch, as another user could.
func (r *rig) commit() string {
	r.t.Helper()
	r.repo.Git("checkout", "-q", branch)
	head := r.repo.Commit("app/web.yaml", "replicas: 99\n").String()
	r.repo.Git("checkout", "-q", "main")
	return head
}

// change changes the pull request, which is the only one, as a person could.
func (r *rig) change(change func(*githost.PullRequest)) { r.host.Change(1, change) }

func (r *rig) pull() githost.PullRequest {
	r.t.Helper()
	all := r.host.PullRequests()
	if len(all) != 1 {
		r.t.Fatalf("%d pull requests, want 1", len(all))
	}
	return all[0]
}

// checkStatus is the newest commit status, as state and description.
func (r *rig) checkStatus() string {
	r.t.Helper()
	all := r.host.Statuses()
	if len(all) == 0 {
		r.t.Fatal("no commit status")
	}
	return all[len(all)-1].State + ": " + all[len(all)-1].Description
}

func (r *rig) ok(step *gitpush.Step) {
	r.t.Helper()
	if err := step.Reconcile(r.t.Context(), key); err != nil {
		r.t.Fatalf("Reconcile: %v\n%s", err, r.logs.String())
	}
}

// expectIdle fails if the step still asks the git host for anything.
func (r *rig) expectIdle(step *gitpush.Step) {
	r.t.Helper()
	before := len(r.host.Requests())
	r.ok(step)
	if after := r.host.Requests(); len(after) != before {
		r.t.Errorf("%d more requests went to the git host: %+v", len(after)-before, after[before:])
	}
}

func merge(p *githost.PullRequest) {
	p.State, p.ClosedBy, p.MergeCommit = "merged", "dave", "478762dc"
	p.Reviews = []githost.Review{{User: "dave", Official: true}, {User: "erin"}, {User: "frank", Official: true, Dismissed: true}}
}

func closeAs(user string) func(*githost.PullRequest) {
	return func(p *githost.PullRequest) { p.State, p.ClosedBy = "closed", user }
}

func TestGT20_GT24_GT26_GT27_EachEventOfAnOpenPullRequestHasOneOutcome(t *testing.T) {
	closed := func(reason string) v1alpha1.PRStatus {
		return v1alpha1.PRStatus{State: v1alpha1.PRStateClosed, ClosedReason: reason}
	}
	merged := v1alpha1.PRStatus{State: v1alpha1.PRStateMerged, MergeCommitSHA: "478762dc", MergedBy: "dave", ApprovedBy: []string{"dave"}}
	for name, tc := range map[string]struct {
		event func(*rig)
		want  v1alpha1.PRStatus
		// foreign: the pull request says why it was closed.
		foreign bool
	}{
		"a foreign commit":    {func(r *rig) { r.commit() }, closed("ForeignCommit"), true},
		"expiry":              {func(r *rig) { r.config.Expiry = time.Nanosecond }, closed("Expired"), false},
		"Halted":              {func(r *rig) { r.setMode(v1alpha1.ModeHalted) }, closed("Halted"), false},
		"no SREConfig":        {(*rig).deleteConfig, closed("Halted"), false},
		"a merge":             {func(r *rig) { r.change(merge) }, merged, false},
		"a close by a person": {func(r *rig) { r.change(closeAs("dave")) }, closed("ClosedByReviewer"), false},
		"a merge before Halted": {func(r *rig) {
			r.change(merge)
			r.setMode(v1alpha1.ModeHalted)
		}, merged, false},
		"a close by a person before expiry": {func(r *rig) {
			r.change(closeAs("dave"))
			r.config.Expiry = time.Nanosecond
		}, closed("ClosedByReviewer"), false},
		"Halted while paused": {func(r *rig) {
			r.setMode(v1alpha1.ModeExecutionPaused)
			r.setMode(v1alpha1.ModeHalted)
		}, closed("Halted"), false},
	} {
		for _, interrupted := range []bool{false, true} {
			t.Run(name+map[bool]string{true: ", interrupted before the record"}[interrupted], func(t *testing.T) {
				r := newRig(t)
				r.approveScale()
				want := r.pushed().DeepCopy()
				want.State, want.ClosedReason = tc.want.State, tc.want.ClosedReason
				want.MergeCommitSHA, want.MergedBy, want.ApprovedBy = tc.want.MergeCommitSHA, tc.want.MergedBy, tc.want.ApprovedBy
				tc.event(r)
				tip := r.repo.Git("rev-parse", branch)

				if interrupted {
					r.patchStatus = func() error { return errors.New("the API server went away") }
					if err := r.reconcile(); err == nil || err.Error() != source.APIServer {
						t.Fatalf("Reconcile: %v, want %s", err, source.APIServer)
					}
					r.patchStatus = nil
				}
				step := gitpush.New(r.config)
				r.ok(step)

				if diff := cmp.Diff(want, r.stored().Status.PR); diff != "" {
					t.Errorf("status.pr (-want +got):\n%s", diff)
				}
				pr := r.pull()
				if want := strings.ToLower(string(tc.want.State)); pr.State != want {
					t.Errorf("the pull request is %s, want %s", pr.State, want)
				}
				if tc.foreign {
					if len(pr.Comments) != 1 || !strings.Contains(pr.Comments[0].Body, tip) || !strings.Contains(pr.Comments[0].Body, want.HeadSHA) {
						t.Errorf("comments %+v, want one that names both commits", pr.Comments)
					}
					if got := r.host.Statuses(); got[len(got)-1].SHA != tip || got[len(got)-1].State != "failure" {
						t.Errorf("the statuses are %+v, want a failure on the foreign commit", got)
					}
				} else if len(pr.Comments) != 0 {
					t.Errorf("comments %+v, want none", pr.Comments)
				}
				if got := r.repo.Git("rev-parse", branch); got != tip {
					t.Errorf("the branch moved from %s to %s", tip, got)
				}
				action := strings.ToLower(string(tc.want.State))
				if got := r.count("kaddie_git_adapter_prs_total", action); got != 1 {
					t.Errorf("%v pull requests counted as %s, want 1", got, action)
				}
				r.expectIdle(step)
				r.expectIdle(gitpush.New(r.config))
			})
		}
	}
}

func TestGT26_APauseFailsTheStatusAndCommentsOnce(t *testing.T) {
	r := newRig(t)
	r.approveScale()
	// The next look is always due.
	r.config.RecheckInterval = -time.Second
	step := gitpush.New(r.config)
	r.ok(step)
	expect := func(when, status string, comments int) {
		t.Helper()
		if got := r.checkStatus(); got != status {
			t.Errorf("%s the commit status is %q, want %q", when, got, status)
		}
		pr := r.pull()
		if len(pr.Comments) != comments || pr.State != "open" || r.stored().Status.PR.State != v1alpha1.PRStateOpen {
			t.Errorf("%s the pull request is %s with the comments %+v, want it open with %d", when, pr.State, pr.Comments, comments)
		}
	}
	success, failure := "success: "+checksPassed, "failure: "+pausedDescription

	r.setMode(v1alpha1.ModeExecutionPaused)
	r.ok(step)
	expect("paused,", failure, 1)
	r.ok(step)
	r.ok(gitpush.New(r.config))
	expect("after another look and a restart,", failure, 1)
	r.change(func(p *githost.PullRequest) { p.Comments[0].Body = "edited by a maintainer" })
	r.ok(gitpush.New(r.config))
	expect("after someone edited the comment,", failure, 1)

	r.setMode(v1alpha1.ModeEnabled)
	r.ok(step)
	expect("enabled,", success, 1)

	r.setMode(v1alpha1.ModeExecutionPaused)
	r.ok(step)
	expect("paused again,", failure, 2)

	r.change(merge)
	r.ok(step)
	if got := r.stored().Status.PR; got.State != v1alpha1.PRStateMerged {
		t.Errorf("status.pr after a merge while paused is %+v", got)
	}
}

func TestGT26_AnInterruptedPauseStillComments(t *testing.T) {
	r := newRig(t)
	r.approveScale()
	r.pushed()
	r.setMode(v1alpha1.ModeExecutionPaused)
	r.on(func(q *http.Request) bool {
		return q.Method == http.MethodPost && strings.HasSuffix(q.URL.Path, "/comments")
	}, func(w http.ResponseWriter) bool {
		w.WriteHeader(http.StatusInternalServerError)
		return true
	})
	if err := r.reconcile(); err == nil {
		t.Fatal("a comment that failed isn't tried again")
	}
	r.ok(gitpush.New(r.config))
	if got := r.pull().Comments; len(got) != 1 {
		t.Errorf("comments %+v, want one", got)
	}
}

func TestGT20_ARecheckNeverClosesAndShowsItsResult(t *testing.T) {
	r := newRig(t)
	r.approveScale()
	r.pushed()
	body := r.pull().Body
	expect := func(when, status string) {
		t.Helper()
		if got := r.checkStatus(); got != status {
			t.Errorf("%s the commit status is %q, want %q", when, got, status)
		}
		if pr := r.pull(); pr.State != "open" || len(pr.Comments) != 0 || pr.Body != body || r.stored().Status.PushFailure != nil {
			t.Errorf("%s the pull request is %+v", when, pr)
		}
	}

	r.change(func(p *githost.PullRequest) { p.Body = "a body with other risks" })
	r.ok(gitpush.New(r.config))
	expect("after the text became outdated", "success: "+checksPassed)

	r.config.RepoFiles = 0
	r.ok(gitpush.New(r.config))
	expect("over the size cap", "failure: Checked again. The change no longer passes: TooLarge.")
	if !strings.Contains(r.logs.String(), `"reason":"TooLarge"`) {
		t.Errorf("the log doesn't name the failed check:\n%s", r.logs.String())
	}
	r.config.RepoFiles = 100
	r.ok(gitpush.New(r.config))
	expect("within the cap again", "success: "+checksPassed)

	r.setConfig(func(s *v1alpha1.SREConfigSpec) { s.Repositories = nil })
	r.ok(gitpush.New(r.config))
	expect("without its repository entry", "failure: Checked again. The change no longer passes: UnregisteredRepository.")
}

func TestGT20_TheTargetBranchMovingChangesNothing(t *testing.T) {
	r := newRig(t)
	r.approveScale()
	r.pushed()
	r.repo.Git("checkout", "-q", "--orphan", "rewritten")
	r.repo.Commit("other.md", "unrelated\n")
	r.repo.Git("branch", "-q", "-M", "rewritten", "main")
	statuses := len(r.host.Statuses())
	r.ok(gitpush.New(r.config))
	if pr := r.pull(); pr.State != "open" || len(r.host.Statuses()) != statuses {
		t.Errorf("the pull request is %+v and its status %s", pr, r.checkStatus())
	}
}

func TestGT34_OnlyAChangeOfItsOwnEntryChecksAPullRequestAgain(t *testing.T) {
	r := newRig(t)
	r.approveScale()
	step := gitpush.New(r.config)
	r.ok(step)
	expectLook := func(what string, change func(*v1alpha1.SREConfigSpec)) {
		t.Helper()
		before := len(r.host.Requests())
		r.setConfig(change)
		r.ok(step)
		if len(r.host.Requests()) == before {
			t.Errorf("%s caused no check", what)
		}
		r.expectIdle(step)
	}
	r.expectIdle(step)

	r.setConfig(func(s *v1alpha1.SREConfigSpec) {
		s.Repositories = append(s.Repositories, v1alpha1.Repository{Name: "other", URL: "https://git.example.com/acme/other", TargetBranch: "main"})
	})
	r.expectIdle(step)
	path := []v1alpha1.DeployPath{{Name: "app", Path: "app", Tool: "Plain"}}
	expectLook("a change of the entry", func(s *v1alpha1.SREConfigSpec) { s.Repositories[0].DeployPaths = path })

	expectLook("a pause", func(s *v1alpha1.SREConfigSpec) { s.Mode = v1alpha1.ModeExecutionPaused })
	r.setConfig(func(s *v1alpha1.SREConfigSpec) { s.Repositories[0].DeployPaths = nil })
	r.expectIdle(step)
	expectLook("the return to Enabled", func(s *v1alpha1.SREConfigSpec) { s.Mode = v1alpha1.ModeEnabled })
	if got := r.checkStatus(); got != "success: "+checksPassed {
		t.Errorf("the commit status is %q", got)
	}
}

func TestTheNextLookIsAtTheIntervalOrAtExpiry(t *testing.T) {
	for name, tc := range map[string]struct{ expiry, atMost, atLeast time.Duration }{
		"never expires":       {0, 15 * time.Minute, 14 * time.Minute},
		"expires sooner":      {5 * time.Minute, 5 * time.Minute, 4 * time.Minute},
		"expires a lot later": {24 * time.Hour, 15 * time.Minute, 14 * time.Minute},
		"is closed by expiry": {time.Nanosecond, 0, 0},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.approveScale()
			r.config.RecheckInterval = 15 * time.Minute
			r.pushed()
			r.config.Expiry = tc.expiry
			step := gitpush.New(r.config)
			r.ok(step)
			if got := step.Next(key); got > tc.atMost || got < tc.atLeast {
				t.Errorf("Next = %s, want %s to %s", got, tc.atLeast, tc.atMost)
			}
			open := 1.0
			if tc.atMost == 0 {
				open = 0
			}
			if got := r.metric("kaddie_git_adapter_prs_open", "").GetGauge().GetValue(); got != open {
				t.Errorf("%v pull requests are open by the gauge, want %v", got, open)
			}
		})
	}
}

// A process can stop between opening a pull request and recording it.
func TestGT24_GT26_AnUnrecordedPullRequestDoesntEscape(t *testing.T) {
	for name, tc := range map[string]struct {
		event  func(*rig)
		state  v1alpha1.PRState
		reason string
		status string
	}{
		"closed by a person": {func(r *rig) { r.change(closeAs("dave")) }, v1alpha1.PRStateClosed, "ClosedByReviewer", "success"},
		"merged":             {func(r *rig) { r.change(merge) }, v1alpha1.PRStateMerged, "", "success"},
		"a foreign commit":   {func(r *rig) { r.commit() }, v1alpha1.PRStateClosed, "ForeignCommit", "failure"},
		"Halted":             {func(r *rig) { r.setMode(v1alpha1.ModeHalted) }, v1alpha1.PRStateClosed, "Halted", "success"},
		"expiry":             {func(r *rig) { r.config.Expiry = time.Nanosecond }, v1alpha1.PRStateClosed, "Expired", "success"},
		"paused":             {func(r *rig) { r.setMode(v1alpha1.ModeExecutionPaused) }, v1alpha1.PRStateOpen, "", "failure"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.approveScale()
			r.patchStatus = func() error { return errors.New("the API server went away") }
			r.retries(source.APIServer)
			r.patchStatus = nil
			tc.event(r)

			step := gitpush.New(r.config)
			r.ok(step)
			got := r.stored().Status.PR
			if got == nil || got.State != tc.state || got.ClosedReason != tc.reason || *got.Number != 1 {
				t.Fatalf("status.pr is %+v, want pull request 1 %s %s", got, tc.state, tc.reason)
			}
			if want := strings.ToLower(string(tc.state)); r.pull().State != want {
				t.Errorf("the pull request is %s, want %s", r.pull().State, want)
			}
			if got := r.checkStatus(); !strings.HasPrefix(got, tc.status+": ") {
				t.Errorf("the commit status is %q, want %s", got, tc.status)
			}
			if r.count("kaddie_git_adapter_prs_total", "opened") != 1 {
				t.Error("the pull request isn't counted as opened")
			}
			r.expectIdle(step)
		})
	}
}

func TestABranchWhosePullRequestNeverOpensStaysAndIsLogged(t *testing.T) {
	for name, tc := range map[string]struct {
		event  func(*rig)
		reason string
	}{
		"expired":     {func(r *rig) { r.config.Expiry = time.Nanosecond }, "Expired"},
		"halted":      {func(r *rig) { r.setMode(v1alpha1.ModeHalted) }, "Halted"},
		"push failed": {func(r *rig) { r.config.RepoFiles = 0 }, "TooLarge"},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.approveScale()
			r.on(opensPullRequest, func(w http.ResponseWriter) bool {
				w.WriteHeader(http.StatusInternalServerError)
				return true
			})
			r.retries(source.GitHost)
			tc.event(r)
			step := gitpush.New(r.config)
			r.ok(step)
			if !slices.Equal(r.branches(), []string{branch}) || len(r.host.PullRequests()) != 0 {
				t.Errorf("branches %q and pull requests %+v, want the branch alone", r.branches(), r.host.PullRequests())
			}
			if want := `"msg":"the branch stays on the git host without a pull request"`; !strings.Contains(r.logs.String(), want) || !strings.Contains(r.logs.String(), `"reason":"`+tc.reason+`"`) {
				t.Errorf("the log doesn't say that the branch stays, for %s:\n%s", tc.reason, r.logs.String())
			}
			r.expectIdle(step)
		})
	}
}

func TestAnotherPullRequestWithTheNumberIsLeftAlone(t *testing.T) {
	r := newRig(t)
	r.approveScale()
	r.pushed()
	r.change(func(p *githost.PullRequest) { p.Head = "main" })
	r.setMode(v1alpha1.ModeHalted)
	if err := r.reconcile(); err == nil || err.Error() != "PullRequestNotFound" {
		t.Errorf("Reconcile: %v, want PullRequestNotFound", err)
	}
	if got := r.pull().State; got != "open" {
		t.Errorf("the pull request is %s", got)
	}
}
