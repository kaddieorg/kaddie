package propose_test

import (
	"context"
	"fmt"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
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

var clusterTypes = fakeTypes{
	{Group: "", Version: "v1", Resource: "pods", Kind: "Pod", Namespaced: true, Status: discovery.Readable},
	{Group: "", Version: "v1", Resource: "configmaps", Kind: "ConfigMap", Namespaced: true, Status: discovery.Readable},
	{Group: "apps", Version: "v1", Resource: "replicasets", Kind: "ReplicaSet", Namespaced: true, Status: discovery.Readable},
	{Group: "apps", Version: "v1", Resource: "deployments", Kind: "Deployment", Namespaced: true, Status: discovery.Readable},
	{Group: "", Resource: "secrets", Kind: "Secret", Status: discovery.TypeOnly},
	{Group: "cert-manager.io", Resource: "certificates", Kind: "Certificate", Status: discovery.TypeOnly},
	{Group: "widgets.example.com", Resource: "widgets", Kind: "Widget", Status: discovery.ReadProposed},
}

func readRequest(group, resource string) v1alpha1.RequestFields {
	return v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbPatch, APIVersion: "rbac.authorization.k8s.io/v1", Resource: "clusterroles", Name: "kaddie-agent-read",
		PatchType: v1alpha1.PatchTypeJSONPatch,
		Body:      fmt.Sprintf(`[{"op":"add","path":"/rules/-","value":{"apiGroups":[%q],"resources":[%q],"verbs":["get","list","watch"]}}]`, group, resource)}
}

func (r *rig) proposeRead(group, resource string) (api.ProposalCreated, *api.Error) {
	r.t.Helper()
	return r.propose(proposeArgs("", readRequest(group, resource)))
}

// TestT24_AReadRequestCreatesTheOneRulePatch: the stored proposal's only
// request is the patch as sent, with the model's justification
// and the session and run from the call's headers.
func TestT24_AReadRequestCreatesTheOneRulePatch(t *testing.T) {
	r := newRig(t)
	pc, e := r.proposeRead("cert-manager.io", "certificates")
	if e != nil {
		t.Fatalf("propose: %v", e)
	}
	stored := r.stored()
	if len(stored) != 1 || stored[0].Name != pc.Name {
		t.Fatalf("stored = %d proposals, want the one created", len(stored))
	}
	p := stored[0]
	want := v1alpha1.APIRequest{RequestFields: readRequest("cert-manager.io", "certificates")}
	if p.Spec.Type != v1alpha1.ProposalTypeAPI || len(p.Spec.API.Requests) != 1 || p.Spec.API.Requests[0] != want {
		t.Errorf("requests = %+v, want only %+v", p.Spec.API, want)
	}
	if p.Spec.SessionID != "ses_hdr" || p.Spec.RunID != "run_hdr" || p.Spec.Justification != "the api is out of capacity" || p.Spec.RiskExplanation != "" {
		t.Errorf("spec = %+v", p.Spec)
	}
	if p.Labels[propose.LabelContentHash] == "" {
		t.Error("no content-hash label")
	}
	if pc.HighRiskReason != "" {
		t.Errorf("flagged %s, want no finding", pc.HighRiskReason)
	}
}

// TestT26_ReadRequestRefusals: an already readable type and a type discovery
// doesn't report are refused. A type the read-role rule forbids is no read
// request: like any patch of the role that breaks the rule, it needs a
// riskExplanation.
func TestT26_ReadRequestRefusals(t *testing.T) {
	for _, tt := range []struct {
		name, group, resource, reason, want string
	}{
		{"readable", "", "pods", api.ReasonReadAlreadyGranted, "already readable"},
		{"secrets", "", "secrets", api.ReasonRiskExplanationRequired, "ReadRoleRule"},
		{"RBAC", "rbac.authorization.k8s.io", "roles", api.ReasonRiskExplanationRequired, "ReadRoleRule"},
		{"a kaddie.org type", "kaddie.org", "sretriggers", api.ReasonRiskExplanationRequired, "ReadRoleRule"},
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

	r := newRig(t)
	_, e := r.propose(proposeArgs("", readRequest("cert-manager.io", "certificates"), readRequest("", "pods")))
	if e == nil || e.Reason != api.ReasonReadAlreadyGranted || !strings.Contains(e.Message, "pods") {
		t.Errorf("a readable type beside another: %v, want ReadAlreadyGranted naming it", e)
	}
	r.wantNothingCreated()
}

// Only the exact rule of a read request gets a read request's checks.
func TestAnotherPatchOfTheReadRoleIsCheckedLikeAnyOther(t *testing.T) {
	r := newRig(t)
	narrower := readRequest("", "pods")
	narrower.Body = `[{"op":"add","path":"/rules/-","value":{"apiGroups":[""],"resources":["pods"],"verbs":["get"]}}]`
	r.mustPropose(proposeArgs("", narrower))

	write := narrower
	write.Body = `[{"op":"add","path":"/rules/-","value":{"apiGroups":[""],"resources":["pods"],"verbs":["delete"]}}]`
	if _, e := r.propose(proposeArgs("", write)); e == nil || e.Reason != api.ReasonRiskExplanationRequired {
		t.Errorf("a write verb: %v, want RiskExplanationRequired", e)
	}
	if n := len(r.stored()); n != 1 {
		t.Errorf("%d proposals, want 1", n)
	}
}

// TestT47_AnOpenReadProposalIsReturned: asking again for a type with an open
// read proposal returns that proposal, also when its bytes differ or when
// either asks for more types.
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

	_, e = r.propose(proposeArgs("", readRequest("widgets.example.com", "widgets"), readRequest("cert-manager.io", "certificates")))
	if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != first.Name {
		t.Fatalf("beside another type: %+v, want Duplicate naming %s", e, first.Name)
	}

	r = newRig(t)
	both := r.mustPropose(proposeArgs("", readRequest("widgets.example.com", "widgets"), readRequest("cert-manager.io", "certificates")))
	_, e = r.proposeRead("cert-manager.io", "certificates")
	if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != both.Name {
		t.Fatalf("a type of an open proposal for two: %+v, want Duplicate naming %s", e, both.Name)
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
	for _, args := range []string{
		proposeArgs("", readRequest("cert-manager.io", "certificates")),
		proposeArgs("", readRequest("cert-manager.io", "certificates"), readRequest("widgets.example.com", "widgets")),
	} {
		_, e = r.callAs("propose", "ses_hdr", "run_later", args)
		if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != first.Name || e.Details["state"] != "Dismissed" || !strings.Contains(e.Message, "declined") {
			t.Fatalf("after dismissal: %+v, want a declined Duplicate", e)
		}
	}

	setPhase("Executed")
	if _, e := r.proposeRead("cert-manager.io", "certificates"); e != nil {
		t.Fatalf("after execution: %v, want a new proposal", e)
	}
}

func TestAReadRequestIsRefusedWhileHalted(t *testing.T) {
	r := newRig(t, withMode(v1alpha1.ModeHalted))
	if _, e := r.proposeRead("cert-manager.io", "certificates"); e == nil || e.Reason != api.ReasonHalted {
		t.Errorf("halted: %v, want Halted", e)
	}
	r.wantNothingCreated()
}

func TestAReadRequestBeforeDiscoveryIsReady(t *testing.T) {
	r := newRig(t, withTypes(fakeTypes(nil)))
	if _, e := r.proposeRead("cert-manager.io", "certificates"); e == nil || e.Reason != api.ReasonSourceUnavailable {
		t.Fatalf("err = %v, want SourceUnavailable", e)
	}
	r.wantNothingCreated()
}
