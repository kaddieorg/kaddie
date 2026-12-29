package gitrepo

import (
	"fmt"
	"strings"

	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"
)

const (
	objectCacheBytes = 8 << 20
	// maxPathBytes is Linux's PATH_MAX. A deeper tree can't be checked out.
	maxPathBytes = 4096
)

// Tree reads the files of one fetched commit. It holds no open file, and
// serves one goroutine at a time.
type Tree struct {
	objects *filesystem.Storage
	root    plumbing.Hash
}

type Kind string

const (
	KindFile      Kind = "file"
	KindSymlink   Kind = "symlink"
	KindSubmodule Kind = "submodule"
)

// Entry is one path of a commit. Size is set for files only.
type Entry struct {
	Path string
	Kind Kind
	Size int64
}

// Open reads commit sha from a directory Fetch wrote.
func Open(dir string, sha plumbing.Hash) (*Tree, error) {
	objects := filesystem.NewStorage(osfs.New(dir), cache.NewObjectLRU(objectCacheBytes))
	commit, err := object.GetCommit(objects, sha)
	if err != nil {
		return nil, fmt.Errorf("commit %s: %w", sha, err)
	}
	if _, err := object.GetTree(objects, commit.TreeHash); err != nil {
		return nil, fmt.Errorf("tree of commit %s: %w", sha, err)
	}
	return &Tree{objects: objects, root: commit.TreeHash}, nil
}

// Hash is the git tree's own hash.
func (t *Tree) Hash() plumbing.Hash { return t.root }

// List visits the files, symlinks and submodules at and below the path under,
// in git's order; "" is the root. Symlinks and submodules are not followed.
// It stops after max entries or when visit returns false. truncated says that
// something was left out.
func (t *Tree) List(under string, max int, visit func(Entry) bool) (truncated bool, err error) {
	start, err := t.find(under)
	if err != nil {
		return false, err
	}
	l := lister{tree: t, left: max, visit: visit, empty: map[plumbing.Hash]bool{}}
	_, err = l.walk(under, start)
	return l.truncated, err
}

type lister struct {
	tree      *Tree
	left      int
	visit     func(Entry) bool
	stopped   bool
	truncated bool
	// empty holds the directories with nothing to list below them, so that
	// a few of them nested in each other many times take no time.
	empty map[plumbing.Hash]bool
}

// walk visits e, found at path, and says whether it holds anything to list.
func (l *lister) walk(path string, e object.TreeEntry) (found bool, err error) {
	if len(path) > maxPathBytes {
		l.stopped, l.truncated = true, true
		return true, nil
	}
	if e.Mode == filemode.Dir {
		if l.empty[e.Hash] {
			return false, nil
		}
		dir, err := object.GetTree(l.tree.objects, e.Hash)
		if err != nil {
			return false, fmt.Errorf("directory %q: %w", path, err)
		}
		if path != "" {
			path += "/"
		}
		for _, child := range dir.Entries {
			childFound, err := l.walk(path+child.Name, child)
			found = found || childFound
			if err != nil || l.stopped {
				return found, err
			}
		}
		if !found {
			l.empty[e.Hash] = true
		}
		return found, nil
	}
	if l.left <= 0 {
		l.stopped, l.truncated = true, true
		return true, nil
	}
	entry := Entry{Path: path, Kind: kindOf(e.Mode)}
	if entry.Kind == KindFile {
		if entry.Size, err = l.tree.objects.EncodedObjectSize(e.Hash); err != nil {
			return true, fmt.Errorf("file %q: %w", path, err)
		}
	}
	l.left--
	if !l.visit(entry) {
		l.stopped, l.truncated = true, true
	}
	return true, nil
}

func kindOf(m filemode.FileMode) Kind {
	switch m {
	case filemode.Symlink:
		return KindSymlink
	case filemode.Submodule:
		return KindSubmodule
	default:
		return KindFile
	}
}

// ReadText returns the content of the text file at path. It refuses a file
// over max bytes, one that is encrypted and one that isn't text, and then
// returns none of its content.
func (t *Tree) ReadText(path string, max int64) ([]byte, error) {
	e, err := t.find(path)
	if err != nil {
		return nil, err
	}
	if e.Mode == filemode.Dir || kindOf(e.Mode) != KindFile {
		return nil, ErrNotAFile
	}
	size, err := t.objects.EncodedObjectSize(e.Hash)
	if err != nil {
		return nil, fmt.Errorf("file %q: %w", path, err)
	}
	if size > max {
		return nil, fmt.Errorf("the file has %d bytes, %w of %d", size, ErrTooLarge, max)
	}
	b, err := t.blob(e.Hash)
	if err != nil {
		return nil, fmt.Errorf("file %q: %w", path, err)
	}
	if encrypted(b) {
		return nil, ErrEncrypted
	}
	if !isText(b) {
		return nil, ErrBinary
	}
	return b, nil
}

// Directory returns the entries of the directory at path; "" is the root.
func (t *Tree) Directory(path string) ([]object.TreeEntry, error) {
	e, err := t.find(path)
	if err != nil {
		return nil, err
	}
	return t.entries(path, e.Hash)
}

// find returns the entry at path; "" is the root directory.
func (t *Tree) find(path string) (object.TreeEntry, error) {
	e := object.TreeEntry{Mode: filemode.Dir, Hash: t.root}
	if path == "" {
		return e, nil
	}
	for name := range strings.SplitSeq(path, "/") {
		if e.Mode != filemode.Dir {
			return object.TreeEntry{}, ErrPathNotFound
		}
		dir, err := object.GetTree(t.objects, e.Hash)
		if err != nil {
			return object.TreeEntry{}, fmt.Errorf("path %q: %w", path, err)
		}
		found := false
		for _, child := range dir.Entries {
			if child.Name == name {
				e, found = child, true
				break
			}
		}
		if !found {
			return object.TreeEntry{}, ErrPathNotFound
		}
	}
	return e, nil
}
