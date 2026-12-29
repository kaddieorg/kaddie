package gitbase_test

import (
	"bytes"
	"errors"
	"strings"
	"testing"

	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/format/packfile"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"
	"github.com/go-git/go-git/v5/storage/memory"

	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitproposal/gitbase"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

type encoder interface {
	Encode(plumbing.EncodedObject) error
}

func TestBaseOfACommit(t *testing.T) {
	store := memory.NewStorage()
	save := func(o encoder) plumbing.Hash {
		t.Helper()
		e := store.NewEncodedObject()
		if err := o.Encode(e); err != nil {
			t.Fatal(err)
		}
		h, err := store.SetEncodedObject(e)
		if err != nil {
			t.Fatal(err)
		}
		return h
	}
	blob := func(name string, mode filemode.FileMode, content string) object.TreeEntry {
		t.Helper()
		e := store.NewEncodedObject()
		e.SetType(plumbing.BlobObject)
		w, err := e.Writer()
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write([]byte(content)); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		h, err := store.SetEncodedObject(e)
		if err != nil {
			t.Fatal(err)
		}
		return object.TreeEntry{Name: name, Mode: mode, Hash: h}
	}
	sub := save(&object.Tree{Entries: []object.TreeEntry{blob("a.yaml", filemode.Regular, "a: 1\r\n")}})
	root := save(&object.Tree{Entries: []object.TreeEntry{
		blob("bin", filemode.Regular, "\x00\xff"),
		{Name: "dir", Mode: filemode.Dir, Hash: sub},
		blob("large", filemode.Regular, strings.Repeat("a", gitproposal.MaxFileBytes+1)),
		blob("largest", filemode.Regular, strings.Repeat("a", gitproposal.MaxFileBytes)),
		blob("link", filemode.Symlink, "dir"),
		{Name: "module", Mode: filemode.Submodule, Hash: sub},
		blob("secret.yaml", filemode.Regular, "sops: {}\n"),
	}})
	commit := save(&object.Commit{TreeHash: root})

	// A fetched commit is a pack on disk.
	var hashes []plumbing.Hash
	for h := range store.Objects {
		hashes = append(hashes, h)
	}
	var pack bytes.Buffer
	if _, err := packfile.NewEncoder(&pack, store, false).Encode(hashes, 0); err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	if err := packfile.UpdateObjectStorage(filesystem.NewStorage(osfs.New(dir), cache.NewObjectLRUDefault()), &pack); err != nil {
		t.Fatal(err)
	}
	tree, err := gitrepo.Open(dir, commit)
	if err != nil {
		t.Fatal(err)
	}
	base := gitbase.Of(tree)

	for path, want := range map[string]gitproposal.Kind{
		"dir":         gitproposal.Directory,
		"dir/a.yaml":  gitproposal.File,
		"dir/b.yaml":  gitproposal.Missing,
		"bin/x":       gitproposal.Missing,
		"link":        gitproposal.Irregular,
		"link/a.yaml": gitproposal.Missing,
		"module":      gitproposal.Irregular,
		"secret.yaml": gitproposal.File,
	} {
		if got, err := base.Kind(path); got != want || err != nil {
			t.Errorf("Kind(%q) = %v, %v, want %v", path, got, err, want)
		}
	}
	for path, want := range map[string]error{
		"dir/a.yaml": nil, "largest": nil,
		"bin": gitproposal.ErrBinary, "large": gitproposal.ErrTooLarge, "secret.yaml": gitproposal.ErrEncrypted,
	} {
		if _, err := base.Read(path); !errors.Is(err, want) {
			t.Errorf("Read(%q): err = %v, want %v", path, err, want)
		}
	}
	if got, _ := base.Read("dir/a.yaml"); got != "a: 1\r\n" {
		t.Errorf("content = %q", got)
	}
}
