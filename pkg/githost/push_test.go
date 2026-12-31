package githost_test

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	mockhost "github.com/kaddieorg/kaddie/test/mocks/githost"
)

const (
	branch  = "kaddie/0b5c"
	maxPack = 1 << 20
)

// rig is a repository with two commits on main, and a commit to push on top
// of the older one that adds new.txt.
type rig struct {
	host    *mockhost.Host
	repo    mockhost.Repo
	remote  gitrepo.Remote
	base    plumbing.Hash
	commit  *object.Commit
	objects []plumbing.EncodedObject
}

func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{host: mockhost.New(t)}
	r.repo = r.host.Repo(t, "app.git")
	r.base = r.repo.Commit("a.txt", "one", "dir/b.txt", "b")
	r.repo.Commit("a.txt", "two")
	u, err := url.Parse(r.host.URL + "/app.git")
	if err != nil {
		t.Fatal(err)
	}
	r.remote = gitrepo.Remote{URL: u, HTTP: r.host.Client(), Credential: credential(t, mockhost.Token)}
	r.commit, r.objects = r.change(t, "new")
	return r
}

func credential(t *testing.T, token string) gitrepo.Credential {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "host"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	c, err := gitrepo.NewCredentials(dir, "kaddie-git-credentials").For("host")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func (r *rig) change(t *testing.T, content string) (*object.Commit, []plumbing.EncodedObject) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tree")
	if err := r.remote.Fetch(context.Background(), r.base, dir, maxPack); err != nil {
		t.Fatal(err)
	}
	tree, objects := mockhost.AddFile(t, dir, r.base, "new.txt", content)
	who := object.Signature{Name: "kaddie", Email: "kaddie@example.com", When: time.Unix(1_800_000_000, 0).UTC()}
	return &object.Commit{Author: who, Committer: who, Message: "change\n\nKaddie-Proposal: 0b5c\n", TreeHash: tree, ParentHashes: []plumbing.Hash{r.base}}, objects
}

func (r *rig) push(branch string) (plumbing.Hash, error) {
	return githost.Push(context.Background(), r.remote, branch, r.commit, r.objects, githost.HookDeclined)
}

func (r *rig) branches() string {
	return r.repo.Git("for-each-ref", "--format=%(refname:short) %(objectname)", "refs/heads")
}

func TestPush_MakesTheBranchOneCommitAboveItsBase(t *testing.T) {
	r := newRig(t)
	before := r.branches()
	head, err := r.push(branch)
	if err != nil {
		t.Fatal(err)
	}
	git := r.repo.Git
	if got := git("rev-parse", branch); got != head.String() {
		t.Errorf("%s is at %s, Push returned %s", branch, got, head)
	}
	if got := git("rev-list", "--parents", "-1", branch); got != head.String()+" "+r.base.String() {
		t.Errorf("commit and parents = %s, want one parent %s", got, r.base)
	}
	if got := git("rev-parse", branch+"^{tree}"); got != r.commit.TreeHash.String() {
		t.Errorf("tree = %s, want %s", got, r.commit.TreeHash)
	}
	if got := git("diff", "--name-status", r.base.String(), branch); got != "A\tnew.txt" {
		t.Errorf("the commit changes %q", got)
	}
	if got := git("show", branch+":new.txt"); got != "new" {
		t.Errorf("new.txt = %q", got)
	}
	if got := git("log", "-1", "--format=%(trailers:key=Kaddie-Proposal,valueonly)", branch); got != "0b5c" {
		t.Errorf("trailer = %q", got)
	}
	if got := strings.ReplaceAll(r.branches(), branch+" "+head.String()+"\n", ""); got != before {
		t.Errorf("other branches changed: %s, were %s", got, before)
	}
}

func TestPush_NeverMovesABranch(t *testing.T) {
	t.Run("one that exists", func(t *testing.T) {
		r := newRig(t)
		first, err := r.push(branch)
		if err != nil {
			t.Fatal(err)
		}
		before := r.branches()

		if again, err := r.push(branch); !errors.Is(err, githost.ErrBranchExists) || again != first {
			t.Errorf("the same commit again: %s, %v, want %s and ErrBranchExists", again, err, first)
		}
		r.commit, r.objects = r.change(t, "other")
		for _, name := range []string{branch, "main"} {
			if _, err := r.push(name); !errors.Is(err, githost.ErrBranchExists) {
				t.Errorf("another commit to %s: %v, want ErrBranchExists", name, err)
			}
		}
		if got := r.branches(); got != before {
			t.Errorf("branches = %s, were %s", got, before)
		}
	})

	// The base is an ancestor of the commit, so that only the check that the
	// branch is absent can refuse the push.
	t.Run("one made after the refs were read", func(t *testing.T) {
		r := newRig(t)
		r.host.Intercept = func(_ http.ResponseWriter, q *http.Request) bool {
			if q.Method == http.MethodPost {
				r.repo.Git("branch", branch, r.base.String())
			}
			return false
		}
		if _, err := r.push(branch); !errors.Is(err, githost.ErrBranchExists) {
			t.Errorf("err = %v, want ErrBranchExists", err)
		}
		if got := r.repo.Git("rev-parse", branch); got != r.base.String() {
			t.Errorf("%s moved to %s", branch, got)
		}
	})
}

func TestPush_Failures(t *testing.T) {
	for name, tc := range map[string]struct {
		hook, script string
		want         error
	}{
		"a rule refuses it":             {"pre-receive", "echo 'error: Not allowed to push to protected branch' >&2; exit 1", githost.ErrPushRejected},
		"a rule for the branch does":    {"update", "echo no such names here >&2; exit 1", githost.ErrPushRejected},
		"a long refusal":                {"pre-receive", "i=0; while [ $i -lt 3000 ]; do echo 'a rule that takes many words to state'; i=$((i+1)); done >&2; exit 1", githost.ErrPushRejected},
		"the rules couldn't be checked": {"pre-receive", "echo 'error: Internal Server Connection Error' >&2; exit 1", githost.ErrBranchNotMade},
		"the hook was killed":           {"pre-receive", "exit 137", githost.ErrBranchNotMade},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.repo.Hook(tc.hook, tc.script)
			if _, err := r.push(branch); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}
	t.Run("git can't hold the branch", func(t *testing.T) {
		r := newRig(t)
		r.repo.Git("branch", "kaddie") // beside kaddie/x
		if _, err := r.push(branch); !errors.Is(err, githost.ErrBranchNotMade) {
			t.Errorf("err = %v, want ErrBranchNotMade", err)
		}
	})
	t.Run("an object is missing", func(t *testing.T) {
		r := newRig(t)
		r.objects = r.objects[1:]
		if _, err := r.push(branch); !errors.Is(err, githost.ErrBranchNotMade) {
			t.Errorf("err = %v, want ErrBranchNotMade", err)
		}
	})
	t.Run("the answer is lost", func(t *testing.T) {
		r := newRig(t)
		r.host.Intercept = func(_ http.ResponseWriter, q *http.Request) bool { return q.Method == http.MethodPost }
		head, err := r.push(branch)
		if err == nil || errors.Is(err, githost.ErrPushRejected) || errors.Is(err, githost.ErrBranchExists) || head.IsZero() {
			t.Errorf("Push = %s, %v, want the commit and an error that leaves the outcome open", head, err)
		}
	})
	t.Run("wrong credential", func(t *testing.T) {
		r := newRig(t)
		r.remote.Credential = credential(t, "wrong")
		if _, err := r.push(branch); !errors.Is(err, gitrepo.ErrUnauthorized) {
			t.Errorf("err = %v, want ErrUnauthorized", err)
		}
	})
	t.Run("not one new commit on a valid branch", func(t *testing.T) {
		r := newRig(t)
		sent := len(r.host.Requests())
		for _, name := range []string{"", "a b", "a..b", "x\n"} {
			if _, err := r.push(name); err == nil {
				t.Errorf("branch %q was pushed", name)
			}
		}
		for _, parents := range [][]plumbing.Hash{nil, {r.base, r.base}} {
			r.commit.ParentHashes = parents
			if _, err := r.push(branch); err == nil {
				t.Errorf("a commit with %d parents was pushed", len(parents))
			}
		}
		if n := len(r.host.Requests()) - sent; n != 0 {
			t.Errorf("%d requests were sent", n)
		}
	})
}
