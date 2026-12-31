package propose

import (
	"context"
	"fmt"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/ownership"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/owners"
)

// reconcilerManaged refuses a draft that patches or deletes an object a
// reconciler deploys from git (GitOps §7.4), or returns nil. live is the
// SREConfig as propose read it.
func (d Deps) reconcilerManaged(ctx context.Context, live *v1alpha1.SREConfig, draft *v1alpha1.SREProposal) error {
	lookup := owners.New(d.Dynamic, d.Types)
	var managed []int
	var lines strings.Builder
	for i, r := range draft.Spec.API.Requests {
		if r.Verb == v1alpha1.RequestVerbCreate {
			continue
		}
		var owner ownership.Owner
		var ok bool
		if proposal.TargetsSREConfig(r.RequestFields) {
			owner, ok = ownership.Of(live, sreConfigKind)
		} else {
			owner, ok = lookup.OfTarget(ctx, r.RequestFields)
		}
		if !ok {
			continue
		}
		managed = append(managed, i)
		object := r.Name
		if r.Namespace != "" {
			object = r.Namespace + "/" + r.Name
		}
		fmt.Fprintf(&lines, "- request %d (%s %s %s): %s\n", i, r.Verb, r.Resource, object, owner)
	}
	if len(managed) == 0 {
		return nil
	}
	e := api.NewError(api.ReasonReconcilerManaged, "a reconciler deploys these objects, or the objects that own them, from git, and would undo the change at its next sync:\n"+
		lines.String()+
		"No proposal was created, and a riskExplanation doesn't change that. Make the change in git with propose_git: "+
		"read the owning application to find its repository and path, and match them against the repositories and deploy paths in spec.repositories of SREConfig/default, which get_resource reads. "+
		"If no registered repository matches, tell the user or propose to register it. "+
		"Requests not listed here can be proposed without the others.")
	e.Details = map[string]any{"requests": managed}
	return e
}

// readRoleManaged refuses a read request for types while a reconciler deploys
// the ClusterRole kaddie-agent-read (GitOps §13.4), or returns nil.
func (d Deps) readRoleManaged(ctx context.Context, types []proposal.ReadType) error {
	owner, ok := owners.New(d.Dynamic, d.Types).OfReadRole(ctx)
	if !ok {
		return nil
	}
	entries := make([]string, len(types))
	for i, typ := range types {
		entries[i] = fmt.Sprintf("{group: %q, resource: %q}", typ.Group, typ.Resource)
	}
	return api.NewError(api.ReasonReconcilerManaged, fmt.Sprintf("%s deploys the ClusterRole %s from git and would undo a patch of it at its next sync. No proposal was created. "+
		"With propose_git, add %s to agentRead.extraResources in the values it deploys the kaddie chart with. "+
		"If no registered repository holds those values, tell the user or propose to register it.",
		owner, proposal.AgentReadRole, strings.Join(entries, " and ")))
}
