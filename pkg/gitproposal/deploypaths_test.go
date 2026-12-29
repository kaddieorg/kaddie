package gitproposal_test

import (
	"slices"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
)

func TestConsumingNamespaces(t *testing.T) {
	deployPaths := []v1alpha1.DeployPath{
		{Path: "apps/api", Namespace: "payments"},
		{Path: "./apps//api/", Namespace: "staging"},
		{Path: "apps/api/base", Namespace: "payments"},
		{Path: "apps", Namespace: ""},
		{Path: "caf\u00e9", Namespace: "nfc"},
	}
	for file, want := range map[string][]string{
		"apps/api/deploy.yaml":      {"payments", "staging"},
		"apps/api/base/deploy.yaml": {"payments", "staging"},
		"apps/api":                  {"payments", "staging"},
		"apps/api2/deploy.yaml":     nil,
		"apps/deploy.yaml":          nil,
		"Apps/api/deploy.yaml":      nil,
		"cafe\u0301/deploy.yaml":    {"nfc"},
	} {
		if got := gitproposal.ConsumingNamespaces(deployPaths, file); !slices.Equal(got, want) {
			t.Errorf("%q: %q, want %q", file, got, want)
		}
	}
	root := []v1alpha1.DeployPath{{Path: ".", Namespace: "default"}}
	if got := gitproposal.ConsumingNamespaces(root, "a/b.yaml"); !slices.Equal(got, []string{"default"}) {
		t.Errorf("the root: %q", got)
	}
}
