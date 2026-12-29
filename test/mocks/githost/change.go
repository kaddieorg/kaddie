package githost

import (
	"sort"
	"testing"

	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

// AddFile returns the tree of commit base, fetched to dir, with a file added
// at its root, and the objects that base doesn't have.
func AddFile(t *testing.T, dir string, base plumbing.Hash, name, content string) (tree plumbing.Hash, objects []plumbing.EncodedObject) {
	t.Helper()
	commit, err := object.GetCommit(filesystem.NewStorage(osfs.New(dir), cache.NewObjectLRUDefault()), base)
	if err != nil {
		t.Fatal(err)
	}
	root, err := commit.Tree()
	if err != nil {
		t.Fatal(err)
	}
	blob := &plumbing.MemoryObject{}
	blob.SetType(plumbing.BlobObject)
	if _, err := blob.Write([]byte(content)); err != nil {
		t.Fatal(err)
	}
	changed := object.Tree{Entries: append(root.Entries, object.TreeEntry{Name: name, Mode: filemode.Regular, Hash: blob.Hash()})}
	sort.Sort(object.TreeEntrySorter(changed.Entries))
	encoded := &plumbing.MemoryObject{}
	if err := changed.Encode(encoded); err != nil {
		t.Fatal(err)
	}
	return encoded.Hash(), []plumbing.EncodedObject{blob, encoded}
}
