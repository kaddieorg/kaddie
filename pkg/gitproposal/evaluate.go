package gitproposal

import (
	"errors"
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/internal/texthygiene"
)

// Limits of GitOps §5.1.
const (
	maxEdits     = 20
	maxTextBytes = 65536
)

const (
	externalExplanation  = "The edit adds or changes a chart dependency or a remote Kustomize source. That could bring in code nobody in this repository reviewed."
	encryptedExplanation = "The file is encrypted, with SOPS or git-crypt. The change could replace or remove a credential, and a reviewer can't read it."
	redactedExplanation  = "The edit contains a redaction placeholder. The placeholder text would be committed in place of the real value."
	invisibleExplanation = "The edit contains an invisible or control character, such as a zero-width space or a byte-order mark. It can make a name or value look different from what it is."
	limitExplanation     = "The content nests too deeply, or its YAML aliases expand too far, so what it declares was not checked. It could exhaust the memory of what reads it."
)

var commitID = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)

// Validate returns the findings of item 1: the format of the edits and of
// baseSHA, and whether the repository is one of the registered ones.
func Validate(g *v1alpha1.GitProposal, registered []v1alpha1.Repository) []Finding {
	var out []Finding
	if _, ok := RepositoryNamed(registered, g.Repository); !ok {
		out = append(out, Finding{UnregisteredRepository, NoEdit, "The proposal names a repository that is not registered in SREConfig."})
	}
	if !commitID.MatchString(g.BaseSHA) {
		out = append(out, Finding{InvalidBaseSHA, NoEdit, "The base is not a full SHA-1 or SHA-256 commit ID."})
	}
	if len(g.Edits) < 1 || len(g.Edits) > maxEdits {
		out = append(out, Finding{Malformed, NoEdit, malformed("a Git proposal has 1 to 20 edits")})
	}
	for i, e := range g.Edits {
		if rule := brokenRule(e); rule != "" {
			out = append(out, Finding{Malformed, i, malformed(rule)})
		}
	}
	return out
}

// RepositoryNamed returns the registered entry with the name, if there is one.
func RepositoryNamed(registered []v1alpha1.Repository, name string) (v1alpha1.Repository, bool) {
	i := slices.IndexFunc(registered, func(r v1alpha1.Repository) bool { return r.Name == name })
	if i < 0 {
		return v1alpha1.Repository{}, false
	}
	return registered[i], true
}

func malformed(rule string) string { return "The edit breaks a rule of its format: " + rule + "." }

// brokenRule returns the rule of GitOps §5.1 that an edit's operation and
// fields break, or "".
func brokenRule(e v1alpha1.GitEdit) string {
	switch e.Operation {
	case v1alpha1.EditOperationCreate:
		if e.Content == nil || e.OldText != nil || e.NewText != nil {
			return "Create has content, and neither oldText nor newText"
		}
	case v1alpha1.EditOperationEdit:
		if e.OldText == nil || e.NewText == nil || e.Content != nil {
			return "Edit has oldText and newText, and no content"
		}
	case v1alpha1.EditOperationDelete:
		if e.Content != nil || e.OldText != nil || e.NewText != nil {
			return "Delete has no content, oldText or newText"
		}
	default:
		return "the operation is not Create, Edit or Delete"
	}
	if max(len(text(e.Content)), len(text(e.OldText)), len(text(e.NewText))) > maxTextBytes {
		return "a text is over 64 KiB"
	}
	return ""
}

func text(s *string) string {
	if s == nil {
		return ""
	}
	return *s
}

// Evaluate returns the findings of items 2 to 4 that the edits show by
// themselves, so every component gets the same ones. They are ordered by edit
// and then by item, each reason at most once per edit.
func Evaluate(edits []v1alpha1.GitEdit) []Finding {
	var out []Finding
	seen := map[string]bool{}
	for i, e := range edits {
		add := func(reason Reason, explanation string) {
			out = append(out, Finding{reason, i, explanation})
		}
		p := canonicalPath(e.Path)
		if problem := pathProblem(e.Path); problem != "" {
			add(NonCanonicalPath, "The path is not in canonical form: "+problem+".")
		} else if !norm.NFC.IsNormalString(e.Path) {
			add(NonCanonicalPath, "The path is not in Unicode NFC form. It can look the same as another file's path and name a different file.")
		}
		if seen[p] {
			add(DuplicatePath, "An earlier edit has the same path.")
		}
		seen[p] = true

		if explanation := highRisk(p); explanation != "" {
			add(HighRiskPath, explanation)
		}
		content := text(e.Content)
		var created []any
		var parseErr error
		if e.Content != nil {
			created, parseErr = parse(content)
		}
		if touchesExternalSource(e, created) {
			add(ExternalSource, externalExplanation)
		}
		if isEncrypted(content, created) {
			add(EncryptedFile, encryptedExplanation)
		}

		texts := []string{text(e.OldText), text(e.NewText), content}
		if slices.ContainsFunc(texts, func(s string) bool { return !utf8.ValidString(s) }) {
			add(InvalidUTF8, "The text is not valid UTF-8.")
		}
		// The decoded strings of created content count too, so that a YAML or
		// JSON escape hides nothing.
		holds := func(matches func(string) bool) bool {
			return matches(e.Path) || slices.ContainsFunc(texts, matches) || anyString(created, matches)
		}
		if holds(texthygiene.Redacted) {
			add(RedactedPlaceholder, redactedExplanation)
		}
		if holds(texthygiene.Invisible) {
			add(InvisibleCharacter, invisibleExplanation)
		}
		switch {
		case errors.Is(parseErr, errLimit):
			add(ParserLimit, limitExplanation)
		case parseErr != nil && !isMarkdownFile(p):
			add(InvalidYAML, "The created content is not valid YAML or JSON, so what it declares was not checked.")
		}
	}
	return out
}

// EvaluateChanges returns the findings of Evaluate, and those of items 3, 4
// and 6 that take the base commit to see. changes is what Apply returned for
// edits.
func EvaluateChanges(edits []v1alpha1.GitEdit, changes []Change) []Finding {
	out := Evaluate(edits)
	for _, c := range changes {
		add := func(reason Reason, explanation string) {
			if !slices.ContainsFunc(out, func(f Finding) bool { return f.Edit == c.Edit && f.Reason == reason }) {
				out = append(out, Finding{reason, c.Edit, explanation})
			}
		}
		if c.irregular {
			add(NonRegularFile, "The file is a symlink or a submodule in the base commit, so the edit changes more than the content of a file.")
		}
		if c.Operation != v1alpha1.EditOperationEdit {
			if c.encrypted {
				add(EncryptedFile, encryptedExplanation)
			}
			continue
		}
		before, _ := parse(c.Before)
		after, err := parse(c.After)
		if isKustomization(canonicalPath(c.Path)) {
			known := remoteSources(before)
			if slices.ContainsFunc(remoteSources(after), func(s string) bool { return !slices.Contains(known, s) }) {
				add(ExternalSource, externalExplanation)
			}
		}
		if isEncrypted(c.After, after) {
			add(EncryptedFile, encryptedExplanation)
		}
		// An escape in the edit's text shows only once the file is decoded.
		adds := func(matches func(string) bool) bool { return anyString(after, matches) && !anyString(before, matches) }
		if adds(texthygiene.Redacted) {
			add(RedactedPlaceholder, redactedExplanation)
		}
		if adds(texthygiene.Invisible) {
			add(InvisibleCharacter, invisibleExplanation)
		}
		if errors.Is(err, errLimit) {
			add(ParserLimit, limitExplanation)
		}
	}
	slices.SortStableFunc(out, func(a, b Finding) int { return a.Edit - b.Edit })
	return out
}

// isEncrypted recognizes the marks GitOps §7.3 names: git-crypt's header and
// a SOPS sops key.
func isEncrypted(content string, docs []any) bool {
	return strings.HasPrefix(content, "\x00GITCRYPT\x00") || slices.ContainsFunc(docs, func(doc any) bool {
		m, _ := doc.(map[string]any)
		_, ok := m["sops"]
		return ok
	})
}
