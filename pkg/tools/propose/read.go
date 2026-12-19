package propose

import (
	"context"
	"encoding/json"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
)

// Types is discovery's view of the cluster's API types, which says whether
// the agent can already read one.
type Types interface {
	Snapshot() *discovery.Snapshot
}

const proposeReadDescription = "Ask a person to let you read one API type that list_api_resources reports as type-only. " +
	"Give its group (empty for the core group), its plural resource name, and in `justification` why the investigation needs it. " +
	"kaddie-tools builds the proposal itself: one patch adding a get, list and watch rule for that type to the kaddie-agent-read ClusterRole. " +
	"Nothing changes until a person executes it; once they do, the type becomes readable without a restart. " +
	"Refused for a type that is already readable, one an open read proposal already names (you get that proposal's name), " +
	"one a person declined, and types the read-role rule forbids: Secrets, RBAC, service account tokens, exec, attach, portforward " +
	"and proxy subresources, and kaddie.org types other than sreproposals. Read proposals have their own budget."

func proposeReadTool(d Deps) catalog.Builtin {
	return catalog.Builtin{
		Def: api.ToolDef{
			WireName:    "propose_read",
			Description: proposeReadDescription,
			InputSchema: json.RawMessage(`{"type":"object","additionalProperties":false,"properties":{` +
				`"group":{"type":"string","maxLength":253,"pattern":"^(` + dnsLabel + `(\\.` + dnsLabel + `)*)?$","description":"API group; empty for the core group"},` +
				`"resource":{"type":"string","minLength":1,"maxLength":253,"pattern":"` + segmentPattern + `","description":"plural resource name, as list_api_resources gives it"},` +
				`"justification":{"type":"string","minLength":1,"maxLength":4000,"description":"Plain text: why the investigation needs to read this type."}},` +
				`"required":["group","resource","justification"]}`),
		},
		Handle: d.proposeRead,
	}
}

type proposeReadArgs struct {
	Group         string `json:"group"`
	Resource      string `json:"resource"`
	Justification string `json:"justification"`
}

// proposeRead serves propose_read (base §5.4.3, §10.2) in cluster ownership
// mode: pkg/proposal builds the one-rule patch, then the call runs the same
// steps as propose, with three refusals of its own before the create: a type
// discovery doesn't report, a type the agent can already read, and a type an
// open read proposal already names.
func (d Deps) proposeRead(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a proposeReadArgs
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	typ := proposal.ReadType{Group: a.Group, Resource: a.Resource}
	req, err := proposal.BuildReadProposal(a.Group, a.Resource)
	if err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, err.Error()+". No read proposal was created.")
	}
	spec := v1alpha1.SREProposalSpec{
		Type:          v1alpha1.ProposalTypeAPI,
		API:           &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{req}},
		Justification: a.Justification,
		SessionID:     c.Session,
		RunID:         c.Run,
	}
	draft := &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Namespace: d.Namespace}, Spec: spec}
	if err := d.preCheck(ctx, draft); err != nil {
		return catalog.Result{}, err
	}
	if err := d.checkTypeOnly(typ); err != nil {
		return catalog.Result{}, err
	}
	open, err := d.openReadProposal(ctx, typ)
	if err != nil {
		return catalog.Result{}, fmt.Errorf("open read proposals: %w", err)
	}
	if open != "" {
		e := api.NewError(api.ReasonDuplicate, fmt.Sprintf("a read proposal for %s is already open: %s. A person decides on it; don't ask again.", typ, open))
		e.Details = map[string]any{"existing": open, "state": string(StateOpen)}
		return catalog.Result{}, e
	}
	if findings := proposal.EvaluateStatic(draft, d.Schemas); len(findings) > 0 {
		return catalog.Result{}, fmt.Errorf("the read proposal built for %s has findings %v", typ, findings)
	}
	return d.create(ctx, spec, nil)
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

// openReadProposal names the oldest open proposal that asks for typ the way a
// read proposal does, whatever its exact bytes. The content-hash duplicate
// check that follows catches only identical ones.
func (d Deps) openReadProposal(ctx context.Context, typ proposal.ReadType) (string, error) {
	var list v1alpha1.SREProposalList
	if err := d.Cluster.List(ctx, &list, client.InNamespace(d.Namespace)); err != nil {
		return "", err
	}
	var found *v1alpha1.SREProposal
	for i := range list.Items {
		p := &list.Items[i]
		if got, ok := proposal.ReadProposalType(p); !ok || got != typ || StateOf(p, d.Expiry, d.now()) != StateOpen {
			continue
		}
		if found == nil || p.CreationTimestamp.Before(&found.CreationTimestamp) ||
			p.CreationTimestamp.Equal(&found.CreationTimestamp) && p.Name < found.Name {
			found = p
		}
	}
	if found == nil {
		return "", nil
	}
	return found.Name, nil
}
