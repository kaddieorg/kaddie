package gitproposal_test

import (
	"slices"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitproposal/conformance"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

func engine() conformance.Engine {
	schemas := schema.Vendored()
	return conformance.Engine{
		Findings: func(g *v1alpha1.GitProposal, registered []v1alpha1.Repository) []gitproposal.Finding {
			return append(gitproposal.Validate(g, registered), gitproposal.Evaluate(g.Edits)...)
		},
		Apply: func(g *v1alpha1.GitProposal, registered []v1alpha1.Repository, base gitproposal.Base) ([]gitproposal.Change, []gitproposal.Finding, error) {
			changes, err := gitproposal.Apply(g.Edits, base)
			if err != nil {
				return nil, nil, err
			}
			return changes, append(gitproposal.Validate(g, registered), gitproposal.EvaluateChanges(g.Edits, changes)...), nil
		},
		Declared: func(changes []gitproposal.Change, namespaces []string) []proposal.DeclaredFinding {
			var manifests []gitproposal.ManifestChange
			for _, c := range changes {
				manifests = append(manifests, gitproposal.Manifests(c, namespaces)...)
			}
			return proposal.EvaluateDeclared(manifests, schemas)
		},
		Unconsumed: gitproposal.EvaluateDeployPaths,
		Affected: func(deployPaths []v1alpha1.DeployPath, edits []v1alpha1.GitEdit) []string {
			var names []string
			for _, d := range gitproposal.AffectedDeployPaths(deployPaths, edits) {
				names = append(names, d.Name)
			}
			return names
		},
	}
}

// runVectors checks every vector with the tag, or all of them for "". A tag
// with no vector is a failure.
func runVectors(t *testing.T, tag string) {
	t.Helper()
	vectors, err := conformance.Load("../../test/conformance/gitproposal")
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, v := range vectors {
		if tag != "" && !slices.Contains(v.Tests, tag) {
			continue
		}
		ran++
		t.Run(v.Name, func(t *testing.T) {
			for _, d := range conformance.Check(v, engine()) {
				t.Error(d)
			}
		})
	}
	if ran == 0 {
		t.Fatalf("no vector is tagged %q", tag)
	}
}

func TestConformanceVectors(t *testing.T) { runVectors(t, "") }

func TestGT7_PathAndTextVectors(t *testing.T) { runVectors(t, "GT7") }

func TestGT9_DeclaredManifestVectors(t *testing.T) { runVectors(t, "GT9") }

func TestGT10_HighRiskPathVectors(t *testing.T) { runVectors(t, "GT10") }

func TestGT11_DeployPathVectors(t *testing.T) { runVectors(t, "GT11") }

func TestGT13_EditMatchVectors(t *testing.T) { runVectors(t, "GT13") }

func TestGT15_ParserLimitVectors(t *testing.T) { runVectors(t, "GT15") }
