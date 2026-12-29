package propose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/ownership"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

// Git is kaddie-tools' git source.
type Git interface {
	// ReadAt runs use on the tree of the commit sha, or returns git.ErrNotTip
	// when that is not the tip of the repository's target branch. Either way
	// it returns the tip.
	ReadAt(ctx context.Context, repository, sha string, use func(*gitrepo.Tree) error) (tipSHA string, err error)
	CheckURL(rawURL string) error
	HasCredential(rawURL string) bool
}

// proposeRepositoryDescription takes the name of the git credentials Secret.
const proposeRepositoryDescription = "Ask a person to register a git repository in SREConfig, or to set the deploy paths of a registered one. " +
	"kaddie-tools builds the proposal itself: one patch of SREConfig/default that adds the entry or replaces its deploy paths, and can change nothing else. " +
	"Nothing changes until a person executes it. Use it when you need to read a repository that isn't registered, or its deploy paths are missing or wrong. " +
	"`deployPaths` is the whole list and replaces the registered one, so to add or change one path, call list_deploy_paths first and send every path to keep, " +
	"its extraArgs included. For a registered repository give its name, url and targetBranch exactly as list_repositories shows them. " +
	"The url is https, or http for a host in the cluster. " +
	"Refused when the Secret %s has no key for the url's host (a person adds it), when the name or url is registered differently, " +
	"and when the same proposal is already open or a person declined it."

func proposeRepositoryTool(d Deps) catalog.Builtin {
	return catalog.Builtin{
		Def: api.ToolDef{
			WireName:    "propose_repository",
			Description: fmt.Sprintf(proposeRepositoryDescription, d.GitCredentialsSecret),
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
				`"name":{"type":"string","minLength":1,"maxLength":63,"description":"The name the repository is registered under; proposals and the git tools use it."},` +
				`"url":{"type":"string","minLength":1,"maxLength":1024,"description":"The repository's clone URL, without credentials."},` +
				`"targetBranch":{"type":"string","minLength":1,"maxLength":255,"description":"The branch that is deployed and that pull requests target."},` +
				`"deployPaths":{"type":"array","description":"Every path of this repository that is deployed to this cluster; empty when you don't know them yet.",` +
				`"items":{"type":"object","additionalProperties":false,"properties":{` +
				`"name":{"type":"string","minLength":1,"description":"Shown to reviewers."},` +
				`"path":{"type":"string","minLength":1,"description":"Relative to the repository's root; \".\" is the root."},` +
				`"tool":{"enum":["Plain","Helm","Kustomize"],"description":"How the path is rendered."},` +
				`"namespace":{"type":"string","description":"For rendered objects that have none; also helm template's --namespace."},` +
				`"extraArgs":{"type":"array","maxItems":64,"items":{"type":"string"},"description":"Flags for helm template or kubectl kustomize, one argument each."}},` +
				`"required":["name","path","tool"]}},` +
				`"justification":{"type":"string","minLength":1,"maxLength":4000,"description":"Plain text: why the repository or these paths are needed."}},` +
				`"required":["name","url","targetBranch","deployPaths","justification"]}`),
		},
		Handle:           d.proposeRepository,
		MaxArgumentBytes: api.MaxRequestBytes,
	}
}

type proposeRepositoryArgs struct {
	Name          string                `json:"name"`
	URL           string                `json:"url"`
	TargetBranch  string                `json:"targetBranch"`
	DeployPaths   []v1alpha1.DeployPath `json:"deployPaths"`
	Justification string                `json:"justification"`
}

// proposeRepository serves propose_repository (GitOps §13.5). A reconciler's
// mark on SREConfig/default is no refusal: the result names it.
func (d Deps) proposeRepository(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a proposeRepositoryArgs
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	live, err := d.preCheck(ctx)
	if err != nil {
		return catalog.Result{}, err
	}
	want := v1alpha1.Repository{Name: a.Name, URL: a.URL, TargetBranch: a.TargetBranch, DeployPaths: a.DeployPaths}
	spec, buildErr := proposal.BuildRepositoryProposal(live, want, a.Justification)
	if errors.Is(buildErr, proposal.ErrMalformedDeployPath) {
		return catalog.Result{}, repositoryRefusal(buildErr)
	}
	if err := d.Git.CheckURL(a.URL); err != nil {
		return catalog.Result{}, repositoryRefusal(err)
	}
	if !d.Git.HasCredential(a.URL) {
		return catalog.Result{}, api.NewError(api.ReasonNoGitCredential,
			"the Secret "+d.GitCredentialsSecret+" has no key for the URL's host, so the repository couldn't be read. "+
				"A person adds it: ask the user to, and propose again afterwards. No proposal was created.")
	}
	switch {
	case errors.Is(buildErr, proposal.ErrRegisteredDifferently), errors.Is(buildErr, proposal.ErrTargetBranchDiffers),
		errors.Is(buildErr, proposal.ErrAlreadyRegistered):
		return catalog.Result{}, repositoryRefusal(buildErr)
	case buildErr != nil:
		return catalog.Result{}, buildErr
	}
	spec.SessionID, spec.RunID = c.Session, c.Run

	draft := &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Namespace: d.Namespace}, Spec: spec}
	findings := proposal.EvaluateStatic(draft, d.Schemas)
	if e := malformed(findings); e != nil {
		return catalog.Result{}, e
	}
	// The tool takes no riskExplanation: what is left to flag is text the
	// entry must not hold, such as a redaction placeholder.
	if len(findings) > 0 {
		msg := "the repository entry can't be proposed as given:"
		for _, f := range findings {
			msg += "\n- " + string(f.Reason) + ": " + f.Explanation
		}
		e := api.NewError(api.ReasonInvalidArguments, msg+"\nNo proposal was created. If list_deploy_paths showed a redacted value, a person has to edit that entry.")
		e.Details = map[string]any{"findings": findings}
		return catalog.Result{}, e
	}
	open, err := d.sameRepositoryChange(ctx, draft)
	if err != nil {
		return catalog.Result{}, fmt.Errorf("duplicate check: %w", err)
	}
	if open != nil {
		return catalog.Result{}, open.refuse()
	}
	return d.dedupeAndCreate(ctx, spec, nil, markNote(live, a.Name)...)
}

func repositoryRefusal(err error) *api.Error {
	return api.NewError(api.ReasonInvalidArguments, err.Error()+". No proposal was created.")
}

// sameRepositoryChange finds a proposal that is open, or that a person
// declined, and asks for what draft asks for. It compares the changes, not the
// specs: the entry's index in the patch moves as entries come and go.
func (d Deps) sameRepositoryChange(ctx context.Context, draft *v1alpha1.SREProposal) (*duplicate, error) {
	want, ok := proposal.RepositoryOf(draft)
	if !ok {
		return nil, errors.New("the proposal built is not a repository proposal")
	}
	var list v1alpha1.SREProposalList
	if err := d.Cluster.List(ctx, &list, client.InNamespace(d.Namespace)); err != nil {
		return nil, err
	}
	return oldestBlocking(list.Items, d.Expiry, d.now(), func(p *v1alpha1.SREProposal) bool {
		got, ok := proposal.RepositoryOf(p)
		return ok && reflect.DeepEqual(got, want)
	}), nil
}

var sreConfigKind = v1alpha1.GroupVersion.WithKind("SREConfig")

// markNote tells the model who else writes the SREConfig, which its role can't
// read.
func markNote(live *v1alpha1.SREConfig, repository string) []string {
	owner, ok := ownership.Of(live, sreConfigKind)
	if !ok {
		return nil
	}
	effect := "remove this entry"
	if slices.ContainsFunc(live.Spec.Repositories, func(r v1alpha1.Repository) bool { return r.Name == repository }) {
		effect = "undo this change"
	}
	return []string{fmt.Sprintf("%s deploys SREConfig/default from git, so a sync may %s.", owner, effect)}
}
