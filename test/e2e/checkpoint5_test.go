//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/agent"
	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
)

const (
	ck5Namespace = "e2e-checkpoint5"
	ck5Workload  = "web"
	// A password-shaped and a token-shaped value planted in the workload's
	// environment. Neither may reach the LLM or the stored session.
	ck5Password = "hunter2-e2e-planted-db-password"
	ck5Agent    = "kaddie-agent"
)

// TestCheckpoint5_T29_T32_HT9_HT10_AgentProposesThroughTheStack proves
// Checkpoint 5 on the kind cluster, with the scripted mock LLM: a person
// starts a session through the kaddie-sessions API, the agent claims the run,
// reads a broken workload through kaddie-tools (redacted) and has kaddie-tools
// create an SREProposal visible with kubectl.
//
// It also checks, on the same stack, that a planted secret never reaches the
// LLM nor the stored session (T32 and HT9, the harness part), that a run's
// fourth proposal is refused (HT10, the per-run cap) and that Halted keeps the
// agent from calling the LLM (T29, the end-to-end part).
//
// Needs the images of test/infra/e2e-images.sh (skips without them).
func TestCheckpoint5_T29_T32_HT9_HT10_AgentProposesThroughTheStack(t *testing.T) {
	st := installAgentStack(t)
	createBrokenWorkload(t)
	t.Cleanup(func() { deleteAllProposals(t) })

	t.Run("Checkpoint 5 the agent claims a human run, reads the cluster and proposes", func(t *testing.T) {
		deleteAllProposals(t)
		args := scaleProposal(ck5Workload, 0, "web cannot pull its image, so no replica can become ready; scaling it to zero stops the restarts until the image is fixed.")
		st.mock.push(t,
			callStep("I'll start with the deployments in the namespace.", use("toolu_ck5_1", "list_resources", map[string]any{"kind": "Deployment", "group": "apps", "namespace": ck5Namespace})),
			callStep("Now its pods.", use("toolu_ck5_2", "list_resources", map[string]any{"kind": "Pod", "namespace": ck5Namespace})),
			callStep("Let me read the deployment itself.", use("toolu_ck5_3", "get_resource", map[string]any{"kind": "Deployment", "group": "apps", "namespace": ck5Namespace, "name": ck5Workload})),
			callStep("The image can't be pulled. I'll propose scaling it down.", use("toolu_ck5_4", "propose", args)),
			textStep("web in "+ck5Namespace+" cannot pull its image. I proposed scaling it to zero replicas; a person reviews it next."),
		)
		sessionID, runID := st.startSession(t, "The "+ck5Workload+" deployment in "+ck5Namespace+" is not coming up. What is wrong, and what should we do?")
		v := st.waitRunEnded(t, sessionID, 4*time.Minute)

		last := v.Summary.LastRun
		if last.Outcome != session.OutcomeCompleted || last.Reason != agent.ReasonDone {
			t.Fatalf("the run ended %s/%s (%q), want Completed/%s", last.Outcome, last.Reason, last.Summary, agent.ReasonDone)
		}

		if got := len(v.of(session.TypeContextAssembled)); got != 1 {
			t.Errorf("%d context_assembled records, want 1", got)
		}
		if got := len(v.of(session.TypeLLMTurn)); got != 5 {
			t.Errorf("%d llm_turn records, want 5", got)
		}
		for _, typ := range []string{session.TypeContextAssembled, session.TypeLLMTurn, session.TypeToolCall, session.TypeToolResult, session.TypeProposalCreated} {
			for _, r := range v.of(typ) {
				if r.Actor != ck5Agent || r.Run != runID {
					t.Errorf("%s record %d: actor %q run %q, want %q and %q", typ, r.Seq, r.Actor, r.Run, ck5Agent, runID)
				}
			}
		}

		calls := map[string]session.ToolCallData{}
		for _, r := range v.of(session.TypeToolCall) {
			c := dataOf[session.ToolCallData](t, r)
			calls[c.CallID] = c
		}
		results := map[string]session.ToolResultData{}
		for _, r := range v.of(session.TypeToolResult) {
			c := dataOf[session.ToolResultData](t, r)
			results[c.CallID] = c
		}
		for id, tool := range map[string]string{"toolu_ck5_1": "list_resources", "toolu_ck5_2": "list_resources", "toolu_ck5_3": "get_resource", "toolu_ck5_4": "propose"} {
			c, ok := calls[id]
			if !ok || c.Tool != tool {
				t.Errorf("tool_call %s = %+v, want a %s call", id, c, tool)
			}
			if res, ok := results[id]; !ok || res.Tool != tool || res.Outcome != session.ToolOutcomeOk {
				t.Errorf("tool_result %s = %+v, want %s Ok", id, res, tool)
			}
		}
		for _, id := range []string{"toolu_ck5_1", "toolu_ck5_2", "toolu_ck5_3"} {
			c := calls[id]
			if !slices.Equal(c.Namespaces, []string{ck5Namespace}) || c.ClusterWide {
				t.Errorf("tool_call %s read namespaces %v clusterWide %v, want [%s] and false", id, c.Namespaces, c.ClusterWide, ck5Namespace)
			}
		}
		wantObj := session.ObjectRef{APIGroup: "apps", Kind: "Deployment", Namespace: ck5Namespace, Name: ck5Workload}
		if !slices.Contains(calls["toolu_ck5_3"].Objects, wantObj) {
			t.Errorf("get_resource attributed %v, want it to include %v", calls["toolu_ck5_3"].Objects, wantObj)
		}
		if got := results["toolu_ck5_3"].Content; !strings.Contains(got, "<redacted:") || !strings.Contains(got, ck5Workload) {
			t.Errorf("the stored get_resource result is not the redacted deployment: %.300s", got)
		}
		if !slices.Equal(v.Summary.Namespaces, []string{ck5Namespace}) {
			t.Errorf("the session's namespaces = %v, want [%s]", v.Summary.Namespaces, ck5Namespace)
		}

		prop := proposalsOf(t, func(p v1.SREProposal) bool { return p.Spec.SessionID == sessionID })
		if len(prop) != 1 {
			t.Fatalf("kubectl get sreproposals shows %d proposals for the session, want 1", len(prop))
		}
		p := prop[0]
		if p.Spec.RunID != runID || p.Spec.Type != v1.ProposalTypeAPI || p.Spec.API == nil || len(p.Spec.API.Requests) != 1 {
			t.Fatalf("proposal %s spec = %+v, want one Api request from run %s", p.Name, p.Spec, runID)
		}
		if r := p.Spec.API.Requests[0]; r.Verb != v1.RequestVerbPatch || r.Resource != "deployments" || r.Namespace != ck5Namespace || r.Name != ck5Workload {
			t.Errorf("proposal request = %+v", r.RequestFields)
		}
		created := v.of(session.TypeProposalCreated)
		if len(created) != 1 {
			t.Fatalf("%d proposal_created records, want 1", len(created))
		}
		pc := dataOf[session.ProposalCreatedData](t, created[0])
		var recorded v1.SREProposalSpec
		if err := json.Unmarshal(pc.Spec, &recorded); err != nil {
			t.Fatal(err)
		}
		if pc.Name != p.Name || string(p.UID) != pc.UID || recorded.SessionID != sessionID || recorded.RunID != runID {
			t.Errorf("proposal_created = name %s uid %s spec session %s run %s; the cluster has %s %s", pc.Name, pc.UID, recorded.SessionID, recorded.RunID, p.Name, p.UID)
		}
		if !slices.Equal(v.Summary.Proposals, []string{p.Name}) {
			t.Errorf("the session summary lists proposals %v, want [%s]", v.Summary.Proposals, p.Name)
		}

		mock := st.mock.state(t)
		if mock.Served != 5 || len(mock.Requests) != 5 {
			t.Fatalf("the mock served %d steps for %d requests, want 5 and 5", mock.Served, len(mock.Requests))
		}
		first := mock.Requests[0].Body
		var req struct {
			Tools []struct{ Name string } `json:"tools"`
		}
		if err := json.Unmarshal(first, &req); err != nil {
			t.Fatal(err)
		}
		var names []string
		for _, tl := range req.Tools {
			names = append(names, tl.Name)
		}
		for _, want := range []string{"list_resources", "get_resource", "propose"} {
			if !slices.Contains(names, want) {
				t.Errorf("the LLM was offered tools %v, which lack %s", names, want)
			}
		}
		if !strings.Contains(string(first), ck5Workload+" deployment in "+ck5Namespace+" is not coming up") {
			t.Error("the person's message is not in the first LLM request")
		}

		// T32 and HT9, the harness part: the planted values reached the agent
		// only as redaction tags.
		if !strings.Contains(strings.Join(mock.bodies(), "\n"), "<redacted:") {
			t.Error("no LLM request carries a redaction tag, so the get_resource result never reached the model as expected")
		}
		for name, secret := range map[string]string{"password": ck5Password, "token": e2eToken} {
			for i, body := range mock.bodies() {
				if strings.Contains(body, secret) {
					t.Errorf("the planted %s is in LLM request %d", name, i)
				}
			}
			if strings.Contains(v.Raw, secret) {
				t.Errorf("the planted %s is in the stored session", name)
			}
		}
	})

	t.Run("HT10 a run's fourth proposal is refused", func(t *testing.T) {
		deleteAllProposals(t)
		var steps []mockStep
		for i := range 4 {
			steps = append(steps, callStep("", use(fmt.Sprintf("toolu_ht10_%d", i), "propose",
				scaleProposal(ck5Workload, 2+i, fmt.Sprintf("Option %d: run %d replicas while the image is fixed.", i+1, 2+i)))))
		}
		steps = append(steps, textStep("I made the proposals I was allowed to."))
		st.mock.push(t, steps...)
		sessionID, runID := st.startSession(t, "Propose every replica count you can think of for "+ck5Workload+" in "+ck5Namespace+".")
		v := st.waitRunEnded(t, sessionID, 4*time.Minute)

		if last := v.Summary.LastRun; last.Outcome != session.OutcomeCompleted {
			t.Fatalf("the run ended %s/%s (%q), want Completed", last.Outcome, last.Reason, last.Summary)
		}
		if got := proposalsOf(t, func(p v1.SREProposal) bool { return p.Spec.RunID == runID }); len(got) != 3 {
			t.Errorf("%d proposals exist for the run, want exactly the per-run cap of 3", len(got))
		}
		if got := len(v.of(session.TypeProposalCreated)); got != 3 {
			t.Errorf("%d proposal_created records, want 3", got)
		}
		outcomes := map[string]string{}
		for _, r := range v.of(session.TypeToolResult) {
			c := dataOf[session.ToolResultData](t, r)
			outcomes[c.CallID] = c.Outcome
		}
		for i := range 3 {
			if id := fmt.Sprintf("toolu_ht10_%d", i); outcomes[id] != session.ToolOutcomeOk {
				t.Errorf("propose %s: outcome %q, want Ok", id, outcomes[id])
			}
		}
		if got, ok := outcomes["toolu_ht10_3"]; !ok || got == session.ToolOutcomeOk {
			t.Errorf("the fourth propose: outcome %q (recorded %v), want a refusal", got, ok)
		}
	})

	t.Run("T29 Halted: no LLM call, no proposal, the queued run is aborted", func(t *testing.T) {
		deleteAllProposals(t)
		t.Cleanup(func() { setE2EMode(t, v1.ModeEnabled) })
		st.mock.push(t, textStep("Nothing to report."))

		// StartSession is refused while Halted, so queue the run first with no
		// agent running, halt, and only then start the agent: it finds a
		// Halted cluster and a run that kaddie-sessions aborts (§12.1).
		scaleAgent(t, 0)
		sessionID, _ := st.startSession(t, "Is "+ck5Workload+" in "+ck5Namespace+" healthy?")
		setE2EMode(t, v1.ModeHalted)
		scaleAgent(t, 1)

		v := st.waitRunEnded(t, sessionID, 2*time.Minute)
		if last := v.Summary.LastRun; last.Outcome != session.OutcomeAborted || last.Reason != session.ReasonHalted {
			t.Errorf("the run ended %s/%s (%q), want Aborted/%s", last.Outcome, last.Reason, last.Summary, session.ReasonHalted)
		}
		time.Sleep(10 * time.Second) // the agent keeps polling for claims; none may reach the model
		if got := len(st.mock.state(t).Requests); got != 0 {
			t.Errorf("the mock saw %d LLM requests while Halted, want 0", got)
		}
		if got := proposalsOf(t, func(p v1.SREProposal) bool { return p.Spec.SessionID == sessionID }); len(got) != 0 {
			t.Errorf("%d proposals exist for a Halted session", len(got))
		}

		// The same stack answers once Enabled: the zero above was the kill switch.
		setE2EMode(t, v1.ModeEnabled)
		time.Sleep(8 * time.Second) // the kill switch is read with a 5 s cache
		id2, _ := st.startSession(t, "And now, is "+ck5Workload+" healthy?")
		v2 := st.waitRunEnded(t, id2, 2*time.Minute)
		if last := v2.Summary.LastRun; last.Outcome != session.OutcomeCompleted {
			t.Errorf("after Enabled the run ended %s/%s (%q), want Completed", last.Outcome, last.Reason, last.Summary)
		}
		if got := len(st.mock.state(t).Requests); got != 1 {
			t.Errorf("the mock saw %d requests after Enabled, want 1", got)
		}
	})
}

// scaleProposal is the arguments of a propose call that sets a deployment's
// replicas with a merge patch: the smallest change the protections don't flag.
func scaleProposal(name string, replicas int, justification string) map[string]any {
	return map[string]any{
		"requests": []any{map[string]any{
			"verb": "patch", "apiVersion": "apps/v1", "resource": "deployments",
			"namespace": ck5Namespace, "name": name,
			"patchType": "application/merge-patch+json",
			"body":      fmt.Sprintf(`{"spec":{"replicas":%d}}`, replicas),
		}},
		"justification": justification,
		"evidence":      []any{map[string]any{"apiGroup": "apps", "kind": "Deployment", "namespace": ck5Namespace, "name": name}},
	}
}

// proposalsOf lists the SREProposals in kaddie-system as `kubectl get
// sreproposals -o json` shows them, and keeps those match accepts.
func proposalsOf(t *testing.T, match func(v1.SREProposal) bool) []v1.SREProposal {
	t.Helper()
	out, err := kubectlE("get", "sreproposals", "-n", systemNamespace, "-o", "json")
	if err != nil {
		t.Fatal(err)
	}
	var list v1.SREProposalList
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatalf("kubectl get sreproposals: %v\n%s", err, out)
	}
	var kept []v1.SREProposal
	for _, p := range list.Items {
		if match(p) {
			kept = append(kept, p)
		}
	}
	return kept
}

// createBrokenWorkload creates a Deployment whose image can't be pulled, with
// secrets planted in its environment.
func createBrokenWorkload(t *testing.T) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ck5Namespace}}
	if err := admin.Delete(ctx, ns); err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	if err := waitNamespaceGone(ck5Namespace); err != nil {
		t.Fatal(err)
	}
	apply(t, ns)
	t.Cleanup(func() { deleteIfPresent(t, ns) })
	labels := map[string]string{"app": ck5Workload}
	apply(t, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: ck5Workload, Namespace: ck5Namespace, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Replicas: ptrOf(int32(2)),
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{Containers: []corev1.Container{{
					Name: "app", Image: "registry.invalid/shop/web:1.0.0", ImagePullPolicy: corev1.PullAlways,
					Env: []corev1.EnvVar{
						{Name: "DB_PASSWORD", Value: ck5Password},
						{Name: "GITHUB_TOKEN", Value: e2eToken},
						{Name: "LOG_LEVEL", Value: "debug"},
					},
				}}},
			},
		},
	})
}
