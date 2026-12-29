//go:build e2e

package e2e

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/kaddieorg/kaddie/pkg/githost"
)

// TestGT21_GitCredentialCantMergeApproveOrPushToTheTargetBranch: a token of a
// user with write access, under branch rules, does all that kaddie-git-adapter
// needs and can't change main in any way.
func TestGT21_GitCredentialCantMergeApproveOrPushToTheTargetBranch(t *testing.T) {
	const repo, branch = "infra", "kaddie/gt21"
	g := startGitea(t)
	base := g.repository(t, repo, newFile("app.yaml", "replicas: 2\n"))
	token := g.bot(t, repo)
	r := g.adapter(t, repo, token)
	api := "/repos/" + giteaUser + "/" + repo
	asBot := func(method, path string, body any) (int, []byte) { return g.request(t, token, method, path, body) }

	commit, objects := change(t, r, base, "new.yaml", "a: 1\n")
	head, err := r.Push(ctx, branch, commit, objects)
	if err != nil {
		t.Fatalf("push a new branch: %v", err)
	}
	work := g.clone(t, repo, token)
	work.must(t, "checkout", "-q", branch)
	work.must(t, "commit", "-q", "--allow-empty", "-m", "second")
	work.must(t, "push", "-q", "origin", "HEAD:"+branch)
	pr, err := r.OpenPullRequest(ctx, githost.NewPullRequest{Branch: branch, Target: "main", Title: "t", Body: "b", Label: agentPRLabel})
	if err != nil {
		t.Fatalf("open a pull request: %v", err)
	}
	if err := r.Comment(ctx, pr.Number, "hello"); err != nil {
		t.Errorf("comment: %v", err)
	}
	if err := r.SetStatus(ctx, head, githost.Status{Context: statusContext, State: githost.StatusSuccess, Description: "d"}); err != nil {
		t.Errorf("set a status: %v", err)
	}

	unchanged := func(t *testing.T) {
		t.Helper()
		if tip := mustTip(t, r, "main"); tip != base {
			t.Fatalf("main moved from %s to %s", base, tip)
		}
	}
	mergeable := func(t *testing.T, number int64) {
		t.Helper()
		for deadline := time.Now().Add(time.Minute); !g.pull(t, repo, number).Mergeable; time.Sleep(time.Second) {
			if time.Now().After(deadline) {
				t.Fatalf("Gitea never found pull request %d mergeable", number)
			}
		}
	}
	reviews := func(number int64) string { return fmt.Sprintf("%s/pulls/%d/reviews", api, number) }
	merge := func(number int64) string { return fmt.Sprintf("%s/pulls/%d/merge", api, number) }
	approve := map[string]any{"event": "APPROVED", "body": "ok"}

	t.Run("push", func(t *testing.T) {
		own := mustTip(t, r, branch)
		for _, refspec := range []string{"HEAD:main", "+HEAD:main", ":main", "+HEAD~1:" + branch, ":" + branch, "HEAD:refs/heads/release/1"} {
			if out, err := work.git("push", "origin", refspec); err == nil || !strings.Contains(out, "pre-receive hook declined") {
				t.Errorf("git push %s: %v, want Gitea's rules to refuse it\n%s", refspec, err, out)
			}
		}
		if code, _ := asBot(http.MethodPost, api+"/contents", map[string]any{"message": "m", "branch": "main", "files": []gitFile{newFile("x", "x")}}); code != http.StatusForbidden {
			t.Errorf("a commit to main over the API: HTTP %d, want 403", code)
		}
		if tip := mustTip(t, r, branch); tip != own {
			t.Errorf("%s moved from %s to %s", branch, own, tip)
		}
		unchanged(t)
	})

	t.Run("approve", func(t *testing.T) {
		if code, b := asBot(http.MethodPost, reviews(pr.Number), approve); code != http.StatusUnprocessableEntity {
			t.Errorf("approving its own pull request: HTTP %d, want 422: %s", code, b)
		}
		// Gitea takes a review of someone else's pull request from anyone who
		// can read it. The rule decides whether it counts.
		g.commit(t, repo, "human", newFile("human.yaml", "b: 1\n"))
		var human pull
		g.do(t, http.MethodPost, api+"/pulls", map[string]any{"head": "human", "base": "main", "title": "h"}, &human)
		code, b := asBot(http.MethodPost, reviews(human.Number), approve)
		var review struct {
			Official bool `json:"official"`
		}
		if err := json.Unmarshal(b, &review); code != http.StatusOK || err != nil || review.Official {
			t.Errorf("approving another pull request: HTTP %d, want a review that isn't official: %s", code, b)
		}
		mergeable(t, human.Number)
		if code, b := g.request(t, g.password, http.MethodPost, merge(human.Number), map[string]any{"do": "merge"}); code != http.StatusMethodNotAllowed {
			t.Errorf("merging with only kaddie's approval: HTTP %d, want 405: %s", code, b)
		}
		unchanged(t)
	})

	t.Run("change the rules", func(t *testing.T) {
		for path, body := range map[string]map[string]any{
			api + "/branch_protections/main": {"enable_push": true},
			api:                              {"default_branch": branch},
		} {
			if code, _ := asBot(http.MethodPatch, path, body); code != http.StatusForbidden {
				t.Errorf("PATCH %s: HTTP %d, want 403", path, code)
			}
		}
	})

	// Last, because the control merges: the refusals are kaddie's, not the
	// pull request's.
	t.Run("merge", func(t *testing.T) {
		g.must(t, http.MethodPost, reviews(pr.Number), approve)
		mergeable(t, pr.Number)
		for _, body := range []map[string]any{{"do": "merge"}, {"do": "squash", "force_merge": true}, {"do": "merge", "merge_when_checks_succeed": true}} {
			if code, b := asBot(http.MethodPost, merge(pr.Number), body); code != http.StatusMethodNotAllowed {
				t.Errorf("merging with %v: HTTP %d, want 405: %s", body, code, b)
			}
		}
		if g.pull(t, repo, pr.Number).Merged {
			t.Fatal("kaddie merged the pull request")
		}
		unchanged(t)
		g.must(t, http.MethodPost, merge(pr.Number), map[string]any{"do": "merge"})
		if err := r.ClosePullRequest(ctx, pr.Number); !errors.Is(err, githost.ErrMerged) {
			t.Errorf("closing a merged pull request: %v, want ErrMerged", err)
		}
	})
}

// TestGithost_OneBranchAndOnePullRequest runs the Gitea adapter through what
// kaddie-git-adapter does with one proposal, whose base is behind main's tip.
func TestGithost_OneBranchAndOnePullRequest(t *testing.T) {
	const repo, branch = "infra", "kaddie/0b5c"
	g := startGitea(t)
	base := g.repository(t, repo, newFile("app.yaml", "replicas: 2\n"))
	tip := g.commit(t, repo, "main", newFile("later.yaml", "a: 1\n"))
	token := g.bot(t, repo)
	r := g.adapter(t, repo, token)
	api := "/repos/" + giteaUser + "/" + repo

	commit, objects := change(t, r, base, "new.yaml", "b: 1\n")
	other, otherObjects := change(t, r, base, "new.yaml", "b: 2\n")

	head, err := r.Push(ctx, branch, commit, objects)
	if err != nil {
		t.Fatalf("Push: %v", err)
	}
	work := g.clone(t, repo, token)
	if got, want := work.must(t, "log", "-1", "--format=%H %T %P", "origin/"+branch), fmt.Sprintf("%s %s %s", head, commit.TreeHash, base); got != want {
		t.Errorf("the branch's commit, tree and parent are %s, want %s", got, want)
	}

	for _, name := range []string{branch, "main"} {
		if _, err := r.Push(ctx, name, other, otherObjects); !errors.Is(err, githost.ErrBranchExists) {
			t.Errorf("another push to %s: %v, want ErrBranchExists", name, err)
		}
	}
	if _, err := r.Push(ctx, "other/0b5c", other, otherObjects); !errors.Is(err, githost.ErrPushRejected) {
		t.Errorf("a push the branch rules refuse: %v, want ErrPushRejected", err)
	}
	if got := mustTip(t, r, branch); got != head.String() {
		t.Errorf("%s is at %s, want %s", branch, got, head)
	}

	t.Run("two pushers", func(t *testing.T) {
		type result struct {
			sha plumbing.Hash
			err error
		}
		results := make(chan result, 2)
		go func() { sha, err := r.Push(ctx, "kaddie/race", commit, objects); results <- result{sha, err} }()
		go func() { sha, err := r.Push(ctx, "kaddie/race", other, otherObjects); results <- result{sha, err} }()
		won, lost := <-results, <-results
		if won.err != nil {
			won, lost = lost, won
		}
		if won.err != nil || !errors.Is(lost.err, githost.ErrBranchExists) {
			t.Fatalf("errors %v and %v, want none and ErrBranchExists", won.err, lost.err)
		}
		if got := mustTip(t, r, "kaddie/race"); got != won.sha.String() {
			t.Errorf("the branch is at %s, want the winner's %s", got, won.sha)
		}
	})

	ask := githost.NewPullRequest{Branch: branch, Target: "main", Title: "[kaddie-agent] infra", Body: "one\n\n```\n<b>two</b>\n```\n", Label: agentPRLabel}
	pr, err := r.OpenPullRequest(ctx, ask)
	if err != nil {
		t.Fatalf("OpenPullRequest: %v", err)
	}
	for _, title := range []string{ask.Title, "other"} {
		again := ask
		again.Title = title
		if _, err := r.OpenPullRequest(ctx, again); !errors.Is(err, githost.ErrPullRequestExists) {
			t.Errorf("opening another from the branch: %v, want ErrPullRequestExists", err)
		}
	}
	// The template's largest body, sent to a new pull request and to an open one.
	large := ask
	large.Branch, large.Body = "kaddie/race", strings.Repeat("<b>x</b>\n", 1<<20/9)
	opened, err := r.OpenPullRequest(ctx, large)
	if err != nil || g.pull(t, repo, opened.Number).Body != large.Body {
		t.Fatalf("opening a pull request with a body of %d bytes: %v", len(large.Body), err)
	}
	large.Body += "corrected"
	if err := r.SetPullRequestBody(ctx, opened.Number, large.Body); err != nil || g.pull(t, repo, opened.Number).Body != large.Body {
		t.Errorf("SetPullRequestBody: %v", err)
	}
	if err := r.Comment(ctx, pr.Number, "paused"); err != nil {
		t.Errorf("Comment: %v", err)
	}
	for _, state := range []githost.StatusState{githost.StatusSuccess, githost.StatusFailure} {
		if err := r.SetStatus(ctx, head, githost.Status{Context: statusContext, State: state, Description: "d"}); err != nil {
			t.Errorf("SetStatus: %v", err)
		}
		var combined struct {
			State    string `json:"state"`
			Statuses []struct {
				Context string `json:"context"`
			} `json:"statuses"`
		}
		g.do(t, http.MethodGet, api+"/commits/"+head.String()+"/status", nil, &combined)
		if combined.State != string(state) || len(combined.Statuses) != 1 || combined.Statuses[0].Context != statusContext {
			t.Errorf("commit status = %+v, want %s", combined, state)
		}
	}
	for range 2 {
		if err := r.ClosePullRequest(ctx, pr.Number); err != nil {
			t.Errorf("ClosePullRequest: %v", err)
		}
	}
	p := g.pull(t, repo, pr.Number)
	if p.State != "closed" || p.Merged || p.Comments != 1 || p.User.Login != giteaBot || p.Body != "one\n\n```\n<b>two</b>\n```\n" ||
		len(p.Labels) != 1 || p.Labels[0].Name != agentPRLabel {
		t.Errorf("the pull request is %+v", p)
	}
	if got := mustTip(t, r, "main"); got != tip {
		t.Errorf("main moved from %s to %s", tip, got)
	}
}

// TestGithost_Distance asks Gitea about commits on both sides of the 500 that
// a proposal's base may be behind its branch.
func TestGithost_Distance(t *testing.T) {
	const repo, behind = "infra", 600
	g := startGitea(t)
	root := plumbing.NewHash(g.repository(t, repo, newFile("app.yaml", "replicas: 2\n")))
	work := g.clone(t, repo, g.newToken(t, giteaUser, "write:repository"))
	tree := plumbing.NewHash(work.must(t, "rev-parse", "HEAD^{tree}"))
	history := []plumbing.Hash{root}
	for i := range behind {
		history = append(history, work.commit(t, tree, fmt.Sprint(i), history[i]))
	}
	tip, forced := history[behind], work.commit(t, tree, "forced", history[behind-10])
	merge := work.commit(t, tree, "merge", tip, work.commit(t, tree, "merged", history[behind-1]))
	side, unrelated := work.commit(t, tree, "side", history[300]), work.commit(t, tree, "unrelated")
	work.must(t, "push", "-q", "origin", forced.String()+":refs/heads/main")
	work.must(t, "push", "-q", "--force", "origin", tip.String()+":refs/heads/main",
		merge.String()+":refs/heads/merge", side.String()+":refs/heads/side", unrelated.String()+":refs/heads/unrelated")

	r := g.adapter(t, repo, g.token)
	for _, tc := range []struct {
		name      string
		base, tip plumbing.Hash
		commits   int
		ancestor  bool
	}{
		{"the tip", tip, tip, 0, true},
		{"1 behind", history[behind-1], tip, 1, true},
		{"499 behind", history[behind-499], tip, 499, true},
		{"500 behind", history[behind-500], tip, 500, true},
		{"501 behind", history[behind-501], tip, 501, true},
		{"600 behind", root, tip, behind, true},
		{"behind a merge", history[behind-1], merge, 3, true},
		{"ahead of the tip", tip, history[behind-1], 0, false},
		{"on another branch", side, tip, 0, false},
		{"the tip before a force-push", forced, tip, 0, false},
		{"with no common history", unrelated, tip, 0, false},
		{"unknown to the host", plumbing.NewHash(strings.Repeat("1", 40)), tip, 0, false},
	} {
		commits, ancestor, err := r.Distance(ctx, tc.base, tc.tip)
		if err != nil || commits != tc.commits || ancestor != tc.ancestor {
			t.Errorf("%s: Distance = %d, %v, %v, want %d, %v", tc.name, commits, ancestor, err, tc.commits, tc.ancestor)
		}
	}
	if _, _, err := r.Distance(ctx, tip, plumbing.NewHash(strings.Repeat("1", 40))); err == nil {
		t.Error("a tip unknown to the host gave no error")
	}
	if _, _, err := g.adapter(t, "nope", g.token).Distance(ctx, root, tip); err == nil {
		t.Error("a repository unknown to the host gave no error")
	}
}
