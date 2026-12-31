package propose

import (
	"context"
	"fmt"
	"slices"

	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/readable"
)

// Types is discovery's view of the cluster's API types, which says whether
// the agent can already read one.
type Types interface {
	readable.Types
	Snapshot() *discovery.Snapshot
}

// readBody is the body of a read request, for messages.
const readBody = `[{"op":"add","path":"/rules/-","value":{"apiGroups":["GROUP"],"resources":["PLURAL"],"verbs":["get","list","watch"]}}]`

// checkRead refuses to ask a person for reads of types (base §5.4.3, §10.2)
// that the agent has, that don't exist, that a reconciler would undo, or that
// were asked for before.
func (d Deps) checkRead(ctx context.Context, types []proposal.ReadType) error {
	for _, typ := range types {
		if err := d.checkTypeOnly(typ); err != nil {
			return err
		}
	}
	if err := d.readRoleManaged(ctx, types); err != nil {
		return err
	}
	return d.askedBefore(ctx, types)
}

func (d Deps) checkTypeOnly(typ proposal.ReadType) error {
	snap := d.Types.Snapshot()
	if snap == nil {
		return api.NewError(api.ReasonSourceUnavailable, "API discovery hasn't finished yet; try again shortly")
	}
	for _, t := range snap.Types {
		if t.Group != typ.Group || t.Resource != typ.Resource {
			continue
		}
		if t.Status == discovery.Readable {
			return api.NewError(api.ReasonReadAlreadyGranted, fmt.Sprintf("%s is already readable: read it with list_resources or get_resource.", typ))
		}
		return nil
	}
	return api.NewError(api.ReasonInvalidArguments, fmt.Sprintf("list_api_resources reports no type %s. Use the group and plural resource name it gives.", typ))
}

// askedBefore refuses a type that a read proposal names which is open or which
// a person declined, whatever else that proposal asks for.
func (d Deps) askedBefore(ctx context.Context, types []proposal.ReadType) error {
	var list v1alpha1.SREProposalList
	if err := d.Cluster.List(ctx, &list, client.InNamespace(d.Namespace)); err != nil {
		return fmt.Errorf("read proposals: %w", err)
	}
	for _, typ := range types {
		found := oldestBlocking(list.Items, d.Expiry, d.now(), func(p *v1alpha1.SREProposal) bool {
			return slices.Contains(proposal.ReadProposalTypes(p), typ)
		})
		if found == nil {
			continue
		}
		msg := fmt.Sprintf("a read proposal for %s is already open: %s. A person decides on it; don't ask again.", typ, found.Name)
		if found.State.declined() {
			msg = fmt.Sprintf("a person declined a read proposal for %s: %s. Don't ask again without new evidence.", typ, found.Name)
		}
		e := api.NewError(api.ReasonDuplicate, msg)
		e.Details = map[string]any{"existing": found.Name, "state": string(found.State)}
		return e
	}
	return nil
}
