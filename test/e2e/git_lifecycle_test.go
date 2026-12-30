//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// checkState is the state of kaddie's commit status on sha.
func (g *gitea) checkState(t *testing.T, repository, sha string) string {
	t.Helper()
	var out struct {
		Statuses []struct {
			Context string `json:"context"`
			State   string `json:"status"`
		} `json:"statuses"`
	}
	g.do(t, http.MethodGet, "/repos/"+giteaUser+"/"+repository+"/commits/"+sha+"/status", nil, &out)
	for _, s := range out.Statuses {
		if s.Context == statusContext {
			return s.State
		}
	}
	return ""
}

func (g *gitea) comments(t *testing.T, repository string, number int64) (bodies []string) {
	t.Helper()
	var out []struct {
		Body string `json:"body"`
	}
	g.do(t, http.MethodGet, fmt.Sprintf("/repos/%s/%s/issues/%d/comments", giteaUser, repository, number), nil, &out)
	for _, c := range out {
		bodies = append(bodies, c.Body)
	}
	return bodies
}

// TestGT20_GT24_GT25_GT26_GT27_GT28_GT34_TheLifeOfAnAgentPullRequest follows
// pull requests on a real Gitea, where people push, merge and close too.
func TestGT20_GT24_GT25_GT26_GT27_GT28_GT34_TheLifeOfAnAgentPullRequest(t *testing.T) {
	const repo, otherRepo = "infra", "other"
	web := newFile("app/web.yaml", "{apiVersion: v1, kind: Service, metadata: {name: web}, spec: {type: ClusterIP}}\n")
	edit := fileEdit("app/web.yaml", "ClusterIP", "NodePort")
	g := startGitea(t)
	bases := map[string]string{repo: g.repository(t, repo, web), otherRepo: g.repository(t, otherRepo, web)}
	g.token = g.bot(t, repo)
	g.must(t, http.MethodPut, "/repos/"+giteaUser+"/"+otherRepo+"/collaborators/"+giteaBot, map[string]any{"permission": "write"})
	g.giveCredentials(t)
	st := installAgentStack(t, stackOption{
		helm:     append(gitAdapterValues(t, g), "--set", "gitAdapter.recheckIntervalMinutes=1"),
		rollouts: []string{gitAdapter},
	})
	entries := func(paths ...v1.DeployPath) []v1.Repository {
		return []v1.Repository{g.entry(repo, paths...), g.entry(otherRepo, v1.DeployPath{Name: "app", Path: "app", Tool: "Plain", Namespace: "shop"})}
	}
	registerRepositories(t, entries()...)
	tools := &repoTools{toolsCaller: newToolsCaller(t, st.caPEM)}
	setMode := func(mode v1.Mode) {
		t.Helper()
		updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode = mode })
	}
	t.Cleanup(func() { setMode(v1.ModeEnabled) })

	propose := func(t *testing.T, repository, sessionID string, edits ...v1.GitEdit) *v1.SREProposal {
		t.Helper()
		p := newGitProposal()
		p.Spec.SessionID = sessionID
		p.Spec.Git = &v1.GitProposal{Repository: repository, BaseSHA: bases[repository], Edits: edits}
		if err := admin.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { deleteIfPresent(t, p) })
		return p
	}
	approve := func(t *testing.T, p *v1.SREProposal) *v1.PRStatus {
		t.Helper()
		recordApproval(t, p, v1.ApprovalPhaseReadyForPR, waitRender(t, p).HeadTreeSHA)
		s := waitPushed(t, p, 2*time.Minute)
		if s.PR == nil || s.PR.Number == nil {
			t.Fatalf("status.pr %+v, status.pushFailure %+v", s.PR, s.PushFailure)
		}
		return s.PR
	}
	open := func(t *testing.T, repository, sessionID string, edits ...v1.GitEdit) (*v1.SREProposal, *v1.PRStatus) {
		t.Helper()
		p := propose(t, repository, sessionID, edits...)
		return p, approve(t, p)
	}
	adapterLogs := func() string {
		logs, _ := kubectlE("-n", systemNamespace, "logs", "-l", "app.kubernetes.io/name="+gitAdapter, "-c", gitAdapterContainer, "--tail=-1")
		return logs
	}
	waitPR := func(t *testing.T, p *v1.SREProposal, state v1.PRState, reason string, timeout time.Duration) *v1.PRStatus {
		t.Helper()
		deadline := time.Now().Add(timeout)
		for {
			pr := storedProposal(t, p.Name).Status.PR
			if pr.State == state && pr.ClosedReason == reason {
				return pr
			}
			if time.Now().After(deadline) {
				t.Fatalf("status.pr is %+v, want %s %s\n%s", pr, state, reason, tail(adapterLogs(), 40))
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	waitCheck := func(t *testing.T, repository string, pr *v1.PRStatus, state string) {
		t.Helper()
		waitFor(t, 45*time.Second, "the commit status "+state, func() bool { return g.checkState(t, repository, pr.HeadSHA) == state })
	}
	scale := func(replicas string) {
		t.Helper()
		kubectl(t, "-n", systemNamespace, "scale", "deploy/"+gitAdapter, "--replicas="+replicas)
		if replicas == "0" {
			waitFor(t, 2*time.Minute, "the pods to go away", func() bool {
				out, err := kubectlE("-n", systemNamespace, "get", "pods", "-l", "app.kubernetes.io/name="+gitAdapter, "-o", "name")
				return err == nil && strings.TrimSpace(out) == ""
			})
		}
	}
	const withinInterval = 100 * time.Second

	sessions, started := map[string]string{}, map[string]uint64{}
	for _, outcome := range []string{"merged", "closed", "dismissed", "not pushed"} {
		id, _ := st.startSession(t, "e2e: a proposal that is "+outcome)
		sessions[outcome], started[outcome] = id, st.fetch(t, id).Summary.LastInputSeq
	}
	merged, mergedPR := open(t, repo, sessions["merged"], edit)
	foreign, foreignPR := open(t, repo, "", edit, fileCreate("app/foreign.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: a}}\n"))
	// kaddie-tools finds duplicates among the proposals that it made itself.
	declinedArgs := map[string]any{"repository": otherRepo, "baseSHA": bases[otherRepo], "edits": []v1.GitEdit{edit}, "justification": "e2e: declined"}
	raw, err := json.Marshal(declinedArgs)
	if err != nil {
		t.Fatal(err)
	}
	result, refused := tools.call(t, api.IDs{Session: sessions["closed"], Run: "run-e2e"}, "propose_git", string(raw))
	var created api.ProposalCreated
	if refused != nil || json.Unmarshal([]byte(result.Content), &created) != nil {
		t.Fatalf("propose_git = %s, %v", result.Content, refused)
	}
	declined := storedProposal(t, created.Name)
	t.Cleanup(func() { deleteIfPresent(t, declined) })
	declinedPR := approve(t, declined)
	_, otherPR := open(t, otherRepo, "", edit, fileCreate("app/other.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: b}}\n"))

	t.Run("GT34 a changed entry checks only its own pull requests", func(t *testing.T) {
		outdated := func(repository string, number int64) {
			t.Helper()
			g.must(t, http.MethodPatch, fmt.Sprintf("/repos/%s/%s/pulls/%d", giteaUser, repository, number), map[string]any{"body": "outdated"})
		}
		correct := func(repository string, number int64) bool { return g.pull(t, repository, number).Body != "outdated" }
		// The interval's check has just run once this passes, so the next one is
		// most of a minute away.
		outdated(repo, *mergedPR.Number)
		outdated(otherRepo, *otherPR.Number)
		waitFor(t, withinInterval, "the interval to check both", func() bool {
			return correct(repo, *mergedPR.Number) && correct(otherRepo, *otherPR.Number)
		})
		outdated(repo, *mergedPR.Number)
		outdated(otherRepo, *otherPR.Number)
		updateSREConfig(t, func(c *v1.SREConfig) {
			c.Spec.Repositories = entries(v1.DeployPath{Name: "app", Path: "app", Tool: "Plain", Namespace: "shop"})
		})
		waitFor(t, 20*time.Second, "the changed entry's pull request to be checked", func() bool { return correct(repo, *mergedPR.Number) })
		if correct(otherRepo, *otherPR.Number) {
			t.Error("the pull request of the other repository was checked too")
		}
	})

	t.Run("GT26 a pause fails the status and comments once", func(t *testing.T) {
		all := map[*v1.PRStatus]string{mergedPR: repo, foreignPR: repo, declinedPR: otherRepo, otherPR: otherRepo}
		setMode(v1.ModeExecutionPaused)
		for pr, repository := range all {
			waitCheck(t, repository, pr, "failure")
		}
		// A new process looks at each pull request again.
		kubectl(t, "-n", systemNamespace, "rollout", "restart", "deploy/"+gitAdapter)
		waitRolledOut(t, gitAdapter)
		g.must(t, http.MethodPatch, fmt.Sprintf("/repos/%s/%s/pulls/%d", giteaUser, otherRepo, *declinedPR.Number), map[string]any{"state": "closed"})
		waitPR(t, declined, v1.PRStateClosed, "ClosedByReviewer", withinInterval)
		for pr, repository := range all {
			if got := g.comments(t, repository, *pr.Number); len(got) != 1 || !strings.Contains(got[0], "kaddie is paused") {
				t.Errorf("the comments on %s are %q, want one about the pause", pr.URL, got)
			}
		}
		delete(all, declinedPR)
		setMode(v1.ModeEnabled)
		for pr, repository := range all {
			waitCheck(t, repository, pr, "success")
			if got := g.pull(t, repository, *pr.Number); got.State != "open" || got.Comments != 1 {
				t.Errorf("after the pause the pull request is %+v", got)
			}
		}
	})

	t.Run("GT20 GT24 a foreign commit, and a merge", func(t *testing.T) {
		// bot's rules let nobody else push to the branch.
		g.must(t, http.MethodPatch, "/repos/"+giteaUser+"/"+repo+"/branch_protections/kaddie%2F%2A%2A", map[string]any{"push_whitelist_usernames": []string{giteaBot, giteaUser}})
		g.must(t, http.MethodPost, "/repos/"+giteaUser+"/"+repo+"/contents", map[string]any{
			"message": "one more", "branch": foreignPR.Branch, "files": []gitFile{newFile("app/extra.yaml", "a: 1\n")},
		})
		pulls := fmt.Sprintf("/repos/%s/%s/pulls/%d", giteaUser, repo, *mergedPR.Number)
		g.must(t, http.MethodPost, pulls+"/reviews", map[string]any{"event": "APPROVED", "body": "ok"})
		waitFor(t, time.Minute, "the pull request to be mergeable", func() bool { return g.pull(t, repo, *mergedPR.Number).Mergeable })
		g.must(t, http.MethodPost, pulls+"/merge", map[string]any{"Do": "merge"})
		var onHost struct {
			MergedAt time.Time `json:"merged_at"`
		}
		g.do(t, http.MethodGet, pulls, nil, &onHost)

		waitPR(t, foreign, v1.PRStateClosed, "ForeignCommit", withinInterval)
		r := g.adapter(t, repo, g.token)
		tip := mustTip(t, r, foreignPR.Branch)
		if tip == foreignPR.HeadSHA {
			t.Fatal("the branch holds no foreign commit")
		}
		if shown := g.pull(t, repo, *foreignPR.Number); shown.State != "closed" || shown.Merged || g.checkState(t, repo, tip) != "failure" {
			t.Errorf("the pull request is %+v, and the foreign commit's status is %q", shown, g.checkState(t, repo, tip))
		}
		if got := g.comments(t, repo, *foreignPR.Number); len(got) != 2 || !strings.Contains(got[1], tip) {
			t.Errorf("the comments are %q, want a second one that names %s", got, tip)
		}

		got := waitPR(t, merged, v1.PRStateMerged, "", withinInterval)
		if main := mustTip(t, r, "main"); got.MergeCommitSHA != main || got.MergedBy != giteaUser || !slices.Equal(got.ApprovedBy, []string{giteaUser}) {
			t.Errorf("status.pr is %+v, want the merge commit %s by %s, who approved it too", got, main, giteaUser)
		}
		if onHost.MergedAt.IsZero() || got.MergedAt == nil || !got.MergedAt.Time.Equal(onHost.MergedAt) {
			t.Errorf("status.pr.mergedAt is %v, want the host's %s", got.MergedAt, onHost.MergedAt)
		}
	})

	t.Run("GT24 every outcome resumes the session", func(t *testing.T) {
		recordApproval(t, propose(t, repo, sessions["dismissed"], edit), v1.ApprovalPhaseDismissed, "")
		unpushed := propose(t, repo, sessions["not pushed"], edit)
		waitRender(t, unpushed)
		recordApproval(t, unpushed, v1.ApprovalPhaseReadyForPR, strings.Repeat("a", 40))
		if s := waitPushed(t, unpushed, 2*time.Minute); s.PushFailure == nil {
			t.Fatalf("status.pr is %+v, want a push failure", s.PR)
		}
		for outcome, id := range sessions {
			waitFor(t, 2*time.Minute, "the session of the proposal that is "+outcome+" to resume", func() bool {
				return st.fetch(t, id).Summary.LastInputSeq > started[outcome]
			})
		}
	})

	t.Run("GT25 the edits that a reviewer declined aren't proposed again", func(t *testing.T) {
		tools.refused(t, "propose_git", declinedArgs, api.ReasonDuplicate)
	})

	t.Run("GT27 GT28 GL4 stops all of it, and Halted closes", func(t *testing.T) {
		halted, haltedPR := open(t, repo, "", edit, fileCreate("app/halted.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: c}}\n"))
		scale("0")
		setMode(v1.ModeHalted)
		time.Sleep(10 * time.Second)
		if got := g.pull(t, repo, *haltedPR.Number); got.State != "open" {
			t.Errorf("without kaddie-git-adapter the pull request is %s", got.State)
		}
		scale("2")
		waitPR(t, halted, v1.PRStateClosed, "Halted", 2*time.Minute)
		if a, b := g.pull(t, repo, *haltedPR.Number), g.pull(t, otherRepo, *otherPR.Number); a.State != "closed" || b.State != "closed" {
			t.Errorf("while Halted the pull requests are %s and %s", a.State, b.State)
		}
		setMode(v1.ModeEnabled)
	})

	t.Run("GT28 GL2 and GL3 take effect at once", func(t *testing.T) {
		args := map[string]any{"repository": repo, "baseSHA": bases[repo], "edits": []v1.GitEdit{fileCreate("app/gl2.yaml", "a: 1\n")}, "justification": "e2e: GL2"}
		kubectl(t, "-n", systemNamespace, "delete", "rolebinding", "kaddie-agent-propose")
		if content, e := tools.try(t, "propose_git", args); e == nil {
			t.Errorf("propose_git without the RoleBinding = %s", content)
		}

		p := propose(t, repo, "", edit, fileCreate("app/gl3.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: d}}\n"))
		tree := waitRender(t, p).HeadTreeSHA
		g.must(t, http.MethodDelete, "/users/"+giteaBot+"/tokens/e2e", nil)
		recordApproval(t, p, v1.ApprovalPhaseReadyForPR, tree)
		waitFor(t, time.Minute, "the refused credential in the log", func() bool {
			return logged(adapterLogs(), p.Name, "no pull request yet", "GitCredentialRefused")
		})
		if s := storedProposal(t, p.Name).Status; s.PR != nil || s.PushFailure != nil {
			t.Errorf("status.pr %+v, status.pushFailure %+v", s.PR, s.PushFailure)
		}
		deleteIfPresent(t, p)
		g.token = g.newToken(t, giteaBot, "write:repository", "write:issue")
		upsertSecret(t, g.credentials())
	})

	t.Run("GT24 expiry closes the pull request and ends an unapproved proposal", func(t *testing.T) {
		upgrade := func(expirySeconds int) {
			t.Helper()
			if _, err := helmE("upgrade", releaseName, chartPath(), "--namespace", releaseNamespace, "--reuse-values", "--wait",
				"--set", fmt.Sprintf("proposals.expirySeconds=%d", expirySeconds)); err != nil {
				t.Fatal(err)
			}
		}
		// New pods read the new token at once.
		kubectl(t, "-n", systemNamespace, "rollout", "restart", "deploy/"+gitAdapter)
		waitRolledOut(t, gitAdapter)
		expired, expiredPR := open(t, repo, "", edit, fileCreate("app/expired.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: e}}\n"))
		unapproved := propose(t, repo, "", edit)
		tree := waitRender(t, unapproved).HeadTreeSHA
		upgrade(1)
		waitPR(t, expired, v1.PRStateClosed, "Expired", 2*time.Minute)
		if got := g.pull(t, repo, *expiredPR.Number); got.State != "closed" || got.Merged {
			t.Errorf("the pull request is %+v", got)
		}
		recordApproval(t, unapproved, v1.ApprovalPhaseReadyForPR, tree)
		time.Sleep(5 * time.Second)
		if s := storedProposal(t, unapproved.Name).Status; s.PR != nil || s.PushFailure != nil {
			t.Errorf("an expired proposal has status.pr %+v, status.pushFailure %+v", s.PR, s.PushFailure)
		}
	})
}
