package propose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/ownership"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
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

// repositoryBodies are the bodies of the two repository requests, for messages.
const repositoryBodies = `To register: [{"op":"add","path":"/spec/repositories/-","value":{"name":"NAME","url":"URL","targetBranch":"BRANCH","deployPaths":[]}}]. ` +
	`To set the deploy paths: [{"op":"test","path":"/spec/repositories/N/name","value":"NAME"},{"op":"replace","path":"/spec/repositories/N/deployPaths","value":[]}].`

// checkRepository refuses a repository request that a person couldn't use
// (GitOps §13.5), or returns the patch that carries change out on live. A
// reconciler's mark on SREConfig/default is no refusal: markNote names it.
func (d Deps) checkRepository(ctx context.Context, live *v1alpha1.SREConfig, draft *v1alpha1.SREProposal, change proposal.RepositoryChange, findings []proposal.Finding) (*v1alpha1.APIProposal, error) {
	var want v1alpha1.Repository
	if change.Add != nil {
		want = *change.Add
	} else {
		i := slices.IndexFunc(live.Spec.Repositories, func(r v1alpha1.Repository) bool { return r.Name == change.Name })
		if i < 0 {
			return nil, notRegistered(live, draft, change)
		}
		want = live.Spec.Repositories[i]
		want.DeployPaths = change.DeployPaths
	}
	spec, buildErr := proposal.BuildRepositoryProposal(live, want, draft.Spec.Justification)
	if errors.Is(buildErr, proposal.ErrMalformedDeployPath) {
		return nil, repositoryRefusal(buildErr)
	}
	if err := d.Git.CheckURL(want.URL); err != nil {
		return nil, repositoryRefusal(err)
	}
	if !d.Git.HasCredential(want.URL) {
		return nil, api.NewError(api.ReasonNoGitCredential,
			"the Secret "+d.GitCredentialsSecret+" has no key for the URL's host, so the repository couldn't be read. "+
				"A person adds it: ask the user to, and propose again afterwards. No proposal was created.")
	}
	switch {
	case errors.Is(buildErr, proposal.ErrRegisteredDifferently), errors.Is(buildErr, proposal.ErrTargetBranchDiffers),
		errors.Is(buildErr, proposal.ErrAlreadyRegistered):
		return nil, repositoryRefusal(buildErr)
	case buildErr != nil:
		return nil, buildErr
	}
	// A riskExplanation can't justify what is left to flag: text the entry must
	// not hold, such as a redaction placeholder.
	if len(findings) > 0 {
		msg := "the repository entry can't be proposed as given:"
		for _, f := range findings {
			msg += "\n- " + string(f.Reason) + ": " + f.Explanation
		}
		e := api.NewError(api.ReasonInvalidArguments, msg+"\nNo proposal was created. If get_resource showed a redacted value, a person has to edit that entry.")
		e.Details = map[string]any{"findings": findings}
		return nil, e
	}
	if body := spec.API.Requests[0].Body; !slices.Equal(patchPaths(body), patchPaths(draft.Spec.API.Requests[0].Body)) {
		return nil, api.NewError(api.ReasonInvalidArguments, fmt.Sprintf(
			"%q is registered as entry %d of spec.repositories, so this patch doesn't fit. No proposal was created. Send this body instead: %s",
			want.Name, slices.IndexFunc(live.Spec.Repositories, func(r v1alpha1.Repository) bool { return r.Name == want.Name }), body))
	}
	open, err := d.sameRepositoryChange(ctx, change)
	if err != nil {
		return nil, fmt.Errorf("duplicate check: %w", err)
	}
	if open != nil {
		return nil, open.refuse()
	}
	return spec.API, nil
}

// notRegistered refuses new deploy paths for a name that live doesn't hold.
// When the entry at the draft's index has another name, it gives the patch for
// that one.
func notRegistered(live *v1alpha1.SREConfig, draft *v1alpha1.SREProposal, change proposal.RepositoryChange) *api.Error {
	msg := fmt.Sprintf("no repository is registered as %q. No proposal was created. ", change.Name)
	sent := patchPaths(draft.Spec.API.Requests[0].Body)
	for i, r := range live.Spec.Repositories {
		if !slices.Contains(sent, fmt.Sprintf("/spec/repositories/%d/name", i)) {
			continue
		}
		r.DeployPaths = change.DeployPaths
		if spec, err := proposal.BuildRepositoryProposal(live, r, draft.Spec.Justification); err == nil {
			return api.NewError(api.ReasonInvalidArguments, msg+fmt.Sprintf("Entry %d is %q, with the URL %s. If you mean that one, send this body instead: %s",
				i, r.Name, r.URL, spec.API.Requests[0].Body))
		}
	}
	return api.NewError(api.ReasonInvalidArguments, msg+"Read SREConfig/default with get_resource for the entries. "+repositoryBodies)
}

// patchPaths returns the path of each operation of a JSON Patch.
func patchPaths(body string) []string {
	var ops []struct{ Path string }
	_ = json.Unmarshal([]byte(body), &ops)
	paths := make([]string, len(ops))
	for i, op := range ops {
		paths[i] = op.Path
	}
	return paths
}

// otherRepositoryPatch refuses a change of spec.repositories that is not a
// repository request.
func otherRepositoryPatch(findings []proposal.Finding) *api.Error {
	e := api.NewError(api.ReasonInvalidArguments, "a proposal changes spec.repositories of SREConfig/default only with one of two JSON Patches, as its only request. "+
		"No proposal was created, and a riskExplanation doesn't change that. "+repositoryBodies+" Propose any other change on its own. A person removes or renames an entry in SREConfig.")
	e.Details = map[string]any{"findings": findings}
	return e
}

func repositoryRefusal(err error) *api.Error {
	return api.NewError(api.ReasonInvalidArguments, err.Error()+". No proposal was created.")
}

// sameRepositoryChange finds a proposal that is open, or that a person
// declined, and asks for want. It compares the changes, not the specs: the entry's
// index in the patch moves as entries come and go.
func (d Deps) sameRepositoryChange(ctx context.Context, want proposal.RepositoryChange) (*duplicate, error) {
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

// markNote tells the model who else writes the SREConfig.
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
