package gitbase_test

import (
	"context"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitproposal/gitbase"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	mockhost "github.com/kaddieorg/kaddie/test/mocks/githost"
)

func create(path, content string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationCreate, Content: &content}
}

func edit(path, from, to string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationEdit, OldText: &from, NewText: &to}
}

func remove(path string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationDelete}
}

var headTreeCases = []struct {
	name  string
	edits []v1alpha1.GitEdit
}{
	{"no change", nil},
	{"create in a new nested directory", []v1alpha1.GitEdit{create("new/deep/er/f.yaml", "a: 1\n")}},
	{"create two files in one new directory", []v1alpha1.GitEdit{create("new/b", "b"), create("new/a", "a")}},
	{"edit", []v1alpha1.GitEdit{edit("apps/web/values.yaml", "replicas: 1", "replicas: 2")}},
	{"edit an executable file", []v1alpha1.GitEdit{edit("run.sh", "echo", "exit")}},
	{"delete one of several", []v1alpha1.GitEdit{remove("apps/web/Chart.yaml")}},
	{"delete the last file of a directory", []v1alpha1.GitEdit{remove("apps/api/values.yaml")}},
	{"delete the last file of nested directories", []v1alpha1.GitEdit{remove("only/one/file")}},
	{"replace the last file of a directory", []v1alpha1.GitEdit{remove("only/one/file"), create("only/one/other", "x")}},
	{"delete a symlink", []v1alpha1.GitEdit{remove("link")}},
	{"sibling directories", []v1alpha1.GitEdit{
		edit("apps/web/values.yaml", "1", "3"), create("apps/db/values.yaml", "replicas: 1\n"), remove("apps/api/values.yaml"),
	}},
	{"names around a directory's", []v1alpha1.GitEdit{create("a/new", "x"), create("a-b", "x"), create("a0", "x"), create("b.txt", "x"), create("b/f", "x"), create("b0", "x")}},
	{"a directory where a file was", []v1alpha1.GitEdit{create("a.txt/f", "x"), remove("a.txt")}},
	{"a name that isn't ASCII", []v1alpha1.GitEdit{create("é/ü.yaml", "x: 1\n"), create("z", "x")}},
	{"every file", []v1alpha1.GitEdit{
		remove("a.txt"), remove("a/f"), remove("apps/api/values.yaml"), remove("apps/web/Chart.yaml"), remove("apps/web/values.yaml"),
		remove("link"), remove("only/one/file"), remove("run.sh"), remove("sub"),
	}},
}

// baseRepository is a repository with a commit that the cases change.
func baseRepository(t *testing.T, h *mockhost.Host) (mockhost.Repo, plumbing.Hash) {
	t.Helper()
	r := h.Repo(t, "app.git")
	r.Commit("a.txt", "a", "a/f", "f", "apps/api/values.yaml", "replicas: 1\n", "apps/web/Chart.yaml", "name: web\n",
		"apps/web/values.yaml", "replicas: 1\n", "only/one/file", "x", "run.sh", "echo\n")
	if err := os.Chmod(filepath.Join(r.Dir, "run.sh"), 0o755); err != nil {
		t.Fatal(err)
	}
	r.Git("update-index", "--chmod=+x", "run.sh")
	r.AddLinks()
	return r, r.Commit()
}

func headTree(t *testing.T, dir string, base plumbing.Hash, edits []v1alpha1.GitEdit) ([]gitproposal.Change, plumbing.Hash, []plumbing.EncodedObject) {
	t.Helper()
	tree, err := gitrepo.Open(dir, base)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := gitproposal.Apply(edits, gitbase.Of(tree))
	if err != nil {
		t.Fatal(err)
	}
	head, objects, err := gitbase.HeadTree(tree, changes)
	if err != nil {
		t.Fatal(err)
	}
	return changes, head, objects
}

func TestHeadTree_IsTheTreeGitMakes(t *testing.T) {
	for _, tc := range headTreeCases {
		t.Run(tc.name, func(t *testing.T) {
			r, base := baseRepository(t, mockhost.New(t))
			r.Git("repack", "-adq") // Tree reads a pack, as Fetch writes it.
			changes, got, _ := headTree(t, filepath.Join(r.Dir, ".git"), base, tc.edits)

			for _, c := range changes {
				if c.Operation == v1alpha1.EditOperationDelete {
					r.Git("rm", "-q", "-f", "--cached", "--", c.Path)
					if err := os.RemoveAll(filepath.Join(r.Dir, filepath.FromSlash(c.Path))); err != nil {
						t.Fatal(err)
					}
				}
			}
			for _, c := range changes {
				if c.Operation != v1alpha1.EditOperationDelete {
					r.Commit(c.Path, c.After)
				}
			}
			if want := r.Git("write-tree"); got.String() != want {
				t.Errorf("tree = %s, git makes %s\n%s", got, want, r.Git("ls-tree", "-r", want))
			}
		})
	}
}

// The host refuses a push that lacks an object.
func TestHeadTree_ReturnsEveryObjectAPushNeeds(t *testing.T) {
	h := mockhost.New(t)
	r, base := baseRepository(t, h)
	u, err := url.Parse(h.URL + "/app.git")
	if err != nil {
		t.Fatal(err)
	}
	secrets := t.TempDir()
	if err := os.WriteFile(filepath.Join(secrets, "host"), []byte(mockhost.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	cred, err := gitrepo.NewCredentials(secrets, "kaddie-git-credentials").For("host")
	if err != nil {
		t.Fatal(err)
	}
	remote := gitrepo.Remote{URL: u, HTTP: h.Client(), Credential: cred}
	dir := filepath.Join(t.TempDir(), "tree")
	if err := remote.Fetch(context.Background(), base, dir, 1<<20); err != nil {
		t.Fatal(err)
	}
	who := object.Signature{Name: "kaddie", Email: "kaddie@example.com", When: time.Unix(1_800_000_000, 0).UTC()}
	for i, tc := range headTreeCases {
		t.Run(tc.name, func(t *testing.T) {
			changes, tree, objects := headTree(t, dir, base, tc.edits)
			branch := "kaddie/" + string(rune('a'+i))
			commit := &object.Commit{Author: who, Committer: who, Message: tc.name, TreeHash: tree, ParentHashes: []plumbing.Hash{base}}
			if _, err := githost.Push(context.Background(), remote, branch, commit, objects, githost.HookDeclined); err != nil {
				t.Fatal(err)
			}
			r.Git("rev-list", "--objects", branch)
			for _, c := range changes {
				if c.Operation == v1alpha1.EditOperationDelete {
					continue
				}
				if got := r.Git("show", branch+":"+c.Path); got != strings.TrimSpace(c.After) {
					t.Errorf("%s = %q, want %q", c.Path, got, c.After)
				}
			}
		})
	}
}
