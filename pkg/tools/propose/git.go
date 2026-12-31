package propose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitproposal/gitbase"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/git"
)

func proposeGitDescription() string {
	return "Draft file edits to a registered git repository for a person to review. Use it for a change to anything that is deployed from git. " +
		"Nothing is pushed now: a person decides in kaddie-ui whether kaddie opens a pull request with the edits. " +
		"`baseSHA` is the commit you read the files at: the tipSHA of list_repo_files. If the target branch has moved since, the call is refused and names the new tip. " +
		"`edits` is 1 to 20 file changes, one per path. Edit replaces `oldText`, which must occur exactly once in the file, with `newText`. " +
		"Create writes a new file with `content`. Delete removes a file. Each text is at most 64 KiB. The call is refused when an edit doesn't apply. " +
		"The review shows what an edit outside every deploy path does only if rendering a deploy path reads the file, such as a Kustomize base or a values file that extraArgs names. " +
		"Otherwise the render is Unrenderable with UnconsumedPath and the proposal is high risk: a person can approve it, but without seeing what that edit does. " +
		"Some edits are flagged high risk: a change to a chart dependency or a remote Kustomize source, an encrypted file, a symlink or a submodule, " +
		"text with a `<redacted:` placeholder or an invisible character, created content that is not valid YAML or JSON in a file other than `.md`, " +
		"a manifest that declares a change get_protections lists, and any edit to these paths: " + strings.Join(gitproposal.HighRiskPaths(), ", ") + ". " +
		"A proposal is not refused for that, but the call is refused until `riskExplanation` names each flagged reason code " +
		"and says, for each, why the change can't be avoided and which lower-risk alternatives you ruled out. " +
		"Edits identical to a proposal that is open, or that a person dismissed or closed the pull request of, are refused as a duplicate: don't resubmit them. " +
		"Edits that kaddie couldn't push may be proposed again: read the push failure's reason with get_proposal first."
}

func proposeGitTool(d Deps) catalog.Builtin {
	return catalog.Builtin{
		Def: api.ToolDef{
			WireName:    "propose_git",
			Description: proposeGitDescription(),
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
				`"repository":{"type":"string","minLength":1,"maxLength":63,"description":"The name the repository is registered under."},` +
				`"baseSHA":{"type":"string","pattern":"^[0-9a-f]{40}([0-9a-f]{24})?$","description":"The full commit ID of the tip you read."},` +
				`"edits":{"type":"array","minItems":1,"maxItems":20,"items":{"type":"object","additionalProperties":false,"properties":{` +
				`"path":{"type":"string","minLength":1,"maxLength":1024,"description":"The file, relative to the repository's root."},` +
				`"operation":{"enum":["Create","Edit","Delete"]},` +
				`"oldText":{"type":"string","maxLength":65536,"description":"Edit only: the exact text to replace, with its whitespace and line endings."},` +
				`"newText":{"type":"string","maxLength":65536,"description":"Edit only."},` +
				`"content":{"type":"string","maxLength":65536,"description":"Create only: the whole file."}},` +
				`"required":["path","operation"]}},` +
				`"justification":{"type":"string","minLength":1,"maxLength":4000,"description":"Plain text: why this change fixes the problem."},` +
				`"riskExplanation":{"type":"string","maxLength":4000,"description":"Required when the proposal is flagged high risk."},` +
				evidenceInput + `},` +
				`"required":["repository","baseSHA","edits","justification"]}`),
		},
		Handle:           d.proposeGit,
		MaxArgumentBytes: api.MaxRequestBytes,
		FileText:         "edits",
	}
}

type proposeGitArgs struct {
	v1alpha1.GitProposal
	Justification   string                 `json:"justification"`
	RiskExplanation string                 `json:"riskExplanation"`
	Evidence        []v1alpha1.EvidenceRef `json:"evidence"`
}

// proposeGit serves propose_git (GitOps §13.1), with the checks of §7.1.2
// that are kaddie-tools'.
func (d Deps) proposeGit(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a proposeGitArgs
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	live, err := d.preCheck(ctx)
	if err != nil {
		return catalog.Result{}, err
	}
	spec := v1alpha1.SREProposalSpec{
		Type:            v1alpha1.ProposalTypeGit,
		Git:             &a.GitProposal,
		Justification:   a.Justification,
		RiskExplanation: a.RiskExplanation,
		Evidence:        a.Evidence,
		SessionID:       c.Session,
		RunID:           c.Run,
	}
	draft := &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Namespace: d.Namespace}, Spec: spec}
	if e := malformed(proposal.EvaluateStatic(draft, d.Schemas)); e != nil {
		return catalog.Result{}, e
	}
	if broken := gitproposal.Validate(spec.Git, live.Spec.Repositories); len(broken) > 0 {
		return catalog.Result{}, invalidGitProposal(broken, spec.Git.Edits)
	}
	changes, err := d.applyToTip(ctx, spec.Git)
	if err != nil {
		return catalog.Result{}, err
	}

	findings := gitproposal.EvaluateChanges(spec.Git.Edits, changes)
	i := slices.IndexFunc(live.Spec.Repositories, func(r v1alpha1.Repository) bool { return r.Name == spec.Git.Repository })
	var manifests []gitproposal.ManifestChange
	for _, change := range changes {
		namespaces := gitproposal.ConsumingNamespaces(live.Spec.Repositories[i].DeployPaths, change.Path)
		manifests = append(manifests, gitproposal.Manifests(change, namespaces)...)
	}
	declared := proposal.EvaluateDeclared(manifests, d.Schemas)

	var risks []risk
	for _, f := range findings {
		risks = append(risks, risk{string(f.Reason), whereInGit(f), f.Explanation})
	}
	for _, f := range declared {
		risks = append(risks, risk{string(f.Reason), fmt.Sprintf("edit %d, document %d", f.Edit, f.Document), f.Explanation})
	}
	if e := unexplained(risks, a.RiskExplanation); e != nil {
		e.Details["findings"], e.Details["declared"] = findings, declared
		return catalog.Result{}, e
	}
	return d.dedupeAndCreate(ctx, spec, risks)
}

// applyToTip applies the edits to their base commit, which must be the tip of
// the target branch.
func (d Deps) applyToTip(ctx context.Context, g *v1alpha1.GitProposal) ([]gitproposal.Change, error) {
	var changes []gitproposal.Change
	tip, err := d.Git.ReadAt(ctx, g.Repository, g.BaseSHA, func(tree *gitrepo.Tree) (err error) {
		changes, err = gitproposal.Apply(g.Edits, gitbase.Of(tree))
		return err
	})
	var refused *gitproposal.EditError
	switch {
	case errors.Is(err, git.ErrNotTip):
		e := api.NewError(api.ReasonEditsDontApply, "baseSHA is not the tip of the repository's target branch, which is "+tip+
			". Read the files again, check that the change is still right, and propose it with that baseSHA. No proposal was created.")
		e.Details = map[string]any{"check": "BaseNotTip", "tipSHA": tip}
		return nil, e
	case errors.As(err, &refused):
		e := api.NewError(api.ReasonEditsDontApply, refused.Error()+" No proposal was created. Read the file again, fix the edit and resubmit.")
		e.Details = map[string]any{"check": string(refused.Reason), "edit": refused.Edit}
		return nil, e
	}
	return changes, err
}

// invalidGitProposal refuses a proposal that fails item 1. The details carry
// every finding, so the model sees what it would also have to explain.
func invalidGitProposal(broken []gitproposal.Finding, edits []v1alpha1.GitEdit) *api.Error {
	reason := api.ReasonInvalidArguments
	msg := "the proposal can't be created:"
	for _, f := range broken {
		if f.Reason == gitproposal.UnregisteredRepository {
			reason = api.ReasonRepositoryNotRegistered
		}
		msg += fmt.Sprintf("\n- %s: %s", whereInGit(f), f.Explanation)
	}
	e := api.NewError(reason, msg+"\nFix each and resubmit.")
	e.Details = map[string]any{"findings": append(broken, gitproposal.Evaluate(edits)...)}
	return e
}

func whereInGit(f gitproposal.Finding) string {
	if f.Edit == gitproposal.NoEdit {
		return "the whole proposal"
	}
	return fmt.Sprintf("edit %d", f.Edit)
}
