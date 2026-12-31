package render

import (
	"fmt"
	"runtime/debug"
	"strings"
)

const (
	helmModule      = "helm.sh/helm/v4"
	kustomizeModule = "sigs.k8s.io/kustomize/kustomize/v5"
)

// ToolVersions returns the Helm and Kustomize versions linked into the binary,
// such as "helm 4.3.3, kustomize 5.8.2".
func ToolVersions() string {
	return fmt.Sprintf("helm %s, kustomize %s",
		strings.TrimPrefix(moduleVersion(helmModule), "v"),
		strings.TrimPrefix(moduleVersion(kustomizeModule), "v"))
}

func moduleVersion(module string) string {
	info, ok := debug.ReadBuildInfo()
	if !ok {
		return "unknown"
	}
	for _, dep := range info.Deps {
		if dep.Path == module {
			return dep.Version
		}
	}
	return "unknown"
}
