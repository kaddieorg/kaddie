package gitrepo

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"
)

// maxNameBytes is Linux's NAME_MAX.
const maxNameBytes = 255

// Checkout writes the tree to dir, which it makes; dir's parent must exist.
// Files keep their raw content and executable bit, a symlink is written
// whatever it points to and never followed, and a submodule is an empty
// directory.
//
// Nothing is written when the files are over maxBytes together, or when there
// are more than maxFiles files or more than maxFiles directories
// (ErrTooLarge), or when a name is unsafe to write (ErrMalformedTree). After
// any other failure dir may hold a part of the tree.
func (t *Tree) Checkout(dir string, maxBytes int64, maxFiles int) error {
	if err := t.CheckSize(maxBytes, maxFiles); err != nil {
		return err
	}
	if err := os.Mkdir(dir, 0o755); err != nil { //nolint:gosec // G301: a checkout has git's ordinary modes.
		return err
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return err
	}
	return errors.Join(t.write(root, "", t.root), root.Close())
}

// CheckSize fails as Checkout does for a tree over the limits or with a name
// that is unsafe to write.
func (t *Tree) CheckSize(maxBytes int64, maxFiles int) error {
	budget := checkoutBudget{tree: t, bytes: maxBytes, files: maxFiles, dirs: maxFiles}
	return budget.spend("", t.root)
}

// checkoutBudget is what a checkout may still take. Directories count too,
// because a small pack can hold one directory nested in others many times.
type checkoutBudget struct {
	tree        *Tree
	bytes       int64
	files, dirs int
}

func (b *checkoutBudget) spend(path string, dir plumbing.Hash) error {
	entries, err := b.tree.entries(path, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		if e.Name == "." || e.Name == ".." || strings.EqualFold(e.Name, ".git") || strings.ContainsAny(e.Name, `/\`) {
			return fmt.Errorf("%w: directory %q has an entry named %q", ErrMalformedTree, path, e.Name)
		}
		child := join(path, e.Name)
		if len(child) > maxPathBytes || len(e.Name) > maxNameBytes {
			return fmt.Errorf("the length of a path in the tree is %w", ErrTooLarge)
		}
		if e.Mode == filemode.Dir {
			if b.dirs--; b.dirs < 0 {
				return fmt.Errorf("the tree's directory count is %w", ErrTooLarge)
			}
			if err := b.spend(child, e.Hash); err != nil {
				return err
			}
			continue
		}
		if b.files--; b.files < 0 {
			return fmt.Errorf("the tree's file count is %w", ErrTooLarge)
		}
		if e.Mode == filemode.Submodule {
			continue
		}
		size, err := b.tree.objects.EncodedObjectSize(e.Hash)
		if err != nil {
			return fmt.Errorf("file %q: %w", child, err)
		}
		if e.Mode == filemode.Symlink && size >= maxPathBytes {
			return fmt.Errorf("the target of symlink %q is %w of %d bytes", child, ErrTooLarge, maxPathBytes-1)
		}
		if b.bytes -= size; b.bytes < 0 {
			return fmt.Errorf("the tree's size is %w", ErrTooLarge)
		}
	}
	return nil
}

// write writes the entries of the directory at path into root, which is that
// directory. Each name is one path element, so nothing resolves a symlink
// written before.
func (t *Tree) write(root *os.Root, path string, dir plumbing.Hash) error {
	entries, err := t.entries(path, dir)
	if err != nil {
		return err
	}
	for _, e := range entries {
		child := join(path, e.Name)
		switch e.Mode {
		case filemode.Dir:
			if err = root.Mkdir(e.Name, 0o755); err == nil {
				if err := t.writeDir(root, child, e); err != nil {
					return err
				}
			}
		case filemode.Submodule:
			err = root.Mkdir(e.Name, 0o755)
		case filemode.Symlink:
			err = t.writeSymlink(root, e)
		default:
			err = t.writeFile(root, e)
		}
		if errors.Is(err, fs.ErrExist) {
			return fmt.Errorf("%w: %q is there twice", ErrMalformedTree, child)
		}
		if err != nil {
			return fmt.Errorf("check out %q: %w", child, err)
		}
	}
	return nil
}

func (t *Tree) writeDir(parent *os.Root, path string, e object.TreeEntry) error {
	root, err := parent.OpenRoot(e.Name)
	if err != nil {
		return err
	}
	return errors.Join(t.write(root, path, e.Hash), root.Close())
}

func (t *Tree) writeSymlink(root *os.Root, e object.TreeEntry) error {
	target, err := t.blob(e.Hash)
	if err != nil {
		return err
	}
	if len(target) == 0 || bytes.IndexByte(target, 0) >= 0 {
		return fmt.Errorf("%w: a symlink's target is empty or holds a NUL byte", ErrMalformedTree)
	}
	return root.Symlink(string(target), e.Name)
}

func (t *Tree) writeFile(root *os.Root, e object.TreeEntry) error {
	content, err := t.blob(e.Hash)
	if err != nil {
		return err
	}
	perm := fs.FileMode(0o644)
	if e.Mode == filemode.Executable {
		perm = 0o755
	}
	f, err := root.OpenFile(e.Name, os.O_CREATE|os.O_EXCL|os.O_WRONLY, perm)
	if err != nil {
		return err
	}
	_, err = f.Write(content)
	return errors.Join(err, f.Close())
}

func (t *Tree) entries(path string, dir plumbing.Hash) ([]object.TreeEntry, error) {
	tree, err := object.GetTree(t.objects, dir)
	if err != nil {
		return nil, fmt.Errorf("directory %q: %w", path, err)
	}
	return tree.Entries, nil
}

func (t *Tree) blob(hash plumbing.Hash) ([]byte, error) {
	blob, err := object.GetBlob(t.objects, hash)
	if err != nil {
		return nil, err
	}
	r, err := blob.Reader()
	if err != nil {
		return nil, err
	}
	b, err := io.ReadAll(r)
	return b, errors.Join(err, r.Close())
}

func join(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}
