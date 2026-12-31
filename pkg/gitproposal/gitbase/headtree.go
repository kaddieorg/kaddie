package gitbase

import (
	"fmt"
	"maps"
	"slices"
	"sort"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/filemode"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

// HeadTree returns the git tree of the base tree with changes applied, and
// the new blobs and trees: every object of it that the base lacks. changes
// are what gitproposal.Apply made from the same tree.
func HeadTree(tree *gitrepo.Tree, changes []gitproposal.Change) (plumbing.Hash, []plumbing.EncodedObject, error) {
	var root edited
	for _, c := range changes {
		root.add(strings.Split(c.Path, "/"), c)
	}
	h := headTree{base: tree}
	entries, err := tree.Directory("")
	if err != nil {
		return plumbing.ZeroHash, nil, err
	}
	hash, err := h.directory("", entries, root.below)
	if err != nil {
		return plumbing.ZeroHash, nil, err
	}
	return hash, h.objects, nil
}

// edited is a path that is changed, has changes below it, or both: a file can
// be deleted where a directory takes its place.
type edited struct {
	change *gitproposal.Change
	below  map[string]*edited
}

func (e *edited) add(path []string, c gitproposal.Change) {
	if len(path) == 0 {
		e.change = &c
		return
	}
	if e.below == nil {
		e.below = map[string]*edited{}
	}
	if e.below[path[0]] == nil {
		e.below[path[0]] = &edited{}
	}
	e.below[path[0]].add(path[1:], c)
}

type headTree struct {
	base    *gitrepo.Tree
	objects []plumbing.EncodedObject
}

// directory returns the tree of the directory at path, whose base has
// entries. It is zero when nothing is left in a directory below the root.
func (h *headTree) directory(path string, entries []object.TreeEntry, changes map[string]*edited) (plumbing.Hash, error) {
	byName := make(map[string]object.TreeEntry, len(entries))
	for _, e := range entries {
		byName[e.Name] = e
	}
	for _, name := range slices.Sorted(maps.Keys(changes)) {
		child, change := path+name, changes[name]
		if c := change.change; c != nil {
			if err := h.file(byName, name, c); err != nil {
				return plumbing.ZeroHash, err
			}
		}
		if change.below == nil {
			continue
		}
		var below []object.TreeEntry
		if e, ok := byName[name]; ok {
			if e.Mode != filemode.Dir {
				return plumbing.ZeroHash, fmt.Errorf("the changes don't fit the tree: %q is not a directory", child)
			}
			var err error
			if below, err = h.base.Directory(child); err != nil {
				return plumbing.ZeroHash, err
			}
		}
		hash, err := h.directory(child+"/", below, change.below)
		if err != nil {
			return plumbing.ZeroHash, err
		}
		if hash.IsZero() {
			delete(byName, name)
		} else {
			byName[name] = object.TreeEntry{Name: name, Mode: filemode.Dir, Hash: hash}
		}
	}
	if len(byName) == 0 && path != "" {
		return plumbing.ZeroHash, nil
	}
	made := object.Tree{Entries: slices.Collect(maps.Values(byName))}
	sort.Sort(object.TreeEntrySorter(made.Entries))
	o := &plumbing.MemoryObject{}
	if err := made.Encode(o); err != nil {
		return plumbing.ZeroHash, fmt.Errorf("directory %q: %w", path, err)
	}
	h.objects = append(h.objects, o)
	return o.Hash(), nil
}

// file applies c to the entry name of its directory.
func (h *headTree) file(entries map[string]object.TreeEntry, name string, c *gitproposal.Change) error {
	e, exists := entries[name]
	if exists == (c.Operation == v1alpha1.EditOperationCreate) {
		return fmt.Errorf("the changes don't fit the tree: %s %q", c.Operation, c.Path)
	}
	if c.Operation == v1alpha1.EditOperationDelete {
		delete(entries, name)
		return nil
	}
	if !exists {
		e = object.TreeEntry{Name: name, Mode: filemode.Regular}
	}
	o := &plumbing.MemoryObject{}
	o.SetType(plumbing.BlobObject)
	if _, err := o.Write([]byte(c.After)); err != nil {
		return err
	}
	e.Hash = o.Hash()
	entries[name] = e
	h.objects = append(h.objects, o)
	return nil
}
