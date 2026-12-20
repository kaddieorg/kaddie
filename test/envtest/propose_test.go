//go:build envtest

package envtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

const proposeRole = "kaddie-agent-propose"

// grantPropose is the chart's Role kaddie-agent-propose and its RoleBinding
// to kaddie-tools (base §5.1): create on sreproposals in kaddie-system.
func grantPropose(t *testing.T) *rbacv1.RoleBinding {
	t.Helper()
	upsert(t, &rbacv1.Role{
		ObjectMeta: metav1.ObjectMeta{Name: proposeRole, Namespace: systemNamespace},
		Rules:      []rbacv1.PolicyRule{{APIGroups: []string{"kaddie.org"}, Resources: []string{"sreproposals"}, Verbs: []string{"create"}}},
	}, nil)
	rb := &rbacv1.RoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: proposeRole, Namespace: systemNamespace},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "Role", Name: proposeRole},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: "kaddie-tools", Namespace: systemNamespace}},
	}
	upsert(t, rb, nil)
	return rb
}

// proposeRig is a running kaddie-tools that may create proposals, and the IDs
// of this test, so proposals of other tests never count as this one's.
type proposeRig struct {
	*toolsRig
	ids api.IDs
}

func newProposeRig(t *testing.T, tag string) *proposeRig {
	t.Helper()
	grantPropose(t)
	return &proposeRig{toolsRig: newToolsRig(t), ids: api.IDs{Session: "ses-" + tag, Run: "run-" + tag}}
}

func (r *proposeRig) call(tool, args string) (api.CallResult, *api.Error) {
	res, err := r.client.Call(ctx, r.ids, tool, json.RawMessage(args))
	if e := (*api.Error)(nil); errors.As(err, &e) {
		return res, e
	}
	if err != nil {
		panic(fmt.Sprintf("transport failure: %v", err))
	}
	return res, nil
}

func (r *proposeRig) propose(t *testing.T, args string) (api.ProposalCreated, *api.Error) {
	t.Helper()
	res, e := r.call("propose", args)
	if e != nil {
		return api.ProposalCreated{}, e
	}
	if res.ContentType != api.ContentTypeProposalCreated {
		t.Fatalf("content type %q", res.ContentType)
	}
	var pc api.ProposalCreated
	if err := json.Unmarshal([]byte(res.Content), &pc); err != nil {
		t.Fatalf("not a ProposalCreated: %v\n%s", err, res.Content)
	}
	return pc, nil
}

func (r *proposeRig) mustPropose(t *testing.T, args string) api.ProposalCreated {
	t.Helper()
	pc, e := r.propose(t, args)
	if e != nil {
		t.Fatalf("propose: %v", e)
	}
	return pc
}

// mine lists, as the cluster admin (kubectl), the proposals this test's run
// created.
func (r *proposeRig) mine(t *testing.T) []v1.SREProposal {
	t.Helper()
	var list v1.SREProposalList
	if err := k8s.List(ctx, &list, client.InNamespace(systemNamespace)); err != nil {
		t.Fatal(err)
	}
	var out []v1.SREProposal
	for _, p := range list.Items {
		if p.Spec.RunID == r.ids.Run {
			out = append(out, p)
		}
	}
	return out
}

func deployArgs(namespace, justification string, extra string) string {
	return fmt.Sprintf(`{"requests":[{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","subresource":"scale","namespace":%q,"name":"api","patchType":"application/merge-patch+json","body":"{\"spec\":{\"replicas\":3}}"}],"justification":%q%s}`,
		namespace, justification, extra)
}

func errorFindings(t *testing.T, e *api.Error) []string {
	t.Helper()
	raw, _ := e.Details["findings"].([]any)
	var out []string
	for _, f := range raw {
		m := f.(map[string]any)
		out = append(out, fmt.Sprintf("%v@%v", m["reason"], m["request"]))
	}
	return out
}

// T34 and T12, kaddie-tools part, through the real server and API server.
func TestTools_T34_T12_FlaggedDraftsAreCreatedOnlyWithAnExplanation(t *testing.T) {
	r := newProposeRig(t, "t34")
	placeholder := func(explanation string) string {
		return `{"requests":[{"verb":"patch","apiVersion":"v1","resource":"configmaps","namespace":"t34-ns","name":"app","patchType":"application/merge-patch+json",` +
			`"body":"{\"data\":{\"dsn\":\"postgres://app:<redacted:uri-password:ab12cd34>@db:5432/orders\"}}"}],"justification":"restore the old dsn"` + explanation + `}`
	}
	secret := func(explanation string) string {
		return `{"requests":[{"verb":"create","apiVersion":"v1","resource":"secrets","namespace":"t34-ns","body":"{\"metadata\":{\"name\":\"db\"}}"}],"justification":"a new credential"` + explanation + `}`
	}

	for name, draft := range map[string]func(string) string{"a placeholder": placeholder, "a protection match": secret} {
		_, e := r.propose(t, draft(""))
		if e == nil || e.Reason != api.ReasonRiskExplanationRequired {
			t.Fatalf("%s without an explanation: %v, want RiskExplanationRequired", name, e)
		}
		if got := errorFindings(t, e); len(got) != 1 {
			t.Errorf("%s: findings %v", name, got)
		}
		if strings.Contains(e.Message, "ab12cd34") {
			t.Errorf("%s: the refusal echoes the body: %s", name, e.Message)
		}
	}
	if n := len(r.mine(t)); n != 0 {
		t.Fatalf("%d proposals exist after refusals", n)
	}

	pc := r.mustPropose(t, placeholder(`,"riskExplanation":"RedactedPlaceholder: the DSN exists only in that Secret; a restart would not restore it."`))
	r.mustPropose(t, secret(`,"riskExplanation":"Secret: the service needs a credential that no existing Secret holds."`))
	mine := r.mine(t)
	if len(mine) != 2 {
		t.Fatalf("%d proposals, want 2", len(mine))
	}
	var created *v1.SREProposal
	for i := range mine {
		if mine[i].Name == pc.Name {
			created = &mine[i]
		}
	}
	if created == nil || !strings.HasPrefix(created.Name, "proposal-") || string(created.UID) != pc.UID || pc.UID == "" {
		t.Fatalf("created = %+v, result = %+v", created, pc)
	}
	if !strings.Contains(created.Spec.RiskExplanation, "RedactedPlaceholder") || !strings.Contains(created.Spec.API.Requests[0].Body, "<redacted:") {
		t.Errorf("spec = %+v", created.Spec)
	}
	if !strings.Contains(string(pc.Spec), "<redacted:") {
		t.Errorf("the result's spec lost the text as submitted: %s", pc.Spec)
	}

	r.mustPropose(t, deployArgs("t34-ns", "scale up", ""))
	if n := len(r.mine(t)); n != 3 {
		t.Errorf("an unflagged draft: %d proposals, want 3", n)
	}
}

func TestTools_IDsComeFromTheHeaders(t *testing.T) {
	r := newProposeRig(t, "ids")
	pc := r.mustPropose(t, deployArgs("ids-ns", "scale", ""))
	var spec v1.SREProposalSpec
	if err := json.Unmarshal(pc.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	mine := r.mine(t)
	if len(mine) != 1 || mine[0].Spec.SessionID != r.ids.Session || mine[0].Spec.RunID != r.ids.Run || spec.SessionID != r.ids.Session || spec.RunID != r.ids.Run {
		t.Errorf("stored %+v, result spec %+v", mine, spec)
	}
	_, e := r.call("propose", deployArgs("ids-ns", "again", `,"sessionId":"ses-forged","runId":"run-forged"`))
	if e == nil || e.Reason != api.ReasonInvalidArguments {
		t.Errorf("forged IDs in the arguments: %v, want InvalidArguments", e)
	}
}

func TestTools_DuplicatesOpenAndDeclinedAreRefusedOutcomesAreNot(t *testing.T) {
	r := newProposeRig(t, "dup")
	first := r.mustPropose(t, deployArgs("dup-ns", "scale", ""))
	_, e := r.propose(t, deployArgs("dup-ns", "other words entirely", ""))
	if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != first.Name {
		t.Fatalf("an open duplicate: %v, want Duplicate of %s", e, first.Name)
	}
	if n := len(r.mine(t)); n != 1 {
		t.Fatalf("%d proposals", n)
	}

	setOutcome := func(name, phase string) {
		t.Helper()
		var p v1.SREProposal
		if err := k8s.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: name}, &p); err != nil {
			t.Fatal(err)
		}
		p.Status.Execution = &v1.ExecutionStatus{Phase: v1.ExecutionPhase(phase), ActedBy: "alice@example.com"}
		if err := k8s.Status().Update(ctx, &p); err != nil {
			t.Fatal(err)
		}
	}
	setOutcome(first.Name, "Dismissed")
	if _, e := r.propose(t, deployArgs("dup-ns", "scale", "")); e == nil || e.Reason != api.ReasonDuplicate || e.Details["state"] != "Dismissed" {
		t.Fatalf("a declined duplicate: %v, want Duplicate (Dismissed)", e)
	}

	// An execution is not a refusal by a human: the same change may be proposed again.
	other := r.mustPropose(t, deployArgs("dup2-ns", "scale", ""))
	setOutcome(other.Name, "Executed")
	again := r.mustPropose(t, deployArgs("dup2-ns", "scale", ""))
	if again.Name == other.Name {
		t.Error("the redraft after an execution is the executed proposal")
	}
	failed := r.mustPropose(t, deployArgs("dup3-ns", "scale", ""))
	setOutcome(failed.Name, "Failed")
	r.mustPropose(t, deployArgs("dup3-ns", "scale", ""))

	// A Git proposal kaddie-git-writer couldn't push has an outcome of its own
	// that blocks nothing.
	sha := strings.Repeat("a", 40)
	git := &v1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "proposal-", Namespace: systemNamespace},
		Spec: v1.SREProposalSpec{Type: v1.ProposalTypeGit, Justification: "j", RunID: r.ids.Run,
			Git: &v1.GitProposal{Repository: "infra", BaseSHA: sha, Edits: []v1.GitEdit{{Path: "a.yaml", Operation: v1.EditOperation("Delete")}}}},
	}
	if err := k8s.Create(ctx, git); err != nil {
		t.Fatal(err)
	}
	git.Status.Approval = &v1.ApprovalStatus{Phase: v1.ApprovalPhaseReadyForPR, ActedBy: "bob@example.com"}
	git.Status.PushFailure = &v1.PushFailure{Reason: "EditsDontApply"}
	if err := k8s.Status().Update(ctx, git); err != nil {
		t.Fatal(err)
	}
	res, e := r.call("get_proposal", fmt.Sprintf(`{"name":%q}`, git.Name))
	if e != nil || !strings.Contains(res.Content, `"outcome":"PushFailed"`) {
		t.Errorf("get_proposal of a push-failed Git proposal: %v %s", e, res.Content)
	}
}

// T29 and T30, kaddie-tools part, and T44.
func TestTools_T29_T30_HaltedOrMissingSREConfigCreatesNoProposal(t *testing.T) {
	r := newProposeRig(t, "halt")
	r.mustPropose(t, deployArgs("halt-ns", "scale", ""))

	setMode(t, v1.ModeHalted)
	if _, e := r.propose(t, deployArgs("halt-ns", "scale 2", "")); e == nil || e.Reason != api.ReasonHalted {
		t.Errorf("Halted: %v, want Halted", e)
	}
	deleteSREConfig(t)
	if _, e := r.propose(t, deployArgs("halt-ns", "scale 3", "")); e == nil || e.Reason != api.ReasonHalted {
		t.Errorf("SREConfig missing: %v, want Halted", e)
	}
	if n := len(r.mine(t)); n != 1 {
		t.Errorf("%d proposals, want only the one made while Enabled", n)
	}

	setMode(t, v1.ModeExecutionPaused)
	r.waitMode(t, "ExecutionPaused")
	r.mustPropose(t, deployArgs("halt2-ns", "the agent may still propose while execution is paused", ""))
}

func TestTools_T44_APIDisabledCreatesNoApiProposalExceptTheReadRolePatch(t *testing.T) {
	r := newProposeRig(t, "apioff")
	setMode(t, v1.ModeEnabled)
	var cfg v1.SREConfig
	if err := k8s.Get(ctx, client.ObjectKey{Name: v1.SREConfigName}, &cfg); err != nil {
		t.Fatal(err)
	}
	off := false
	cfg.Spec.API.Enabled = &off
	if err := k8s.Update(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		var cur v1.SREConfig
		if k8s.Get(ctx, client.ObjectKey{Name: v1.SREConfigName}, &cur) == nil {
			on := true
			cur.Spec.API.Enabled = &on
			_ = k8s.Update(ctx, &cur)
		}
	})

	if _, e := r.propose(t, deployArgs("apioff-ns", "scale", "")); e == nil || e.Reason != api.ReasonAPIProposalsDisabled {
		t.Fatalf("an ordinary proposal: %v, want ApiProposalsDisabled", e)
	}
	if n := len(r.mine(t)); n != 0 {
		t.Fatalf("%d proposals while api.enabled is false", n)
	}
	read := `{"requests":[{"verb":"patch","apiVersion":"rbac.authorization.k8s.io/v1","resource":"clusterroles","name":"kaddie-agent-read","patchType":"application/json-patch+json",` +
		`"body":"[{\"op\":\"add\",\"path\":\"/rules/-\",\"value\":{\"apiGroups\":[\"cert-manager.io\"],\"resources\":[\"certificates\"],\"verbs\":[\"get\",\"list\",\"watch\"]}}]"}],"justification":"read certificates"}`
	r.mustPropose(t, read)
	if mine := r.mine(t); len(mine) != 1 || mine[0].Spec.API.Requests[0].Name != "kaddie-agent-read" {
		t.Errorf("proposals = %+v, want the read-role patch only", mine)
	}
	twoRequests := strings.Replace(read, `}],"justification"`, `},{"verb":"delete","apiVersion":"v1","resource":"pods","namespace":"a","name":"x"}],"justification"`, 1)
	if _, e := r.propose(t, twoRequests); e == nil || e.Reason != api.ReasonAPIProposalsDisabled {
		t.Errorf("the read patch with another request: %v, want ApiProposalsDisabled", e)
	}
}

func TestTools_APIServerRejectionAndTheProposeBindingAreReportedAtOnce(t *testing.T) {
	grantPropose(t)
	long := strings.Repeat("s", 70)
	r := &proposeRig{toolsRig: newToolsRig(t), ids: api.IDs{Session: long, Run: "run-reject"}}
	if _, e := r.propose(t, deployArgs("rej-ns", "scale", "")); e == nil || e.Reason != api.ReasonRejected {
		t.Fatalf("a session ID over the CRD's 64 characters: %v, want Rejected", e)
	} else if !strings.Contains(e.Message, "sessionId") {
		t.Errorf("the rejection doesn't say why: %q", e.Message)
	}

	// Break-glass L2: deleting the RoleBinding stops all proposing, and
	// nothing else.
	r.ids = api.IDs{Session: "ses-l2", Run: "run-l2"}
	if err := k8s.Delete(ctx, grantPropose(t)); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { grantPropose(t) })
	eventually(t, "the binding is gone", func() error {
		_, e := r.propose(t, deployArgs("l2-ns", "scale", ""))
		if e == nil || e.Reason != api.ReasonRejected {
			return fmt.Errorf("got %w", e)
		}
		return nil
	})
	if n := len(r.mine(t)); n != 0 {
		t.Errorf("%d proposals without the binding", n)
	}
	if _, e := r.call("list_api_resources", `{}`); e != nil {
		t.Errorf("reads stopped with the binding: %v", e)
	}
}

func TestTools_GetProposalAndTheHarnessListSeeWhatProposeCreated(t *testing.T) {
	r := newProposeRig(t, "get")
	pc := r.mustPropose(t, strings.TrimSuffix(deployArgs("get-ns", "scale up the api", ""), "}")+
		`,"evidence":[{"apiGroup":"apps","kind":"Deployment","namespace":"get-ns","name":"api"}]}`)

	res, e := r.call("get_proposal", fmt.Sprintf(`{"name":%q}`, pc.Name))
	if e != nil {
		t.Fatal(e)
	}
	var got struct {
		Outcome  string
		Proposal struct{ Metadata, Spec map[string]any }
	}
	if err := json.Unmarshal([]byte(res.Content), &got); err != nil {
		t.Fatal(err)
	}
	if got.Outcome != "Open" || got.Proposal.Metadata["uid"] != pc.UID || got.Proposal.Spec["justification"] != "scale up the api" {
		t.Errorf("get_proposal = %s", res.Content)
	}
	if fmt.Sprint(res.Namespaces) != "[get-ns]" {
		t.Errorf("attribution = %+v", res.Attribution)
	}
	if _, e := r.call("get_proposal", `{"name":"proposal-nonesuch"}`); e == nil || e.Reason != api.ReasonNotFound {
		t.Errorf("an absent proposal: %v, want NotFound", e)
	}

	// The agent's reconciliation lists by run (harness §4.7.2): uid, time and
	// the spec with its evidence come back.
	eventually(t, "the run's proposal is listed", func() error {
		list, err := r.client.RunProposals(ctx, r.ids)
		if err != nil {
			return err
		}
		if len(list.Items) != 1 {
			return fmt.Errorf("%d items", len(list.Items))
		}
		v := list.Items[0]
		var spec v1.SREProposalSpec
		if err := json.Unmarshal(v.Spec, &spec); err != nil {
			return err
		}
		if v.Name != pc.Name || v.UID != pc.UID || v.CreationTimestamp.IsZero() || len(spec.Evidence) != 1 || spec.Evidence[0].Name != "api" || spec.RunID != r.ids.Run {
			return fmt.Errorf("view = %+v, spec = %s", v, v.Spec)
		}
		return nil
	})
}
