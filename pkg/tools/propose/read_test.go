package propose_test

import (
	"context"
	"encoding/json"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
	"github.com/kaddieorg/kaddie/pkg/tools/propose"
)

type fakeTypes []discovery.Type

func (f fakeTypes) Snapshot() *discovery.Snapshot {
	if f == nil {
		return nil
	}
	return &discovery.Snapshot{Types: f}
}

// clusterTypes is what discovery reports in the rig: pods are readable,
// certificates are type-only, and widgets have an open read proposal.
var clusterTypes = fakeTypes{
	{Group: "", Resource: "pods", Kind: "Pod", Status: discovery.Readable},
	{Group: "", Resource: "secrets", Kind: "Secret", Status: discovery.TypeOnly},
	{Group: "cert-manager.io", Resource: "certificates", Kind: "Certificate", Status: discovery.TypeOnly},
	{Group: "widgets.example.com", Resource: "widgets", Kind: "Widget", Status: discovery.ReadProposed},
}

func readArgs(group, resource string) string {
	b, _ := json.Marshal(map[string]string{"group": group, "resource": resource, "justification": "the ingress certificate may have expired"})
	return string(b)
}

func (r *rig) proposeRead(group, resource string) (api.ProposalCreated, *api.Error) {
	r.t.Helper()
	res, e := r.call("propose_read", readArgs(group, resource))
	if e != nil {
		return api.ProposalCreated{}, e
	}
	var pc api.ProposalCreated
	if err := json.Unmarshal([]byte(res.Content), &pc); err != nil {
		r.t.Fatalf("result is not a ProposalCreated: %v\n%s", err, res.Content)
	}
	return pc, nil
}

// TestT24_ProposeReadCreatesTheOneRulePatch: the stored proposal's only
// request is the patch pkg/proposal builds, with the model's justification
// and the session and run from the call's headers.
func TestT24_ProposeReadCreatesTheOneRulePatch(t *testing.T) {
	r := newRig(t)
	pc, e := r.proposeRead("cert-manager.io", "certificates")
	if e != nil {
		t.Fatalf("propose_read: %v", e)
	}
	stored := r.stored()
	if len(stored) != 1 || stored[0].Name != pc.Name {
		t.Fatalf("stored = %d proposals, want the one created", len(stored))
	}
	p := stored[0]
	want, err := proposal.BuildReadProposal("cert-manager.io", "certificates")
	if err != nil {
		t.Fatal(err)
	}
	if p.Spec.Type != v1alpha1.ProposalTypeAPI || len(p.Spec.API.Requests) != 1 || p.Spec.API.Requests[0] != want {
		t.Errorf("requests = %+v, want only %+v", p.Spec.API, want)
	}
	if p.Spec.SessionID != "ses_hdr" || p.Spec.RunID != "run_hdr" || p.Spec.Justification != "the ingress certificate may have expired" {
		t.Errorf("spec = %+v", p.Spec)
	}
	if typ, ok := proposal.ReadProposalType(&p); !ok || typ != (proposal.ReadType{Group: "cert-manager.io", Resource: "certificates"}) {
		t.Errorf("ReadProposalType = %+v, %v", typ, ok)
	}
	if p.Labels[propose.LabelContentHash] == "" {
		t.Error("no content-hash label")
	}
	if pc.HighRiskReason != "" {
		t.Errorf("flagged %s, want no finding", pc.HighRiskReason)
	}
}

// TestT26_ProposeReadRefusals: an already readable type, a type the
// read-role rule forbids and a type discovery doesn't report are refused,
// and nothing is created.
func TestT26_ProposeReadRefusals(t *testing.T) {
	for _, tt := range []struct {
		name, group, resource, reason, want string
	}{
		{"readable", "", "pods", api.ReasonReadAlreadyGranted, "already readable"},
		{"secrets", "", "secrets", api.ReasonInvalidArguments, "read-role rule forbids"},
		{"RBAC", "rbac.authorization.k8s.io", "roles", api.ReasonInvalidArguments, "RBAC API group"},
		{"a kaddie.org type", "kaddie.org", "sreconfigs", api.ReasonInvalidArguments, "kaddie.org resource"},
		{"unknown", "nope.example.com", "things", api.ReasonInvalidArguments, "reports no type"},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			_, e := r.proposeRead(tt.group, tt.resource)
			if e == nil || e.Reason != tt.reason || !strings.Contains(e.Message, tt.want) {
				t.Fatalf("err = %v, want %s naming %q", e, tt.reason, tt.want)
			}
			r.wantNothingCreated()
		})
	}
}

// TestT47_AnOpenReadProposalIsReturned: asking again for a type with an open
// read proposal returns that proposal, also when its bytes differ from what
// propose_read would build.
func TestT47_AnOpenReadProposalIsReturned(t *testing.T) {
	r := newRig(t)
	first, e := r.proposeRead("cert-manager.io", "certificates")
	if e != nil {
		t.Fatal(e)
	}
	_, e = r.proposeRead("cert-manager.io", "certificates")
	if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != first.Name || e.Details["state"] != "Open" {
		t.Fatalf("second call: %+v, want Duplicate naming %s", e, first.Name)
	}

	variant := existing(t, "proposal-variant", func(p *v1alpha1.SREProposal) {
		p.Spec.API.Requests = []v1alpha1.APIRequest{{RequestFields: v1alpha1.RequestFields{
			Verb: v1alpha1.RequestVerbPatch, APIVersion: "rbac.authorization.k8s.io/v1", Resource: "clusterroles", Name: "kaddie-agent-read",
			PatchType: v1alpha1.PatchTypeJSONPatch,
			Body:      `[{"op":"add","path":"/rules/0","value":{"apiGroups":["widgets.example.com"],"resources":["widgets"],"verbs":["list"]}}]`,
		}}}
	})
	r = newRig(t, withObjects(variant))
	_, e = r.proposeRead("widgets.example.com", "widgets")
	if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != "proposal-variant" {
		t.Fatalf("with a variant open: %+v, want Duplicate naming proposal-variant", e)
	}
	if n := len(r.stored()); n != 1 {
		t.Errorf("%d proposals, want only the variant", n)
	}
}

// TestT47_ADismissedReadProposalIsNotProposedAgain: once a person dismissed a
// read proposal, the same type is refused as declined. An executed one
// blocks nothing: if the rule was later removed by hand, the agent may ask
// again (T28).
func TestT47_ADismissedReadProposalIsNotProposedAgain(t *testing.T) {
	r := newRig(t)
	first, e := r.proposeRead("cert-manager.io", "certificates")
	if e != nil {
		t.Fatal(e)
	}
	setPhase := func(phase string) {
		p := r.stored()[0]
		p.Status.Execution = &v1alpha1.ExecutionStatus{Phase: v1alpha1.ExecutionPhase(phase), ActedBy: "alice@example.com"}
		if err := r.c.Update(context.Background(), &p); err != nil {
			t.Fatal(err)
		}
	}
	setPhase("Dismissed")
	_, e = r.callAs("propose_read", "ses_hdr", "run_later", readArgs("cert-manager.io", "certificates"))
	if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != first.Name || !strings.Contains(e.Message, "declined") {
		t.Fatalf("after dismissal: %+v, want a declined Duplicate", e)
	}

	setPhase("Executed")
	if _, e := r.proposeRead("cert-manager.io", "certificates"); e != nil {
		t.Fatalf("after execution: %v, want a new proposal", e)
	}
}

// TestT44_ProposeReadWorksWithApiProposalsDisabled: api.enabled false never
// stops a read proposal, and Halted stops it like any other.
func TestT44_ProposeReadWorksWithApiProposalsDisabled(t *testing.T) {
	if _, e := newRig(t, withAPIEnabled(false)).proposeRead("cert-manager.io", "certificates"); e != nil {
		t.Errorf("with api.enabled false: %v", e)
	}
	r := newRig(t, withMode(v1alpha1.ModeHalted))
	if _, e := r.proposeRead("cert-manager.io", "certificates"); e == nil || e.Reason != api.ReasonHalted {
		t.Errorf("halted: %v, want Halted", e)
	}
	r.wantNothingCreated()
}

func TestProposeReadBeforeDiscoveryIsReady(t *testing.T) {
	r := newRig(t, withTypes(fakeTypes(nil)))
	if _, e := r.proposeRead("cert-manager.io", "certificates"); e == nil || e.Reason != api.ReasonSourceUnavailable {
		t.Fatalf("err = %v, want SourceUnavailable", e)
	}
	r.wantNothingCreated()
}
