package propose_test

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	gitconformance "github.com/kaddieorg/kaddie/pkg/gitproposal/conformance"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/conformance"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
	"github.com/kaddieorg/kaddie/pkg/tools/propose"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

// toolsEngine is the engine of kaddie-tools: the findings propose returns for
// a draft. A proposal propose would create has none. A refusal for findings,
// for risk or for a broken format, carries them in its details. Anything else
// is a failure of the engine.
func toolsEngine(t *testing.T) conformance.Engine {
	return conformance.Engine{
		Static: func(p *v1alpha1.SREProposal) []proposal.Finding {
			var types fakeTypes
			for _, typ := range proposal.ReadRequestTypes(p.Spec.API.Requests) {
				types = append(types, discovery.Type{Group: typ.Group, Resource: typ.Resource, Status: discovery.TypeOnly})
			}
			r := newRig(t, withTypes(types), withRepositories(conformance.Registered(p)...))
			args, err := json.Marshal(map[string]any{
				"requests":      p.Spec.API.Requests,
				"justification": "a conformance vector",
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = r.tools["propose"].Handle(context.Background(), catalog.Call{Session: "ses", Run: "run", Args: args})
			var e *api.Error
			switch {
			case err == nil:
				return nil
			case errors.As(err, &e) && (e.Reason == api.ReasonRiskExplanationRequired || e.Reason == api.ReasonInvalidArguments) && e.Details["findings"] != nil:
				return e.Details["findings"].([]proposal.Finding)
			}
			t.Fatalf("propose neither created the proposal nor reported findings: %v", err)
			return nil
		},
	}
}

// T16, kaddie-tools side: the shared vectors give the same findings through
// propose as through pkg/proposal. kaddie-tools always creates in
// kaddie-system and only Api proposals, so the vectors about another
// namespace, a Git block or more evidence than its input allows, and the exact
// ones (the executor's), are the other consumers' to run.
func TestT16_ConformanceVectorsThroughPropose(t *testing.T) {
	vectors, err := conformance.Load("../../../test/conformance/proposal")
	if err != nil {
		t.Fatal(err)
	}
	ran := 0
	for _, v := range vectors {
		if v.Proposal.Namespace != "kaddie-system" || v.Proposal.Spec.Type != v1alpha1.ProposalTypeAPI || v.Proposal.Spec.API == nil || len(v.Observed) > 0 ||
			v.Proposal.Spec.Git != nil || len(v.Proposal.Spec.Evidence) > 20 {
			continue
		}
		ran++
		t.Run(v.Name, func(t *testing.T) {
			for _, d := range conformance.Check(v, toolsEngine(t)) {
				t.Error(d)
			}
		})
	}
	if ran < 50 {
		t.Fatalf("only %d vectors ran: the corpus has %d", ran, len(vectors))
	}
}

// gitVectorEngine is the engine of kaddie-tools for one vector: what
// propose_git makes of it, with the vector's base as the tip of the branch.
func gitVectorEngine(t *testing.T, host *githost.Host, v gitconformance.Vector, tip string) gitconformance.Engine {
	var declared []proposal.DeclaredFinding
	return gitconformance.Engine{
		Apply: func(g *v1alpha1.GitProposal, registered []v1alpha1.Repository, _ gitproposal.Base) ([]gitproposal.Change, []gitproposal.Finding, error) {
			for i := range registered {
				registered[i].URL, registered[i].TargetBranch = host.URL+"/"+baseName(t, v.Base)+".git", "main"
				for _, namespace := range v.Namespaces {
					registered[i].DeployPaths = append(registered[i].DeployPaths, v1alpha1.DeployPath{Name: namespace, Path: ".", Tool: "Plain", Namespace: namespace})
				}
			}
			r := newRig(t, func(c *rigConfig) { c.repos = registered })
			r.d.Git = gitSource(t, host, r)
			for _, b := range propose.Tools(r.d) {
				r.tools[b.Def.WireName] = b
			}
			base := g.BaseSHA
			if len(base) == len(tip) {
				base = tip
			}
			_, e := r.proposeGit(g.Repository, base, "", g.Edits...)
			if e == nil {
				return nil, nil, nil
			}
			if check, ok := e.Details["check"].(string); ok && e.Reason == api.ReasonEditsDontApply {
				return nil, nil, &gitproposal.EditError{Edit: e.Details["edit"].(int), Reason: gitproposal.Reason(check)}
			}
			findings, ok := e.Details["findings"].([]gitproposal.Finding)
			if !ok {
				t.Fatalf("propose_git neither created the proposal nor reported findings: %v", e)
			}
			// An edit that breaks the format is refused before it is applied.
			for _, f := range findings {
				if f.Reason == gitproposal.Malformed && f.Edit != gitproposal.NoEdit {
					return nil, nil, &gitproposal.EditError{Edit: f.Edit, Reason: f.Reason}
				}
			}
			declared, _ = e.Details["declared"].([]proposal.DeclaredFinding)
			return nil, findings, nil
		},
		Declared: func([]gitproposal.Change, []string) []proposal.DeclaredFinding { return declared },
	}
}

// baseName names the repository that holds a base.
func baseName(t *testing.T, b gitconformance.Base) string {
	t.Helper()
	content, err := json.Marshal(b)
	if err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(content)
	return hex.EncodeToString(sum[:8])
}

func commitBase(t *testing.T, host *githost.Host, b gitconformance.Base) string {
	t.Helper()
	repo := host.Repo(t, baseName(t, b)+".git")
	files := maps.Clone(b.Files)
	if files == nil {
		files = map[string]string{}
	}
	for paths, content := range map[*[]string]string{
		&b.Encrypted: "\x00GITCRYPT\x00x", &b.Binary: "\xff\x00", &b.TooLarge: strings.Repeat("a", gitproposal.MaxFileBytes+1),
	} {
		for _, path := range *paths {
			files[path] = content
		}
	}
	for path, content := range files {
		file := filepath.Join(t.TempDir(), "f")
		if err := os.WriteFile(file, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		blob := repo.Git("hash-object", "-w", "--no-filters", filepath.ToSlash(file))
		repo.Git("update-index", "--add", "--cacheinfo", "100644,"+blob+","+path)
	}
	for _, link := range b.Symlinks {
		blob := repo.Git("hash-object", "-w", "--no-filters", "-t", "blob", "--stdin")
		repo.Git("update-index", "--add", "--cacheinfo", "120000,"+blob+","+link)
	}
	return repo.Commit().String()
}

// The shared vectors give the same findings through propose_git as through
// pkg/gitproposal. propose_git doesn't return the files as edited, so those
// are left out.
func TestGT7_GT9_GT10_GT13_GT15_ConformanceVectorsThroughProposeGit(t *testing.T) {
	vectors, err := gitconformance.Load("../../../test/conformance/gitproposal")
	if err != nil {
		t.Fatal(err)
	}
	if len(vectors) == 0 {
		t.Fatal("no vectors")
	}
	host := githost.New(t)
	tips := map[string]string{}
	for _, v := range vectors {
		name := baseName(t, v.Base)
		if tips[name] == "" {
			tips[name] = commitBase(t, host, v.Base)
		}
		v.Files = nil
		t.Run(v.Name, func(t *testing.T) {
			for _, d := range gitconformance.Check(v, gitVectorEngine(t, host, v, tips[name])) {
				t.Error(d)
			}
		})
	}
}
