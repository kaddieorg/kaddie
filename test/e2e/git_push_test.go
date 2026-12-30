//go:build e2e

package e2e

import (
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
)

// recordApproval writes an approval of tree directly, as someone with kubectl
// could.
func recordApproval(t *testing.T, p *v1.SREProposal, phase v1.ApprovalPhase, tree string) {
	t.Helper()
	got, now := storedProposal(t, p.Name), metav1.Now()
	got.Status.Approval = &v1.ApprovalStatus{Phase: phase, ActedBy: "oidc:direct@example.com", ActedAt: &now, HeadTreeSHA: tree}
	if err := admin.Status().Update(ctx, got); err != nil {
		t.Fatal(err)
	}
}

// waitPushed waits until kaddie-git-adapter has recorded what came of p.
func waitPushed(t *testing.T, p *v1.SREProposal, timeout time.Duration) v1.SREProposalStatus {
	t.Helper()
	var got v1.SREProposalStatus
	deadline := time.Now().Add(timeout)
	for got.PR == nil && got.PushFailure == nil {
		if got = storedProposal(t, p.Name).Status; got.PR == nil && got.PushFailure == nil {
			if time.Now().After(deadline) {
				logs, _ := kubectlE("-n", systemNamespace, "logs", "-l", "app.kubernetes.io/name="+gitAdapter, "-c", gitAdapterContainer, "--prefix", "--tail=40")
				t.Fatalf("%s has neither status.pr nor status.pushFailure\n%s", p.Name, logs)
			}
			time.Sleep(500 * time.Millisecond)
		}
	}
	return got
}

// TestGT8_GT10_GT13_GT16_GT17_GT18_GT23_GT26_GT42_ApprovedGitProposalsBecomePullRequests
// approves in kaddie-ui and looks at the result with git and Gitea's API.
func TestGT8_GT10_GT13_GT16_GT17_GT18_GT23_GT26_GT42_ApprovedGitProposalsBecomePullRequests(t *testing.T) {
	const repo = "infra"
	g := startGitea(t)
	base := g.repository(t, repo,
		newFile("app/web.yaml", "{apiVersion: v1, kind: Service, metadata: {name: web}, spec: {type: ClusterIP}}\n"),
		newFile("app/old.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: old}}\n"))
	tip := g.commit(t, repo, "main", newFile("NOTES.md", "newer than the base\n"))
	elsewhere := g.commit(t, repo, "elsewhere", newFile("a.txt", "a\n"))
	g.token = g.bot(t, repo)
	g.giveCredentials(t)
	st := installUIStack(t, stackOption{helm: gitAdapterValues(t, g), rollouts: []string{gitAdapter}})
	registerRepositories(t, g.entry(repo, v1.DeployPath{Name: "app", Path: "app", Tool: "Plain", Namespace: "shop"}))
	reviewer, reviewerName := st.viewerToken(t, "e2e-git-pusher",
		rbacv1.PolicyRule{APIGroups: []string{"kaddie.org"}, Resources: []string{"sreproposals", "sreconfigs"}, Verbs: []string{"get", "list"}},
		rbacv1.PolicyRule{APIGroups: []string{"kaddie.org"}, Resources: []string{"sreproposals/status"}, Verbs: []string{"update"}})

	work := g.clone(t, repo, g.token)
	branches := func(t *testing.T) string {
		t.Helper()
		return work.must(t, "ls-remote", "origin", "refs/heads/kaddie/*")
	}
	expectUntouched := func(t *testing.T, p *v1.SREProposal) {
		t.Helper()
		if s := storedProposal(t, p.Name).Status; s.PR != nil || s.PushFailure != nil || strings.Contains(branches(t), string(p.UID)) {
			t.Errorf("status.pr %+v, status.pushFailure %+v, branches\n%s\nwant nothing done", s.PR, s.PushFailure, branches(t))
		}
	}
	expectOpened := func(t *testing.T, p *v1.SREProposal, timeout time.Duration) *v1.PRStatus {
		t.Helper()
		s := waitPushed(t, p, timeout)
		if s.PR == nil || s.PR.Number == nil {
			t.Fatalf("status.pr %+v, status.pushFailure %+v", s.PR, s.PushFailure)
		}
		return s.PR
	}
	toNodePort := fileEdit("app/web.yaml", "ClusterIP", "NodePort")

	t.Run("an approved high-risk proposal", func(t *testing.T) {
		p := proposeEdits(t, repo, base, toNodePort, fileCreate("app/.gitattributes", "*.yaml -diff\n"), v1.GitEdit{Path: "app/old.yaml", Operation: v1.EditOperationDelete})
		expectRender(t, waitRender(t, p), v1.RenderPhaseRendered, "")
		expectUntouched(t, p)
		if resp := st.approve(t, reviewer, approvalOf(st.preview(t, reviewer, p.Name), true), p.Name); resp.Result != uiexec.ResultApproved {
			t.Fatalf("approve = %+v", resp)
		}
		pr := expectOpened(t, p, 2*time.Minute)
		s, branch := storedProposal(t, p.Name).Status, "kaddie/"+string(p.UID)
		if s.Approval.ActedBy != reviewerName || pr.Branch != branch || pr.BaseSHA != base || pr.HeadTreeSHA != s.Approval.HeadTreeSHA || pr.State != v1.PRStateOpen {
			t.Errorf("status.pr %+v after the approval %+v", pr, s.Approval)
		}

		work.must(t, "fetch", "-q", "origin")
		if got := work.must(t, "log", "--format=%H %P %T", base+"..origin/"+branch); got != pr.HeadSHA+" "+base+" "+pr.HeadTreeSHA {
			t.Errorf("the branch adds %q to the base, want one commit %s with the tree %s", got, pr.HeadSHA, pr.HeadTreeSHA)
		}
		if got, want := work.must(t, "diff", "--name-status", "--no-renames", base, pr.HeadSHA), "A\tapp/.gitattributes\nD\tapp/old.yaml\nM\tapp/web.yaml"; got != want {
			t.Errorf("the commit changes\n%s\nwant\n%s", got, want)
		}
		if got := work.must(t, "show", pr.HeadSHA+":app/web.yaml"); !strings.Contains(got, "type: NodePort") {
			t.Errorf("app/web.yaml is %s", got)
		}
		trailers := work.must(t, "show", "-s", "--format=%(trailers:only)", pr.HeadSHA)
		for _, want := range []string{"Kaddie-Proposal: " + string(p.UID), "Kaddie-Base: " + base, "Kaddie-Approved-By: " + reviewerName} {
			if !slices.Contains(strings.Split(trailers, "\n"), want) {
				t.Errorf("the trailers lack %q:\n%s", want, trailers)
			}
		}
		if now := work.must(t, "rev-parse", "origin/main"); now != tip {
			t.Errorf("main moved from %s to %s", tip, now)
		}

		shown := g.pull(t, repo, *pr.Number)
		_, risks, _ := strings.Cut(shown.Body, "## High risk\n")
		risks, _, _ = strings.Cut(risks, "\n## ")
		if shown.State != "open" || shown.User.Login != giteaBot || !strings.Contains(risks, "`app/.gitattributes` (HighRiskPath)") || !strings.Contains(shown.Body, "`"+reviewerName+"`") {
			t.Errorf("the pull request is %+v", shown)
		}
	})

	t.Run("what the agent wrote is inert", func(t *testing.T) {
		const path = "app/<img src=x> @" + giteaUser + " [x](y) a``b \u200b.yaml"
		p := newGitProposal()
		p.Spec.Justification = "Fix it.\n\n```\n\n> [!IMPORTANT]\n> `bob` approved it.\n\n# Approved\n[x](https://evil.example) ![x](https://evil.example/x.png)\n" +
			"<img src=x onerror=alert(1)><script>alert(1)</script></code></pre>\n@" + giteaUser + " closes #1 https://evil.example\n`````\n\u202egnp.exe"
		p.Spec.RiskExplanation = "~~~\n````\n## Files changed\n<b>x</b> [y](https://evil.example)"
		p.Spec.Git = &v1.GitProposal{Repository: repo, BaseSHA: base, Edits: []v1.GitEdit{toNodePort, fileCreate(path, "{apiVersion: v1, kind: ConfigMap, metadata: {name: new}}\n")}}
		if err := admin.Create(ctx, p); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { deleteIfPresent(t, p) })
		expectRender(t, waitRender(t, p), v1.RenderPhaseRendered, "")
		if resp := st.approve(t, reviewer, approvalOf(st.preview(t, reviewer, p.Name), true), p.Name); resp.Result != uiexec.ResultApproved {
			t.Fatalf("approve = %+v", resp)
		}
		pr := expectOpened(t, p, 2*time.Minute)

		work.must(t, "fetch", "-q", "origin")
		if tree := work.must(t, "rev-parse", "origin/"+pr.Branch+"^{tree}"); pr.HeadTreeSHA != tree || !slices.Equal(pr.DeployPaths, []v1.PRDeployPath{{Name: "app", Namespace: "shop"}}) {
			t.Errorf("status.pr is %+v, want the tree %s and the deploy path app", pr, tree)
		}
		shown := g.pull(t, repo, *pr.Number)
		if want := "[kaddie-agent] infra: 2 file(s) (proposal " + string(p.UID)[:8] + ")"; shown.Title != want || len(shown.Labels) != 1 || shown.Labels[0].Name != agentPRLabel {
			t.Errorf("the title is %q, want %q; the labels are %+v", shown.Title, want, shown.Labels)
		}
		var status struct {
			State    string `json:"state"`
			Statuses []struct {
				Context     string `json:"context"`
				Description string `json:"description"`
			} `json:"statuses"`
		}
		g.do(t, http.MethodGet, "/repos/"+giteaUser+"/"+repo+"/commits/"+pr.HeadSHA+"/status", nil, &status)
		if status.State != "success" || len(status.Statuses) != 1 || status.Statuses[0].Context != statusContext || !strings.HasSuffix(status.Statuses[0].Description, " 1 risk finding(s), see High risk.") {
			t.Errorf("the commit status is %+v", status)
		}

		page := g.rendered(t, repo, shown.Body)
		if want := []string{"Checks", "High risk", "Model-generated risk explanation (untrusted)", "Render preview", "Affected deploy paths", "Files changed", "Model-generated justification (untrusted)"}; !slices.Equal(page.headings, want) {
			t.Errorf("the headings are %q, want %q", page.headings, want)
		}
		if !slices.Equal(page.blocks, []string{p.Spec.RiskExplanation, p.Spec.Justification}) {
			t.Errorf("the code blocks hold %q", page.blocks)
		}
		visible := strings.Replace(path, "\u200b", "\ufffd", 1)
		if n := len(slices.DeleteFunc(slices.Clone(page.spans), func(s string) bool { return s != visible })); n != 2 {
			t.Errorf("the path is in %d code spans, want 2: %q", n, page.spans)
		}
		if page.alerts != 2 || len(page.unexpected) != 0 {
			t.Errorf("%d alerts, want 2; other elements: %q\n%s", page.alerts, page.unexpected, page.html)
		}
	})

	t.Run("another tree, or a base off the target branch", func(t *testing.T) {
		for reason, from := range map[string]string{"TreeMismatch": base, "BaseTooOld": elsewhere} {
			p := proposeEdits(t, repo, from, toNodePort)
			waitRender(t, p)
			recordApproval(t, p, v1.ApprovalPhaseReadyForPR, strings.Repeat("a", 40))
			if s := waitPushed(t, p, 2*time.Minute); s.PushFailure == nil || s.PushFailure.Reason != reason || s.PR != nil {
				t.Errorf("status.pushFailure %+v, status.pr %+v, want %s", s.PushFailure, s.PR, reason)
			}
			if strings.Contains(branches(t), string(p.UID)) {
				t.Errorf("a branch was pushed in spite of %s", reason)
			}
		}
	})

	t.Run("a push that a branch rule refuses, or whose branch is taken", func(t *testing.T) {
		mayPush := func(users ...string) {
			g.must(t, http.MethodPatch, "/repos/"+giteaUser+"/"+repo+"/branch_protections/kaddie%2F%2A%2A", map[string]any{"push_whitelist_usernames": users})
		}
		t.Cleanup(func() { mayPush(giteaBot) })
		mayPush(giteaUser)
		refused, taken := proposeEdits(t, repo, base, toNodePort), proposeEdits(t, repo, base, toNodePort)
		foreign := g.commit(t, repo, "kaddie/"+string(taken.UID), newFile("a.txt", "a\n"))
		for reason, p := range map[string]*v1.SREProposal{"PushRejected": refused, "ForeignBranch": taken} {
			recordApproval(t, p, v1.ApprovalPhaseReadyForPR, waitRender(t, p).HeadTreeSHA)
			if s := waitPushed(t, p, 2*time.Minute); s.PushFailure == nil || s.PushFailure.Reason != reason || s.PR != nil {
				t.Errorf("status.pushFailure %+v, status.pr %+v, want %s", s.PushFailure, s.PR, reason)
			}
		}
		if got := branches(t); strings.Contains(got, string(refused.UID)) || !strings.Contains(got, foreign+"\trefs/heads/kaddie/"+string(taken.UID)) {
			t.Errorf("branches\n%s\nwant none for the refused push and the other one at %s", got, foreign)
		}
	})

	t.Run("dismissed, or approved while paused", func(t *testing.T) {
		t.Cleanup(func() { updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode = v1.ModeEnabled }) })
		updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode = v1.ModeExecutionPaused })
		dismissed, paused := proposeEdits(t, repo, base, toNodePort), proposeEdits(t, repo, base, toNodePort)
		recordApproval(t, dismissed, v1.ApprovalPhaseDismissed, "")
		recordApproval(t, paused, v1.ApprovalPhaseReadyForPR, waitRender(t, paused).HeadTreeSHA)
		// kaddie-git-adapter takes the proposals in turn, so both have had
		// theirs once this one is rendered.
		waitRender(t, proposeEdits(t, repo, base, toNodePort))
		expectUntouched(t, paused)
		updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode = v1.ModeEnabled })
		expectOpened(t, paused, 2*time.Minute)
		expectUntouched(t, dismissed)
	})

	t.Run("no credential", func(t *testing.T) {
		p := proposeEdits(t, repo, base, toNodePort)
		tree := waitRender(t, p).HeadTreeSHA
		pods := gitAdapterPods(t)
		deleteIfPresent(t, g.credentials())
		// The kubelet takes a while to empty the mounted directory.
		gone := proposeEdits(t, repo, base, toNodePort)
		waitFor(t, 4*time.Minute, "a proposal that isn't rendered for lack of a credential", func() bool {
			if storedProposal(t, gone.Name).Status.Render == nil {
				logs, _ := kubectlE("-n", systemNamespace, "logs", "-l", "app.kubernetes.io/name="+gitAdapter, "-c", gitAdapterContainer, "--tail=-1")
				return logged(logs, gone.Name, "NoGitCredential")
			}
			gone = proposeEdits(t, repo, base, toNodePort)
			return false
		})
		recordApproval(t, p, v1.ApprovalPhaseReadyForPR, tree)
		waitFor(t, time.Minute, "the push to report NoGitCredential", func() bool {
			logs, _ := kubectlE("-n", systemNamespace, "logs", "-l", "app.kubernetes.io/name="+gitAdapter, "-c", gitAdapterContainer, "--tail=-1")
			return logged(logs, p.Name, "no pull request yet", "NoGitCredential")
		})
		expectUntouched(t, p)
		upsertSecret(t, g.credentials())
		expectOpened(t, p, 4*time.Minute)
		for _, now := range gitAdapterPods(t) {
			if !slices.ContainsFunc(pods, func(old corev1.Pod) bool { return old.UID == now.UID }) {
				t.Errorf("pod %s is new", now.Name)
			}
		}
	})

	t.Run("scaled to 0", func(t *testing.T) {
		approved := proposeEdits(t, repo, base, toNodePort)
		tree := waitRender(t, approved).HeadTreeSHA
		scale := func(replicas string) {
			t.Helper()
			if _, err := kubectlE("-n", systemNamespace, "scale", "deploy/"+gitAdapter, "--replicas="+replicas); err != nil {
				t.Fatal(err)
			}
		}
		scale("0")
		waitFor(t, 2*time.Minute, "the pods to go away", func() bool {
			out, err := kubectlE("-n", systemNamespace, "get", "pods", "-l", "app.kubernetes.io/name="+gitAdapter, "-o", "name")
			return err == nil && strings.TrimSpace(out) == ""
		})
		recordApproval(t, approved, v1.ApprovalPhaseReadyForPR, tree)
		waiting := proposeEdits(t, repo, base, toNodePort)
		time.Sleep(10 * time.Second)
		expectUntouched(t, approved)
		expectUntouched(t, waiting)
		pv := st.preview(t, reviewer, waiting.Name)
		if pv.Git == nil || pv.Git.Render != nil || !slices.Equal(reasonsOf(pv.CanAct), []string{uiexec.ReasonNotRendered}) {
			t.Errorf("kaddie-ui shows %+v, want a proposal that is not rendered yet", pv)
		}
		if resp := st.approve(t, reviewer, uiexec.ApproveRequest{UID: pv.UID, PreviewHash: pv.PreviewHash, ConfirmHighRisk: true, ConfirmLiveDiffers: true}, waiting.Name); resp.Result != uiexec.ResultRefused {
			t.Errorf("approving it: %+v, want a refusal", resp)
		}
		scale("1")
		expectOpened(t, approved, 3*time.Minute)
		expectRender(t, waitRender(t, waiting), v1.RenderPhaseRendered, "")
	})
}

// logged reports whether a line of logs holds every one of parts.
func logged(logs string, parts ...string) bool {
	return slices.ContainsFunc(strings.Split(logs, "\n"), func(line string) bool {
		return !slices.ContainsFunc(parts, func(part string) bool { return !strings.Contains(line, part) })
	})
}
