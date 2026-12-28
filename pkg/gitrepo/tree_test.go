package gitrepo_test

import (
	"context"
	"errors"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

// fetched is commit sha of h's repository app.git, fetched and opened.
func fetched(t *testing.T, h *gitHost, sha plumbing.Hash) *gitrepo.Tree {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "tree")
	if err := h.remote(t, "app.git", 4*mib).Fetch(context.Background(), sha, dir, 4*mib); err != nil {
		t.Fatal(err)
	}
	tree, err := gitrepo.Open(dir, sha)
	if err != nil {
		t.Fatal(err)
	}
	return tree
}

// special adds a symlink to dir, and a submodule, to r's index.
func special(r repo) {
	target := filepath.Join(r.t.TempDir(), "target")
	writeFile(r.t, target, "dir")
	link := r.git("hash-object", "-w", filepath.ToSlash(target))
	r.git("update-index", "--add", "--cacheinfo", "120000,"+link+",link")
	r.git("update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",sub")
}

func TestTree_List(t *testing.T) {
	h := newHost(t)
	r := h.repo(t, "app.git")
	special(r)
	tree := fetched(t, h, r.commit("a.txt", "one", "dir/b.txt", "", "dir/deep/c.txt", "three", "dir2/d.txt", "four"))

	for _, tc := range []struct {
		name      string
		under     string
		max       int
		stopAt    string
		want      []gitrepo.Entry
		truncated bool
	}{
		{name: "everything", max: 6, want: []gitrepo.Entry{
			{Path: "a.txt", Kind: gitrepo.KindFile, Size: 3},
			{Path: "dir/b.txt", Kind: gitrepo.KindFile},
			{Path: "dir/deep/c.txt", Kind: gitrepo.KindFile, Size: 5},
			{Path: "dir2/d.txt", Kind: gitrepo.KindFile, Size: 4},
			{Path: "link", Kind: gitrepo.KindSymlink},
			{Path: "sub", Kind: gitrepo.KindSubmodule},
		}},
		{name: "one directory", under: "dir", max: 10, want: []gitrepo.Entry{
			{Path: "dir/b.txt", Kind: gitrepo.KindFile},
			{Path: "dir/deep/c.txt", Kind: gitrepo.KindFile, Size: 5},
		}},
		{name: "one file", under: "dir/deep/c.txt", max: 10, want: []gitrepo.Entry{
			{Path: "dir/deep/c.txt", Kind: gitrepo.KindFile, Size: 5},
		}},
		{name: "a symlink is itself", under: "link", max: 10, want: []gitrepo.Entry{{Path: "link", Kind: gitrepo.KindSymlink}}},
		{name: "max", max: 1, want: []gitrepo.Entry{{Path: "a.txt", Kind: gitrepo.KindFile, Size: 3}}, truncated: true},
		{name: "the visitor stops", max: 10, stopAt: "a.txt", want: []gitrepo.Entry{{Path: "a.txt", Kind: gitrepo.KindFile, Size: 3}}, truncated: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var got []gitrepo.Entry
			truncated, err := tree.List(tc.under, tc.max, func(e gitrepo.Entry) bool {
				got = append(got, e)
				return e.Path != tc.stopAt
			})
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(got, tc.want) || truncated != tc.truncated {
				t.Errorf("got %v, truncated %v\nwant %v, truncated %v", got, truncated, tc.want, tc.truncated)
			}
		})
	}

	for _, under := range []string{"nope", "dir/nope", "link/b.txt", "sub/x", "a.txt/x", "../a.txt", "/a.txt", "dir/"} {
		if _, err := tree.List(under, 10, func(gitrepo.Entry) bool { return true }); !errors.Is(err, gitrepo.ErrPathNotFound) {
			t.Errorf("List(%q): err = %v, want ErrPathNotFound", under, err)
		}
	}
}

func TestTree_ReadText(t *testing.T) {
	const gitCrypt = "\x00GITCRYPT\x00"
	refused := func(want error, contents ...string) map[string]error {
		m := map[string]error{}
		for _, c := range contents {
			m[c] = want
		}
		return m
	}
	cases := refused(gitrepo.ErrEncrypted,
		gitCrypt+"\x01\x02\x03",
		"password: ENC[AES256_GCM,data:x]\nsops:\n    mac: x\n",
		"a: 1\n---\nb: 2\n\"sops\":\n  mac: x\n",
		"\uFEFFa: 1\nsops: {}\n",
		"{\n\t\"password\": \"ENC[x]\",\n\t\"sops\": {\n\t\t\"mac\": \"x\"\n\t}\n}",
		"{\n\t\"password\": \"ENC[x]\",\n\t\"sops\": {\n",
		"a: {{ .Values.a }}\nsops:\n    mac: x\n",
		"PASSWORD=ENC[x]\nsops_version=3.9.0\nsops_mac=x\n",
		"[db]\npassword = ENC[x]\n\n[sops]\nmac = x\n",
	)
	for c, err := range refused(gitrepo.ErrBinary, "\x89PNG\x00\x01", "caf\xe9") {
		cases[c] = err
	}
	for _, c := range []string{
		"", "plain text\n", "tool: sops\n", "tools:\n  sops: 3.9.0\n", "# sops: see the docs\na: 1\n",
		`{"tools": {"sops": "3.9.0"}}`, "- sops: x\n", "naïve ✓\n", strings.Repeat("x", 100),
	} {
		cases[c] = nil
	}

	h := newHost(t)
	r := h.repo(t, "app.git")
	special(r)
	var files, contents []string
	for c := range cases {
		files = append(files, "f/"+string(rune('a'+len(contents))), c)
		contents = append(contents, c)
	}
	files = append(files, "big.yaml", strings.Repeat("x", 101))
	tree := fetched(t, h, r.commit(files...))

	for i, content := range contents {
		got, err := tree.ReadText(files[2*i], 100)
		want := content
		if cases[content] != nil {
			want = ""
		}
		if !errors.Is(err, cases[content]) || string(got) != want {
			t.Errorf("reading %q = %q, %v, want error %v", content, got, err, cases[content])
		}
	}
	for path, want := range map[string]error{
		"big.yaml": gitrepo.ErrTooLarge,
		"":         gitrepo.ErrNotAFile,
		"f":        gitrepo.ErrNotAFile,
		"link":     gitrepo.ErrNotAFile,
		"sub":      gitrepo.ErrNotAFile,
		"link/a":   gitrepo.ErrPathNotFound,
		"nope":     gitrepo.ErrPathNotFound,
	} {
		if got, err := tree.ReadText(path, 100); !errors.Is(err, want) || got != nil {
			t.Errorf("reading path %q = %q, %v, want error %v", path, got, err, want)
		}
	}
}
