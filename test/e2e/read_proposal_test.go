//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"path/filepath"
	"slices"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agenttools "github.com/kaddieorg/kaddie/pkg/agent/tools"
	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

const (
	readTypesRole = "kaddie-e2e-read-types"
	widgets       = e2eCRDPlural
	gadgets       = "gadgets"
)

// TestT24_T26_T47_UT12_UT25_ReadProposals drives propose_read through the
// chart's kaddie-tools with the agent's token and reviews the result in
// kaddie-ui. propose_read creates the one-rule patch of kaddie-agent-read
// (T24) and refuses a type the read-role rule forbids (T26). Executing the
// patch through kaddie-ui as an operator adds that rule, and the type turns
// readable with no restart (T24, UT12). Other RBAC writes, a read-role patch
// beside another request and a write verb in the role are high risk (T26). An
// open read proposal is returned instead of a second one, and a dismissed one
// isn't proposed again, from any session (T47). The read-scope manager's editor
// flags a rule on secrets (UT12), and a viewer without get on the role sees
// what it can (UT25).
func TestT24_T26_T47_UT12_UT25_ReadProposals(t *testing.T) {
	st := installUIStack(t)
	ensureEnabledSREConfig(t)
	for plural, kind := range map[string]string{widgets: "Widget", gadgets: "Gadget"} {
		createTestCRD(t, plural, kind)
		t.Cleanup(func() { deleteTestCRD(t, plural) })
	}
	t.Cleanup(func() { dropAgentReadRules(t, widgets, gadgets) })
	// Escalation prevention: the operator can grant read of only what it reads.
	grantOperatorRead(t, widgets, gadgets)

	tools := newToolsCaller(t, st.caPEM)
	operator := st.operatorToken(t)
	first := api.IDs{Session: "ses-e2e-read-a", Run: "run-e2e-read-a"}
	other := api.IDs{Session: "ses-e2e-read-b", Run: "run-e2e-read-b"}
	proposeRead := func(t *testing.T, ids api.IDs, group, resource string) (api.ProposalCreated, *api.Error) {
		t.Helper()
		res, e := tools.call(t, ids, "propose_read", fmt.Sprintf(`{"group":%q,"resource":%q,"justification":"the alert names this type"}`, group, resource))
		if e != nil {
			return api.ProposalCreated{}, e
		}
		var pc api.ProposalCreated
		if err := json.Unmarshal([]byte(res.Content), &pc); err != nil || res.ContentType != api.ContentTypeProposalCreated {
			t.Fatalf("result %q: %v\n%s", res.ContentType, err, res.Content)
		}
		return pc, nil
	}
	readProposalsFor := func(t *testing.T, resource string) []v1.SREProposal {
		t.Helper()
		var list v1.SREProposalList
		if err := admin.List(ctx, &list, client.InNamespace(systemNamespace)); err != nil {
			t.Fatal(err)
		}
		var out []v1.SREProposal
		for _, p := range list.Items {
			if typ, ok := proposal.ReadProposalType(&p); ok && typ == (proposal.ReadType{Group: e2eCRDGroup, Resource: resource}) {
				out = append(out, p)
			}
		}
		return out
	}
	tools.waitStatus(t, first, widgets, "type-only")
	tools.waitStatus(t, first, gadgets, "type-only")

	t.Run("T26 propose_read refuses a type the read-role rule forbids", func(t *testing.T) {
		if _, e := proposeRead(t, first, "", "secrets"); e == nil || e.Reason != api.ReasonInvalidArguments {
			t.Fatalf("propose_read secrets: %v, want InvalidArguments", e)
		}
		var list v1.SREProposalList
		if err := admin.List(ctx, &list, client.InNamespace(systemNamespace)); err != nil {
			t.Fatal(err)
		}
		for _, p := range list.Items {
			if p.Spec.RunID == first.Run {
				t.Errorf("proposal %s was created", p.Name)
			}
		}
	})

	t.Run("T26 other RBAC writes, a mixed read-role patch and a write verb are high risk", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-read-t26")
		readRole, err := proposal.BuildReadProposal(e2eCRDGroup, widgets)
		if err != nil {
			t.Fatal(err)
		}
		writeVerb := readRole
		writeVerb.Body = fmt.Sprintf(`[{"op":"add","path":"/rules/-","value":{"apiGroups":[%q],"resources":[%q],"verbs":["get","list","watch","create"]}}]`, e2eCRDGroup, widgets)
		otherRole := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "rbac.authorization.k8s.io/v1", Resource: "clusterroles", Name: "view",
			PatchType: v1.PatchTypeMergePatch, Body: `{"metadata":{"labels":{"e2e":"t26"}}}`}}
		for _, c := range []struct {
			name string
			reqs []v1.APIRequest
			want proposal.Reason
		}{
			{"a read-role patch beside another request", []v1.APIRequest{readRole, e2eCMCreate(ns, "beside", "x")}, proposal.RBAC},
			{"a write verb in the role", []v1.APIRequest{writeVerb}, proposal.ReadRoleRule},
			{"a patch of another ClusterRole", []v1.APIRequest{otherRole}, proposal.RBAC},
		} {
			p := createAPIProposal(t, c.reqs...)
			pv := st.preview(t, operator, p.Name)
			if !pv.HighRisk || !slices.ContainsFunc(pv.Reasons, func(f proposal.Finding) bool { return f.Reason == c.want && f.Request == 0 }) {
				t.Errorf("%s: highRisk %v, reasons %+v, want %s on request 0", c.name, pv.HighRisk, pv.Reasons, c.want)
			}
		}
	})

	var widgetProposal string
	t.Run("T24 T47 propose_read creates the one-rule patch and an open one is returned", func(t *testing.T) {
		pc, e := proposeRead(t, first, e2eCRDGroup, widgets)
		if e != nil {
			t.Fatal(e)
		}
		widgetProposal = pc.Name
		got := readProposalsFor(t, widgets)
		if len(got) != 1 || got[0].Name != pc.Name || got[0].Spec.SessionID != first.Session || len(got[0].Spec.API.Requests) != 1 {
			t.Fatalf("read proposals for widgets = %+v", got)
		}
		tools.waitStatus(t, first, widgets, "read-proposed")

		_, e = proposeRead(t, other, e2eCRDGroup, widgets)
		if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != pc.Name {
			t.Fatalf("a second session asking again: %+v, want Duplicate naming %s", e, pc.Name)
		}
		if n := len(readProposalsFor(t, widgets)); n != 1 {
			t.Errorf("%d read proposals for widgets, want 1", n)
		}
	})
	if widgetProposal == "" {
		t.Fatal("no read proposal for widgets to review")
	}

	t.Run("S3 UT25 without get on the role the view shows what it can", func(t *testing.T) {
		st.playwrightCase(t, "e2e/scope.spec.ts", "S3", nil, caseEnv(t, map[string]string{"group": e2eCRDGroup, "resource": widgets}))
	})

	t.Run("S2 UT12 the editor flags a rule on secrets", func(t *testing.T) {
		before := agentReadRules(t)
		st.playwrightCase(t, "e2e/scope.spec.ts", "S2", nil)
		if after := agentReadRules(t); !slices.EqualFunc(before, after, ruleEqual) {
			t.Errorf("the dry run changed kaddie-agent-read: %+v, was %+v", after, before)
		}
	})

	t.Run("S1 T24 UT12 executing it in kaddie-ui makes the type readable with no restart", func(t *testing.T) {
		pods := toolsPodRestarts(t)
		before := agentReadRules(t)
		st.playwrightCase(t, "e2e/scope.spec.ts", "S1", nil,
			caseEnv(t, map[string]string{"name": widgetProposal, "group": e2eCRDGroup, "resource": widgets}))
		want := rbacv1.PolicyRule{APIGroups: []string{e2eCRDGroup}, Resources: []string{widgets}, Verbs: []string{"get", "list", "watch"}}
		if after := agentReadRules(t); !slices.EqualFunc(append(before, want), after, ruleEqual) {
			t.Errorf("kaddie-agent-read rules = %+v, want the old rules and %+v", after, want)
		}
		ex := storedProposal(t, widgetProposal).Status.Execution
		if ex == nil || ex.Phase != "Executed" || ex.ActedBy != oidcInfo.UsernamePrefix+operatorEmail {
			t.Fatalf("status.execution = %+v", ex)
		}
		tools.waitStatus(t, first, widgets, "readable")
		if now := toolsPodRestarts(t); !maps.Equal(pods, now) {
			t.Errorf("kaddie-tools restarted: pods %v, were %v", now, pods)
		}
	})

	t.Run("T47 a dismissed read proposal isn't proposed again", func(t *testing.T) {
		pc, e := proposeRead(t, first, e2eCRDGroup, gadgets)
		if e != nil {
			t.Fatal(e)
		}
		st.dismiss(t, operator, pc.Name, string(storedProposal(t, pc.Name).UID))
		tools.waitStatus(t, first, gadgets, "type-only")
		_, e = proposeRead(t, other, e2eCRDGroup, gadgets)
		if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != pc.Name || e.Details["state"] != "Dismissed" {
			t.Fatalf("asking again after the dismissal: %+v, want Duplicate naming the dismissed %s", e, pc.Name)
		}
		if n := len(readProposalsFor(t, gadgets)); n != 1 {
			t.Errorf("%d read proposals for gadgets, want 1", n)
		}
	})
}

type toolsCaller struct{ agent *agenttools.Client }

func newToolsCaller(t *testing.T, caPEM []byte) *toolsCaller {
	t.Helper()
	forward := portForward(t, "svc/"+toolsService, toolsAPIPort)
	dir := t.TempDir()
	caFile, tokenFile := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "token")
	writeE2EFile(t, caFile, string(caPEM))
	writeE2EFile(t, tokenFile, audienceToken(t, "kaddie-agent", "kaddie-tools"))
	agent, err := agenttools.New(agenttools.Config{Endpoint: "https://" + forward, TokenFile: tokenFile, CAFile: caFile, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	return &toolsCaller{agent: agent}
}

func (c *toolsCaller) call(t *testing.T, ids api.IDs, tool, args string) (api.CallResult, *api.Error) {
	t.Helper()
	cat, err := c.agent.Catalog(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	res, err := c.agent.Call(ctx, ids, cat.CatalogHash, tool, json.RawMessage(args))
	var e *api.Error
	if errors.As(err, &e) {
		return res, e
	}
	if err != nil {
		t.Fatalf("%s: %v", tool, err)
	}
	return res, nil
}

func (c *toolsCaller) waitStatus(t *testing.T, ids api.IDs, resource, want string) {
	t.Helper()
	var last string
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(context.Context) (bool, error) {
		res, e := c.call(t, ids, "list_api_resources", `{}`)
		if e != nil {
			return false, nil
		}
		var rows []struct{ Group, Resource, Status string }
		if json.Unmarshal([]byte(res.Content), &rows) != nil {
			return false, nil
		}
		for _, r := range rows {
			if r.Group == e2eCRDGroup && r.Resource == resource {
				last = r.Status
			}
		}
		return last == want, nil
	})
	if err != nil {
		t.Fatalf("%s.%s never became %s (last %q)", resource, e2eCRDGroup, want, last)
	}
}

// grantOperatorRead gives the operator group what kaddie-agent-read holds
// plus the test types. The API server refuses a ClusterRole update that holds
// any rule its author doesn't, and the chart grants no escalate, so executing
// a read proposal needs an operator who can already read everything the
// resulting role does.
func grantOperatorRead(t *testing.T, resources ...string) {
	t.Helper()
	rules := append(agentReadRules(t), rbacv1.PolicyRule{APIGroups: []string{e2eCRDGroup}, Resources: resources, Verbs: []string{"get", "list", "watch"}})
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: readTypesRole}, Rules: rules}
	crb := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: readTypesRole},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: readTypesRole},
		Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "Group", Name: operatorGroup}}}
	apply(t, role)
	apply(t, crb)
	t.Cleanup(func() { deleteIfPresent(t, crb); deleteIfPresent(t, role) })
}

func agentReadRules(t *testing.T) []rbacv1.PolicyRule {
	t.Helper()
	role := &rbacv1.ClusterRole{}
	if err := admin.Get(ctx, client.ObjectKey{Name: "kaddie-agent-read"}, role); err != nil {
		t.Fatal(err)
	}
	return role.Rules
}

func dropAgentReadRules(t *testing.T, resources ...string) {
	t.Helper()
	role := &rbacv1.ClusterRole{}
	if err := admin.Get(ctx, client.ObjectKey{Name: "kaddie-agent-read"}, role); err != nil {
		t.Fatal(err)
	}
	for _, r := range resources {
		role.Rules = removeResource(role.Rules, e2eCRDGroup, r)
	}
	if err := admin.Update(ctx, role); err != nil {
		t.Error(err)
	}
}

func ruleEqual(a, b rbacv1.PolicyRule) bool {
	return slices.Equal(a.APIGroups, b.APIGroups) && slices.Equal(a.Resources, b.Resources) && slices.Equal(a.Verbs, b.Verbs) &&
		slices.Equal(a.ResourceNames, b.ResourceNames) && slices.Equal(a.NonResourceURLs, b.NonResourceURLs)
}

func toolsPodRestarts(t *testing.T) map[string]int32 {
	t.Helper()
	list := &corev1.PodList{}
	if err := admin.List(ctx, list, client.InNamespace(systemNamespace), client.MatchingLabels{"app.kubernetes.io/name": toolsService}); err != nil {
		t.Fatal(err)
	}
	out := map[string]int32{}
	for _, p := range list.Items {
		for _, c := range p.Status.ContainerStatuses {
			out[p.Name] += c.RestartCount
		}
	}
	return out
}
