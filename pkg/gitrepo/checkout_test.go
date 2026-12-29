package gitrepo_test

import (
	"bytes"
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"path/filepath"
	"runtime"
	"slices"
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

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

// store makes trees that git itself refuses to make.
type store struct {
	t       *testing.T
	objects *memory.Storage
}

func newStore(t *testing.T) store { return store{t, memory.NewStorage()} }

func (s store) save(encode func(plumbing.EncodedObject) error) plumbing.Hash {
	s.t.Helper()
	o := s.objects.NewEncodedObject()
	if err := encode(o); err != nil {
		s.t.Fatal(err)
	}
	h, err := s.objects.SetEncodedObject(o)
	if err != nil {
		s.t.Fatal(err)
	}
	return h
}

func (s store) blob(name string, mode filemode.FileMode, content string) object.TreeEntry {
	s.t.Helper()
	return object.TreeEntry{Name: name, Mode: mode, Hash: s.save(func(o plumbing.EncodedObject) error {
		o.SetType(plumbing.BlobObject)
		w, err := o.Writer()
		if err != nil {
			return err
		}
		_, err = w.Write([]byte(content))
		return errors.Join(err, w.Close())
	})}
}

// tree keeps the entries in the order given, which must be git's.
func (s store) tree(name string, entries ...object.TreeEntry) object.TreeEntry {
	s.t.Helper()
	return object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: s.save((&object.Tree{Entries: entries}).Encode)}
}

// open opens a commit of the entries from a pack, which is what Fetch writes.
func (s store) open(entries ...object.TreeEntry) *gitrepo.Tree {
	s.t.Helper()
	commit := s.save((&object.Commit{TreeHash: s.tree("", entries...).Hash}).Encode)
	var pack bytes.Buffer
	if _, err := packfile.NewEncoder(&pack, s.objects, false).Encode(slices.Collect(maps.Keys(s.objects.Objects)), 0); err != nil {
		s.t.Fatal(err)
	}
	dir := s.t.TempDir()
	if err := packfile.UpdateObjectStorage(filesystem.NewStorage(osfs.New(dir), cache.NewObjectLRUDefault()), &pack); err != nil {
		s.t.Fatal(err)
	}
	tree, err := gitrepo.Open(dir, commit)
	if err != nil {
		s.t.Fatal(err)
	}
	return tree
}

func submodule(name string) object.TreeEntry {
	return object.TreeEntry{Name: name, Mode: filemode.Submodule, Hash: plumbing.NewHash(strings.Repeat("1", 40))}
}

// checkout is what a checkout wrote: a line per path, with a file's
// permissions where the system has them.
func checkout(t *testing.T, dir string) []string {
	t.Helper()
	var got []string
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || p == dir {
			return err
		}
		rel, _ := filepath.Rel(dir, p)
		line := filepath.ToSlash(rel)
		switch {
		case d.IsDir():
			line += "/"
		case d.Type() == fs.ModeSymlink:
			target, err := os.Readlink(p)
			if err != nil {
				return err
			}
			line += " -> " + target
		default:
			b, err := os.ReadFile(p)
			if err != nil {
				return err
			}
			info, err := d.Info()
			if err != nil {
				return err
			}
			line += fmt.Sprintf(" %q", b)
			if runtime.GOOS != "windows" && info.Mode().Perm()&0o100 != 0 {
				line += " executable"
			}
		}
		got = append(got, line)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func needSymlinks(t *testing.T) {
	t.Helper()
	if err := os.Symlink("target", filepath.Join(t.TempDir(), "link")); err != nil {
		if runtime.GOOS != "windows" {
			t.Fatal(err)
		}
		t.Skipf("this user can't make symlinks: %v", err)
	}
}

func TestCheckout_WritesEveryFileAsItIs(t *testing.T) {
	const gitCrypt = "\x00GITCRYPT\x00\x01"
	s := newStore(t)
	tree := s.open(
		s.blob("a.txt", filemode.Regular, "one\r\n"),
		s.blob("bin", filemode.Regular, "\x89PNG\x00\xff"),
		s.tree("dir", s.tree("deep", s.blob("empty", filemode.Regular, "")), s.blob("sops.yaml", filemode.Regular, "sops: {}\n")),
		s.blob("run.sh", filemode.Executable, "#!/bin/sh\n"),
		s.blob("secret", filemode.Regular, gitCrypt),
		submodule("sub"),
	)
	executable := " executable"
	if runtime.GOOS == "windows" {
		executable = ""
	}
	want := []string{
		`a.txt "one\r\n"`, `bin "\x89PNG\x00\xff"`, "dir/", "dir/deep/", `dir/deep/empty ""`, `dir/sops.yaml "sops: {}\n"`,
		`run.sh "#!/bin/sh\n"` + executable, fmt.Sprintf("secret %q", gitCrypt), "sub/",
	}
	size := int64(len("one\r\n" + "\x89PNG\x00\xff" + "sops: {}\n" + "#!/bin/sh\n" + gitCrypt))
	const files = 7

	dir := filepath.Join(t.TempDir(), "base")
	if err := tree.Checkout(dir, size, files); err != nil {
		t.Fatal(err)
	}
	if got := checkout(t, dir); !slices.Equal(got, want) {
		t.Errorf("wrote %q\nwant  %q", got, want)
	}

	if err := tree.Checkout(dir, size, files); !errors.Is(err, fs.ErrExist) || errors.Is(err, gitrepo.ErrMalformedTree) {
		t.Errorf("a checkout to a directory that exists: %v, want fs.ErrExist", err)
	}
	for _, limits := range []struct {
		bytes int64
		files int
	}{{size - 1, files}, {size, files - 1}} {
		refused(t, tree, limits.bytes, limits.files, gitrepo.ErrTooLarge)
	}
}

// refused fails unless a checkout fails with want before it writes anything.
func refused(t *testing.T, tree *gitrepo.Tree, maxBytes int64, maxFiles int, want error) {
	t.Helper()
	dir := filepath.Join(t.TempDir(), "base")
	if err := tree.Checkout(dir, maxBytes, maxFiles); !errors.Is(err, want) {
		t.Errorf("err = %v, want %v", err, want)
	}
	if _, err := os.Lstat(dir); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("the refused checkout wrote something: %v", err)
	}
}

func TestCheckout_RefusesUnsafeNames(t *testing.T) {
	for _, name := range []string{".", "..", ".git", ".GIT", "../a", "a/b", `a\b`, "/a"} {
		t.Run(name, func(t *testing.T) {
			s := newStore(t)
			refused(t, s.open(s.tree("dir", s.blob(name, filemode.Regular, "x"))), mib, 10, gitrepo.ErrMalformedTree)
			refused(t, s.open(s.tree("dir", s.tree(name, s.blob("x", filemode.Regular, "x")))), mib, 10, gitrepo.ErrMalformedTree)
		})
	}
	s := newStore(t)
	refused(t, s.open(s.blob(strings.Repeat("a", 256), filemode.Regular, "")), mib, 10, gitrepo.ErrTooLarge)
	deep := s.blob("f", filemode.Regular, "")
	for range 17 {
		deep = s.tree(strings.Repeat("a", 250), deep)
	}
	refused(t, s.open(deep), mib, 100, gitrepo.ErrTooLarge)
}

// Each tree holds the one below it twice, so 40 objects make 2^40 directories.
func TestCheckout_RefusesATreeOfRepeatedDirectories(t *testing.T) {
	s := newStore(t)
	dir := s.tree("")
	for range 40 {
		a, b := dir, dir
		a.Name, b.Name = "a", "b"
		dir = s.tree("", a, b)
	}
	dir.Name = "top"
	refused(t, s.open(dir), mib, 1000, gitrepo.ErrTooLarge)
}

func TestCheckout_NameThatIsThereTwice(t *testing.T) {
	s := newStore(t)
	tree := s.open(s.blob("a", filemode.Regular, "1"), s.blob("a", filemode.Regular, "2"))
	if err := tree.Checkout(filepath.Join(t.TempDir(), "base"), mib, 10); !errors.Is(err, gitrepo.ErrMalformedTree) {
		t.Errorf("err = %v, want ErrMalformedTree", err)
	}
}

func TestCheckout_NeverFollowsASymlink(t *testing.T) {
	needSymlinks(t)
	outside := t.TempDir()

	s := newStore(t)
	tree := s.open(
		s.blob("absolute", filemode.Symlink, outside),
		s.blob("dangling", filemode.Symlink, "nope/nope"),
		s.tree("dir", s.blob("up", filemode.Symlink, "../../../x")),
	)
	dir := filepath.Join(t.TempDir(), "base")
	if err := tree.Checkout(dir, mib, 10); err != nil {
		t.Fatal(err)
	}
	want := []string{"absolute -> " + outside, "dangling -> " + filepath.FromSlash("nope/nope"), "dir/", "dir/up -> " + filepath.FromSlash("../../../x")}
	if got := checkout(t, dir); !slices.Equal(got, want) {
		t.Errorf("wrote %q\nwant  %q", got, want)
	}

	// A second entry with the symlink's name would be written through it.
	for _, second := range []object.TreeEntry{
		s.tree("link", s.blob("planted", filemode.Regular, "x")),
		s.blob("link", filemode.Regular, "x"),
	} {
		target := outside
		if second.Mode != filemode.Dir {
			target = filepath.Join(outside, "planted")
		}
		tree := s.open(s.blob("link", filemode.Symlink, target), second)
		if err := tree.Checkout(filepath.Join(t.TempDir(), "base"), mib, 10); !errors.Is(err, gitrepo.ErrMalformedTree) {
			t.Errorf("err = %v, want ErrMalformedTree", err)
		}
	}
	if left, err := os.ReadDir(outside); err != nil || len(left) != 0 {
		t.Errorf("outside the checkout: %v, %v, want nothing", left, err)
	}
}

func TestCheckout_SymlinksThatCantBeWritten(t *testing.T) {
	for target, want := range map[string]error{
		"": gitrepo.ErrMalformedTree, "a\x00b": gitrepo.ErrMalformedTree, strings.Repeat("a", 4096): gitrepo.ErrTooLarge,
	} {
		s := newStore(t)
		tree := s.open(s.blob("link", filemode.Symlink, target))
		if err := tree.Checkout(filepath.Join(t.TempDir(), "base"), mib, 10); !errors.Is(err, want) {
			t.Errorf("a target of %d bytes: %v, want %v", len(target), err, want)
		}
	}
}
