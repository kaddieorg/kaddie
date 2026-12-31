package gitproposal

import (
	"errors"
	"fmt"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// MaxFileBytes is the size of the largest base file an edit may change: what
// read_repo_file returns, so the agent could have read it (GitOps §13.1).
const MaxFileBytes = 64 << 10

// Kind is what a tree has at a path.
type Kind int

const (
	Missing Kind = iota
	File
	Directory
	// Irregular is a symlink or a submodule.
	Irregular
)

// Base is the tree of a proposal's base commit.
type Base interface {
	// Kind says what is at a path. Nothing is beneath a file, a symlink or a
	// submodule.
	Kind(path string) (Kind, error)
	// Read returns a File's content, or ErrEncrypted, ErrBinary, or
	// ErrTooLarge when it is over MaxFileBytes.
	Read(path string) (string, error)
}

var (
	ErrEncrypted = errors.New("the file is encrypted")
	ErrBinary    = errors.New("the file is not text")
	ErrTooLarge  = errors.New("the file is too large")
)

// Change is what one edit does to its file.
type Change struct {
	// Edit is the index in spec.git.edits.
	Edit      int
	Path      string
	Operation v1alpha1.EditOperation
	// Before is the content of an edited file at the base.
	Before string
	// After is the content of a created or edited file.
	After string

	irregular, encrypted bool
}

// EditError is an edit that doesn't apply to the base commit.
type EditError struct {
	Edit   int
	Reason Reason
	// Explanation is fixed text for the model and the operator.
	Explanation string
}

func (e *EditError) Error() string {
	return fmt.Sprintf("edit %d: %s: %s", e.Edit, e.Reason, e.Explanation)
}

// Apply applies the edits to the base commit (item 7) and returns one Change
// per edit, in order. It fails with an *EditError for the first edit that
// doesn't apply. Any other error is base's.
//
// The result depends on nothing but edits and base.
func Apply(edits []v1alpha1.GitEdit, base Base) ([]Change, error) {
	a := applier{base: base, operations: map[string]v1alpha1.EditOperation{}}
	for i, e := range edits {
		fail := func(reason Reason, explanation string) error { return &EditError{i, reason, explanation} }
		if rule := brokenRule(e); rule != "" {
			return nil, fail(Malformed, malformed(rule))
		}
		if problem := pathProblem(e.Path); problem != "" {
			return nil, fail(InvalidPath, "The path can't name a file in a repository: "+problem+".")
		}
		if _, repeated := a.operations[e.Path]; repeated {
			return nil, fail(DuplicatePath, "An earlier edit has the same path.")
		}
		a.operations[e.Path] = e.Operation
	}
	out := make([]Change, 0, len(edits))
	for i, e := range edits {
		c, err := a.apply(e)
		var refused *EditError
		if errors.As(err, &refused) {
			refused.Edit = i
			return nil, refused
		}
		if err != nil {
			return nil, fmt.Errorf("edit %d: %w", i, err)
		}
		c.Edit, c.Path, c.Operation = i, e.Path, e.Operation
		out = append(out, c)
	}
	return out, nil
}

type applier struct {
	base Base
	// operations holds the operation of every edit, by path.
	operations map[string]v1alpha1.EditOperation
}

func refuse(reason Reason, explanation string) error {
	return &EditError{Reason: reason, Explanation: explanation}
}

func (a applier) apply(e v1alpha1.GitEdit) (Change, error) {
	kind, err := a.base.Kind(e.Path)
	if err != nil {
		return Change{}, err
	}
	switch e.Operation {
	case v1alpha1.EditOperationCreate:
		if kind != Missing {
			return Change{}, refuse(FileExists, "Create needs a path that doesn't exist, and the base commit has something there. Use Edit to change a file.")
		}
		return Change{After: *e.Content}, a.checkParents(e.Path)
	case v1alpha1.EditOperationDelete:
		return a.remove(e.Path, kind)
	}
	return a.edit(e, kind)
}

// checkParents fails when a file would be both a file and a directory once
// every edit is applied.
func (a applier) checkParents(p string) error {
	for i, r := range p {
		if r != '/' {
			continue
		}
		parent := p[:i]
		kind, err := a.base.Kind(parent)
		if err != nil {
			return err
		}
		operation, edited := a.operations[parent]
		if operation == v1alpha1.EditOperationCreate || !edited && (kind == File || kind == Irregular) {
			return refuse(NotADirectory, "A parent of the path is a file, a symlink or a submodule, not a directory.")
		}
	}
	return nil
}

func (a applier) remove(p string, kind Kind) (Change, error) {
	switch kind {
	case Missing:
		return Change{}, refuse(FileMissing, "The base commit has no file at the path.")
	case Directory:
		return Change{}, refuse(NotAFile, "The path is a directory. Delete removes one file.")
	case Irregular:
		return Change{irregular: true}, nil
	}
	_, err := a.base.Read(p)
	switch {
	case errors.Is(err, ErrEncrypted):
		return Change{encrypted: true}, nil
	case err == nil, errors.Is(err, ErrBinary), errors.Is(err, ErrTooLarge):
		return Change{}, nil
	}
	return Change{}, err
}

func (a applier) edit(e v1alpha1.GitEdit, kind Kind) (Change, error) {
	switch kind {
	case Missing:
		return Change{}, refuse(FileMissing, "The base commit has no file at the path.")
	case Directory, Irregular:
		return Change{}, refuse(NotAFile, "The path is a directory, a symlink or a submodule, not a file.")
	}
	before, err := a.base.Read(e.Path)
	switch {
	case errors.Is(err, ErrEncrypted):
		return Change{}, refuse(EncryptedFile, "The file is encrypted, so its text can't be edited.")
	case errors.Is(err, ErrBinary):
		return Change{}, refuse(BinaryFile, "The file is not UTF-8 text, so it can't be edited.")
	case errors.Is(err, ErrTooLarge):
		return Change{}, refuse(FileTooLarge, "The file is over 64 KiB, the largest file that can be edited.")
	case err != nil:
		return Change{}, err
	}
	at := strings.Index(before, *e.OldText)
	if at < 0 {
		return Change{}, refuse(NoMatch, "oldText doesn't occur in the file. It must match exactly, with whitespace and line endings.")
	}
	// The next search starts one byte on, so that overlapping matches count.
	if strings.Contains(before[min(at+1, len(before)):], *e.OldText) {
		return Change{}, refuse(SeveralMatches, "oldText occurs more than once in the file. Quote more of the text around it.")
	}
	after := before[:at] + *e.NewText + before[at+len(*e.OldText):]
	if isYAMLFile(e.Path) {
		_, errBefore := parse(before)
		_, errAfter := parse(after)
		if errBefore == nil && errAfter != nil {
			return Change{}, refuse(NoLongerParses, "The file is valid YAML or JSON before the edit, and not after it.")
		}
	}
	return Change{Before: before, After: after}, nil
}
