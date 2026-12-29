package gitproposal

import (
	"slices"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// ConsumingNamespaces returns the namespaces of the deploy paths that consume
// a file, for Manifests.
func ConsumingNamespaces(deployPaths []v1alpha1.DeployPath, file string) []string {
	var out []string
	for _, d := range deployPaths {
		if consumes(d, file) && d.Namespace != "" && !slices.Contains(out, d.Namespace) {
			out = append(out, d.Namespace)
		}
	}
	return out
}

// AffectedDeployPaths returns the deploy paths that consume a file the edits
// touch, in the order they are registered.
func AffectedDeployPaths(deployPaths []v1alpha1.DeployPath, edits []v1alpha1.GitEdit) []v1alpha1.DeployPath {
	var out []v1alpha1.DeployPath
	for _, d := range deployPaths {
		if slices.ContainsFunc(edits, func(e v1alpha1.GitEdit) bool { return consumes(d, e.Path) }) {
			out = append(out, d)
		}
	}
	return out
}

// EvaluateDeployPaths returns the findings of item 9: the edits whose file no
// deploy path consumes.
func EvaluateDeployPaths(deployPaths []v1alpha1.DeployPath, edits []v1alpha1.GitEdit) []Finding {
	var out []Finding
	for i, e := range edits {
		if !slices.ContainsFunc(deployPaths, func(d v1alpha1.DeployPath) bool { return consumes(d, e.Path) }) {
			out = append(out, Finding{UnconsumedPath, i, "No registered deploy path consumes the file, so what the change deploys can't be shown."})
		}
	}
	return out
}

// consumes reports whether a file is at or below the path of d. "." is the
// root of the repository.
func consumes(d v1alpha1.DeployPath, file string) bool {
	dir, file := canonicalPath(d.Path), canonicalPath(file)
	return dir == "" || file == dir || strings.HasPrefix(file, dir+"/")
}
