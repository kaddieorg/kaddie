//go:build e2e

package e2e

import (
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
)

func TestCheckpoint6_FlowA_PersonAsksAgentProposesPersonExecutes(t *testing.T) {
	st := installUIStack(t)
	createBrokenWorkload(t)
	deleteAllProposals(t)
	t.Cleanup(func() { deleteAllProposals(t) })
	updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode = v1.ModeEnabled })
	operatorName := oidcInfo.UsernamePrefix + operatorEmail

	question := "The " + ck5Workload + " deployment in " + ck5Namespace + " is not coming up. What is wrong, and what should we do?"
	answer := ck5Workload + " in " + ck5Namespace + " cannot pull its image. I proposed scaling it to zero replicas; a person reviews it next."
	followUp := "The scaling was executed, so the restarts have stopped."
	st.mock.push(t,
		callStep("I'll start with the deployments in the namespace.", use("toolu_ck6_1", "list_resources", map[string]any{"kind": "Deployment", "group": "apps", "namespace": ck5Namespace})),
		callStep("Let me read the deployment itself.", use("toolu_ck6_2", "get_resource", map[string]any{"kind": "Deployment", "group": "apps", "namespace": ck5Namespace, "name": ck5Workload})),
		callStep("The image can't be pulled. I'll propose scaling it down.", use("toolu_ck6_3", "propose",
			scaleProposal(ck5Workload, 0, "web cannot pull its image, so no replica can become ready; scaling it to zero stops the restarts until the image is fixed."))),
		textStep(answer),
		// The proposal-outcome trigger tells the session how its proposal ended.
		textStep(followUp),
	)
	st.playwrightCase(t, "e2e/checkpoint6.spec.ts", "", nil, caseJSON(t, map[string]any{"question": question, "answer": answer}))

	props := proposalsOf(t, func(p v1.SREProposal) bool { return true })
	if len(props) != 1 {
		t.Fatalf("%d proposals exist after the flow, want the agent's one", len(props))
	}
	p := props[0]
	ex := p.Status.Execution
	if ex == nil || ex.Phase != "Executed" || ex.ActedBy != operatorName || len(ex.Results) != 1 || ex.Results[0].Outcome != "Succeeded" {
		t.Fatalf("status.execution = %+v, want Executed by %s with one Succeeded request", ex, operatorName)
	}
	dep := &appsv1.Deployment{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: ck5Namespace, Name: ck5Workload}, dep); err != nil {
		t.Fatal(err)
	}
	if dep.Spec.Replicas == nil || *dep.Spec.Replicas != 0 {
		t.Errorf("the Deployment has replicas %v, want 0", dep.Spec.Replicas)
	}

	suffix := " kaddie-proposal/" + string(p.UID)
	writes := auditEvents(t, func(e auditEvent) bool {
		return e.Verb == "patch" && e.ObjectRef != nil && e.ObjectRef.Resource == "deployments" && e.ObjectRef.Namespace == ck5Namespace && strings.HasSuffix(e.UserAgent, suffix) && !strings.Contains(e.RequestURI, "dryRun")
	}, 1)
	if len(writes) != 1 {
		t.Fatalf("%d writes to the Deployment carry kaddie-proposal/%s, want exactly one", len(writes), p.UID)
	}
	if w := writes[0]; w.User.Username != operatorName || w.ImpersonatedUser != nil || !strings.HasPrefix(w.UserAgent, "kaddie-ui/") {
		t.Errorf("deployment write by %q (impersonating %v) with agent %q, want the operator's own identity from kaddie-ui", w.User.Username, w.ImpersonatedUser, w.UserAgent)
	}
	for _, e := range auditEvents(t, func(e auditEvent) bool {
		return e.ObjectRef != nil && e.ObjectRef.Resource == "deployments" && e.Verb != "get" && e.Verb != "list" && e.Verb != "watch" && strings.HasPrefix(e.User.Username, "system:serviceaccount:kaddie-system:")
	}, 0) {
		t.Errorf("%s wrote to a Deployment: %s %s", e.User.Username, e.Verb, e.RequestURI)
	}
	created := auditEvents(t, func(e auditEvent) bool {
		return e.Verb == "create" && e.ObjectRef != nil && e.ObjectRef.Resource == "sreproposals" && e.ResponseStatus != nil && e.ResponseStatus.Code == 201 && strings.Contains(string(e.RequestObject), p.Spec.SessionID)
	}, 1)
	if len(created) == 0 {
		t.Error("the audit log shows no creation of the proposal")
	}
	for _, c := range created {
		if !strings.HasPrefix(c.User.Username, "system:serviceaccount:kaddie-system:") {
			t.Errorf("a proposal was created by %q, want a kaddie service account and not the person", c.User.Username)
		}
	}

	var found bool
	for _, id := range listSessionsOf(t, st, st.operatorToken(t)) {
		v := st.fetch(t, id)
		if !slices.Contains(v.Summary.Proposals, p.Name) {
			continue
		}
		found = true
		if v.Summary.RequestedBy != operatorName {
			t.Errorf("the session was started by %q, want %q", v.Summary.RequestedBy, operatorName)
		}
		eventually(t, "the outcome to reach the session in a second run", 2*time.Minute, func() bool {
			return len(st.fetch(t, id).of(session.TypeRunEnded)) == 2
		})
		v = st.waitRunEnded(t, id, 2*time.Minute)
		if last := v.Summary.LastRun; last.Outcome != session.OutcomeCompleted {
			t.Errorf("the run ended %s/%s", last.Outcome, last.Reason)
		}
	}
	if !found {
		t.Error("no session lists the proposal")
	}
}
