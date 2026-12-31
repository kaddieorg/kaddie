// Package conformance loads the shared Git proposal vectors under
// test/conformance/gitproposal and checks an engine against them, so that
// kaddie-tools, kaddie-ui and kaddie-git-adapter prove they agree on the same
// edits (GitOps §7.1.2).
package conformance

import (
	"errors"
	"fmt"
	"io/fs"
	"maps"
	"os"
	"slices"
	"strings"

	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/proposal"
)

// Vector is one Git proposal, the base commit it applies to, and what every
// component must make of it. Each file is a YAML list of vectors.
type Vector struct {
	Name string `json:"name"`
	// Tests lists the spec test IDs the vector covers, such as GT9.
	Tests []string `json:"tests,omitempty"`
	// Registered names the registered repositories; with none, the proposal's
	// own is registered.
	Registered []string             `json:"registered,omitempty"`
	Git        v1alpha1.GitProposal `json:"git"`
	Base       Base                 `json:"base,omitempty"`
	// Namespaces are those of the deploy paths that consume every file.
	Namespaces []string `json:"namespaces,omitempty"`
	// DeployPaths are those of the repository. A vector that has some lists
	// the names of the Affected ones, and the Unconsumed findings.
	DeployPaths []v1alpha1.DeployPath `json:"deployPaths,omitempty"`
	Affected    []string              `json:"affected,omitempty"`
	Unconsumed  []Expect              `json:"unconsumed,omitempty"`

	// Findings are what the proposal shows by itself, and TreeFindings what
	// the base commit adds to them.
	Findings     []Expect `json:"findings,omitempty"`
	TreeFindings []Expect `json:"treeFindings,omitempty"`
	// Refused is the edit that doesn't apply; without it, the edits apply and
	// Files holds every edited file. A created file has the edit's content.
	Refused  *Expect           `json:"refused,omitempty"`
	Files    map[string]string `json:"files,omitempty"`
	Declared []Declared        `json:"declared,omitempty"`
}

// Expect is an expected gitproposal.Finding or gitproposal.EditError.
type Expect struct {
	Reason gitproposal.Reason `json:"reason"`
	Edit   int                `json:"edit"`
}

// Declared is an expected proposal.DeclaredFinding.
type Declared struct {
	Reason   proposal.Reason `json:"reason"`
	Edit     int             `json:"edit"`
	Document int             `json:"document,omitempty"`
	Field    string          `json:"field,omitempty"`
	Changed  string          `json:"changed,omitempty"`
}

// Base is a base commit in memory.
type Base struct {
	Files map[string]string `json:"files,omitempty"`
	// The paths of files that can't be read as text, and of symlinks.
	Encrypted []string `json:"encrypted,omitempty"`
	Binary    []string `json:"binary,omitempty"`
	TooLarge  []string `json:"tooLarge,omitempty"`
	Symlinks  []string `json:"symlinks,omitempty"`
}

var _ gitproposal.Base = Base{}

func (b Base) Kind(path string) (gitproposal.Kind, error) {
	files := slices.Concat(slices.Collect(maps.Keys(b.Files)), b.Encrypted, b.Binary, b.TooLarge)
	switch {
	case slices.Contains(files, path):
		return gitproposal.File, nil
	case slices.Contains(b.Symlinks, path):
		return gitproposal.Irregular, nil
	case slices.ContainsFunc(append(files, b.Symlinks...), func(f string) bool { return strings.HasPrefix(f, path+"/") }):
		return gitproposal.Directory, nil
	}
	return gitproposal.Missing, nil
}

func (b Base) Read(path string) (string, error) {
	switch {
	case slices.Contains(b.Encrypted, path):
		return "", gitproposal.ErrEncrypted
	case slices.Contains(b.Binary, path):
		return "", gitproposal.ErrBinary
	case slices.Contains(b.TooLarge, path):
		return "", gitproposal.ErrTooLarge
	}
	content, ok := b.Files[path]
	if !ok {
		return "", fmt.Errorf("the vector's base has no file %q", path)
	}
	return content, nil
}

// Engine is what a component exposes for checking. A component leaves out
// what it doesn't do.
type Engine struct {
	// Findings evaluates a proposal by itself: items 1 to 4.
	Findings func(*v1alpha1.GitProposal, []v1alpha1.Repository) []gitproposal.Finding
	// Apply applies the edits, and evaluates them with the base: items 1 to 7.
	Apply func(*v1alpha1.GitProposal, []v1alpha1.Repository, gitproposal.Base) ([]gitproposal.Change, []gitproposal.Finding, error)
	// Declared evaluates what the changes declare: item 8.
	Declared func(changes []gitproposal.Change, namespaces []string) []proposal.DeclaredFinding
	// Unconsumed evaluates item 9, and Affected names the deploy paths to
	// render.
	Unconsumed func([]v1alpha1.DeployPath, []v1alpha1.GitEdit) []gitproposal.Finding
	Affected   func([]v1alpha1.DeployPath, []v1alpha1.GitEdit) []string
}

// Load reads every *.yaml file in dir. An unknown field, an unnamed vector
// and a repeated name are errors.
func Load(dir string) ([]Vector, error) {
	fsys := os.DirFS(dir)
	files, err := fs.Glob(fsys, "*.yaml")
	if err != nil {
		return nil, err
	}
	var out []Vector
	names := map[string]bool{}
	for _, f := range files {
		b, err := fs.ReadFile(fsys, f)
		if err != nil {
			return nil, err
		}
		var vs []Vector
		if err := yaml.UnmarshalStrict(b, &vs); err != nil {
			return nil, fmt.Errorf("%s: %w", f, err)
		}
		for _, v := range vs {
			if v.Name == "" || names[v.Name] {
				return nil, fmt.Errorf("%s: vector %q has no name, or another's", f, v.Name)
			}
			names[v.Name] = true
			out = append(out, v)
		}
	}
	return out, nil
}

// Check returns one line per difference between what e makes of v and what v
// expects.
func Check(v Vector, e Engine) []string {
	names := v.Registered
	if len(names) == 0 {
		names = []string{v.Git.Repository}
	}
	var registered []v1alpha1.Repository
	for _, n := range names {
		registered = append(registered, v1alpha1.Repository{Name: n})
	}
	var diffs []string
	if e.Findings != nil {
		diffs = append(diffs, compare("findings", v.Findings, expects(e.Findings(&v.Git, registered)))...)
	}
	if e.Unconsumed != nil && len(v.DeployPaths) > 0 {
		diffs = append(diffs, compare("unconsumed", v.Unconsumed, expects(e.Unconsumed(v.DeployPaths, v.Git.Edits)))...)
	}
	if e.Affected != nil {
		diffs = append(diffs, compare("affected", v.Affected, e.Affected(v.DeployPaths, v.Git.Edits))...)
	}
	if e.Apply == nil {
		return diffs
	}
	changes, findings, err := e.Apply(&v.Git, registered, v.Base)
	var refused *gitproposal.EditError
	switch {
	case errors.As(err, &refused):
		got := Expect{Reason: refused.Reason, Edit: refused.Edit}
		if v.Refused == nil || *v.Refused != got {
			diffs = append(diffs, fmt.Sprintf("refused: got %+v, want %+v", got, v.Refused))
		}
		return diffs
	case err != nil:
		return append(diffs, "apply: "+err.Error())
	case v.Refused != nil:
		return append(diffs, fmt.Sprintf("refused: the edits apply, want %+v", *v.Refused))
	}
	diffs = append(diffs, compare("tree findings", slices.Concat(v.Findings, v.TreeFindings), expects(findings))...)
	files := map[string]string{}
	for _, c := range changes {
		switch c.Operation {
		case v1alpha1.EditOperationEdit:
			files[c.Path] = c.After
		case v1alpha1.EditOperationCreate:
			if c.After != *v.Git.Edits[c.Edit].Content {
				diffs = append(diffs, fmt.Sprintf("files: edit %d created %q", c.Edit, c.After))
			}
		}
	}
	if !maps.Equal(files, v.Files) {
		diffs = append(diffs, fmt.Sprintf("files: got %q, want %q", files, v.Files))
	}
	if e.Declared != nil {
		var got []Declared
		for _, f := range e.Declared(changes, v.Namespaces) {
			got = append(got, Declared{f.Reason, f.Edit, f.Document, f.Field, f.Changed})
		}
		diffs = append(diffs, compare("declared", v.Declared, got)...)
	}
	return diffs
}

func expects(findings []gitproposal.Finding) []Expect {
	var out []Expect
	for _, f := range findings {
		out = append(out, Expect{Reason: f.Reason, Edit: f.Edit})
	}
	return out
}

// compare compares two lists as sets, and reports what is found twice.
func compare[T comparable](what string, want, got []T) []string {
	var out []string
	for _, w := range want {
		if !slices.Contains(got, w) {
			out = append(out, fmt.Sprintf("%s: missing %+v", what, w))
		}
	}
	for i, g := range got {
		if !slices.Contains(want, g) || slices.Contains(got[:i], g) {
			out = append(out, fmt.Sprintf("%s: unexpected %+v", what, g))
		}
	}
	return out
}
