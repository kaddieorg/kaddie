package gitproposal

import (
	"slices"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// ConsumingNamespaces returns the namespaces of the deploy paths that consume
// a file, for Manifests. A deploy path consumes the files at and below its
// path, and "." is the root of the repository.
func ConsumingNamespaces(deployPaths []v1alpha1.DeployPath, file string) []string {
	var out []string
	file = canonicalPath(file)
	for _, d := range deployPaths {
		dir := canonicalPath(d.Path)
		consumes := dir == "" || file == dir || strings.HasPrefix(file, dir+"/")
		if consumes && d.Namespace != "" && !slices.Contains(out, d.Namespace) {
			out = append(out, d.Namespace)
		}
	}
	return out
}
