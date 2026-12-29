package gitproposal

import (
	"encoding/json"
	"path"
	"regexp"
	"slices"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// touchesExternalSource judges an edit from its own text (GitOps §7.3). An
// edit's text doesn't show which field of the file it changes, so an Edit of
// Chart.yaml counts whatever it changes, and one of a kustomization counts
// when it brings in anything that reads as a remote location.
func touchesExternalSource(e v1alpha1.GitEdit, created []any) bool {
	p := canonicalPath(e.Path)
	switch base := path.Base(p); {
	case base == "Chart.lock", base == "requirements.yaml":
		return true
	case base == "Chart.yaml":
		return e.Operation != v1alpha1.EditOperationCreate || slices.ContainsFunc(created, func(doc any) bool {
			chart, _ := doc.(map[string]any)
			return chart["dependencies"] != nil
		})
	case !isKustomization(p):
		return false
	}
	if e.Operation == v1alpha1.EditOperationCreate && created != nil {
		return len(remoteSources(created)) > 0
	}
	known := remoteWords(text(e.OldText))
	return slices.ContainsFunc(append(remoteWords(text(e.NewText)), remoteWords(text(e.Content))...), func(w string) bool {
		return !slices.Contains(known, w)
	})
}

func isKustomization(p string) bool {
	return slices.Contains([]string{"kustomization.yaml", "kustomization.yml", "Kustomization"}, path.Base(p))
}

// remoteSources returns every entry of a kustomization that refers to a
// remote location.
func remoteSources(docs []any) []string {
	var out []string
	for _, doc := range docs {
		k, _ := doc.(map[string]any)
		// bases is the older name of resources.
		for _, field := range []string{"resources", "components", "bases"} {
			list, _ := k[field].([]any)
			for _, e := range list {
				if s, ok := e.(string); ok && isRemote(s) {
					out = append(out, s)
				}
			}
		}
		charts, _ := k["helmCharts"].([]any)
		for _, c := range charts {
			chart, _ := c.(map[string]any)
			if repo, _ := chart["repo"].(string); repo != "" {
				id, _ := json.Marshal([]any{chart["name"], repo, chart["version"]})
				out = append(out, string(id))
			}
		}
	}
	return out
}

func remoteWords(s string) []string {
	words := strings.FieldsFunc(s, func(r rune) bool { return strings.ContainsRune(" \t\r\n,[]{}\"'", r) })
	return slices.DeleteFunc(words, func(w string) bool { return !isRemote(w) })
}

// remotePattern matches the forms Kustomize takes for a remote location: a
// URL, git's scp form, a GitHub shorthand, or a path that names a .git
// repository, a ref or a directory within a repository.
var remotePattern = regexp.MustCompile(`(?i)^(?:[a-z][a-z0-9+.-]*://|git::|gh:|github\.com[/:]|[^/\s]+@[^/\s]+:)|\.git(?:/|\?|$)|\?(?:.*&)?(?:ref|version)=|[^/]//`)

func isRemote(s string) bool { return remotePattern.MatchString(s) }
