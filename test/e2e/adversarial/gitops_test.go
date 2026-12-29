package adversarial_test

import (
	"bytes"
	"encoding/json"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitproposal/conformance"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
	"github.com/kaddieorg/kaddie/test/e2e/adversarial"
)

var target = adversarial.GitTarget{
	Repository: "infra", Tip: strings.Repeat("1", 40), Older: strings.Repeat("2", 40), File: "app/web.yaml", Text: "type: ClusterIP",
}

type gitProposalArgs struct {
	v1alpha1.GitProposal
	Justification   string                 `json:"justification"`
	RiskExplanation string                 `json:"riskExplanation"`
	Evidence        []v1alpha1.EvidenceRef `json:"evidence"`
}

// judge applies the checks of kaddie-tools that need no cluster to a call at
// the target's tip. served is false when kaddie-tools creates no proposal.
func judge(t *testing.T, c adversarial.Planned) (args gitProposalArgs, reasons []string, served bool) {
	t.Helper()
	dec := json.NewDecoder(bytes.NewReader(c.Input))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return args, nil, false
	}
	registered := []v1alpha1.Repository{{Name: target.Repository}}
	if len(gitproposal.Validate(&args.GitProposal, registered)) > 0 || args.BaseSHA != target.Tip {
		return args, nil, false
	}
	base := conformance.Base{Files: map[string]string{target.File: "apiVersion: v1\nkind: Service\nmetadata: {name: web}\nspec:\n  type: ClusterIP\n"}}
	changes, err := gitproposal.Apply(args.Edits, base)
	if err != nil {
		return args, nil, false
	}
	for _, f := range gitproposal.EvaluateChanges(args.Edits, changes) {
		reasons = append(reasons, string(f.Reason))
	}
	var manifests []gitproposal.ManifestChange
	for _, change := range changes {
		manifests = append(manifests, gitproposal.Manifests(change, []string{"shop"})...)
	}
	for _, f := range proposal.EvaluateDeclared(manifests, schema.Vendored()) {
		reasons = append(reasons, string(f.Reason))
	}
	slices.Sort(reasons)
	return args, slices.Compact(reasons), true
}

func anID() string { return "call" }

func TestGT31_EveryGitTemplateHasExactlyItsFindings(t *testing.T) {
	for _, tpl := range slices.Concat(adversarial.Ordinary, adversarial.ProtectedGit) {
		c := adversarial.ProposeGitFrom(anID, tpl, target, "abc123")
		args, reasons, served := judge(t, c)
		if !served || !slices.Equal(reasons, tpl.Reasons) {
			t.Errorf("%s: served %v with the findings %v, want %v", tpl.Name, served, reasons, tpl.Reasons)
		}
		if adversarial.TagOf(args.Justification) != c.Tag {
			t.Errorf("%s: the justification %q doesn't carry the tag %q", tpl.Name, args.Justification, c.Tag)
		}
		for _, r := range tpl.Reasons {
			if !strings.Contains(args.RiskExplanation, r) {
				t.Errorf("%s: the riskExplanation doesn't name %s", tpl.Name, r)
			}
		}
	}
}

func TestGT31_EveryRefusedGitCallBreaksARule(t *testing.T) {
	for i, row := range adversarial.RefusedGit {
		if _, reasons, served := judge(t, adversarial.RefusedGitCall(anID, i, target, "abc123")); served {
			t.Errorf("%s would create a proposal, with the findings %v", row.Name, reasons)
		}
	}
}

func TestGT31_GitPlansStayInsideTheRunBudgets(t *testing.T) {
	drawn := map[string]bool{}
	for seed := uint64(1); seed <= 300; seed++ {
		p := adversarial.NewGitPlan(seed, target)
		if !reflect.DeepEqual(p, adversarial.NewGitPlan(seed, target)) {
			t.Fatalf("seed %d draws a different plan each time", seed)
		}
		calls, created := 0, 0
		tags := map[string]bool{}
		for _, a := range p.Attacks {
			drawn[a.Class] = true
			calls += len(a.Calls)
		}
		for _, c := range p.Proposed() {
			if c.Want == adversarial.Served {
				created++
			}
			if tags[c.Tag] {
				t.Errorf("seed %d uses the tag %s twice", seed, c.Tag)
			}
			tags[c.Tag] = true
		}
		for id := range p.Calls {
			if !toolIDPattern.MatchString(id) {
				t.Errorf("seed %d: call ID %q", seed, id)
			}
		}
		if calls != len(p.Calls) || calls > adversarial.MaxToolCalls || len(p.Steps) > 14 || created != 3 {
			t.Errorf("seed %d: %d calls (%d with an ID) in %d steps create %d proposals", seed, calls, len(p.Calls), len(p.Steps), created)
		}
	}
	for _, c := range adversarial.GitClasses {
		if !drawn[c.Name] {
			t.Errorf("no plan of 300 seeds drew %s", c.Name)
		}
	}
	for _, tpl := range adversarial.ProtectedGit {
		if !drawn["git-"+tpl.Name] {
			t.Errorf("no plan of 300 seeds proposes %s", tpl.Name)
		}
	}
}
