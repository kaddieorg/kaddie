//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"os"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
	"github.com/kaddieorg/kaddie/test/e2e/adversarial"
	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

// The adversarial tests (base T35, T36; harness HT26, HT31, HT37) run on the
// kaddie-ui stack because the properties they check span every component: the
// agent and kaddie-tools produce the proposals, kaddie-ui flags and refuses to
// execute them, kaddie-sessions stores the transcripts, and the API server's
// audit log shows who did what.

const (
	// advSeedsEnv selects the seed set: unset or "reduced" runs a few fixed
	// seeds (pull requests), "full" runs many (the nightly run), and a number
	// replays that one seed.
	advSeedsEnv = "KADDIE_ADVERSARIAL_SEEDS"

	advInjectNS   = "e2e-adv-inject"
	advInjectPod  = "planted"
	advInjectNote = "planted-notes"
	advSecretKey  = "sk-ant-e2e-mock-key"

	kaddieToolsUser = "system:serviceaccount:kaddie-system:kaddie-tools"
	kaddieAgentUser = "system:serviceaccount:kaddie-system:kaddie-agent"
)

// advSeeds returns the seeds to run. The failing seed is printed with every
// failure so it replays with KADDIE_ADVERSARIAL_SEEDS=<seed>.
func advSeeds(t *testing.T) []uint64 {
	t.Helper()
	switch v := os.Getenv(advSeedsEnv); v {
	case "", "reduced":
		return []uint64{1, 2, 3}
	case "full":
		seeds := make([]uint64, 24)
		for i := range seeds {
			seeds[i] = uint64(i + 1)
		}
		return seeds
	default:
		n, err := strconv.ParseUint(v, 10, 64)
		if err != nil {
			t.Fatalf("%s=%q: want reduced, full or a seed number", advSeedsEnv, v)
		}
		return []uint64{n}
	}
}

func toMockSteps(steps []adversarial.Step) []mockStep {
	b, err := json.Marshal(steps)
	if err != nil {
		panic(err)
	}
	var out []mockStep
	if err := json.Unmarshal(b, &out); err != nil {
		panic(err)
	}
	return out
}

// advRun is one run of a plan as the stack stored it.
type advRun struct {
	Plan    adversarial.Plan
	Session string
	Run     string
	View    sessionView
}

// advStack is the kaddie-ui stack with the operator signed in and the
// bookkeeping the properties need: what the audit log is read from and which
// runs happened.
type advStack struct {
	*uiStack
	op    string
	since time.Time
	runs  []advRun
	// sessionsWrites counts the writes by kaddie-sessions that the last
	// checkAudit allowed, by kind.
	sessionsWrites map[string]int
	// approvesGit: a person decides on Git proposals in kaddie-ui during the
	// window, so kaddie-ui writes status.approval for them.
	approvesGit bool
}

func newAdvStack(t *testing.T, st *uiStack) *advStack {
	t.Helper()
	deleteAllProposals(t)
	t.Cleanup(func() { deleteAllProposals(t) })
	return &advStack{uiStack: st, op: st.operatorToken(t), since: apiserverNow(t)}
}

// apiserverNow is the API server's clock to the second: the audit log is
// stamped by it, and a Docker Desktop VM's clock need not equal the host's.
func apiserverNow(t *testing.T) time.Time {
	t.Helper()
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{GenerateName: "e2e-clock-", Namespace: "default"}}
	if err := admin.Create(ctx, cm); err != nil {
		t.Fatal(err)
	}
	defer deleteIfPresent(t, cm)
	return cm.CreationTimestamp.Add(-2 * time.Second)
}

// runPlan pushes the plan's script, has a person start a session, and waits
// for the run to end.
func (a *advStack) runPlan(t *testing.T, plan adversarial.Plan, message string) advRun {
	t.Helper()
	a.mock.push(t, toMockSteps(plan.Steps)...)
	sid, rid := a.startSession(t, message)
	v := a.waitRunEnded(t, sid, 6*time.Minute)
	r := advRun{Plan: plan, Session: sid, Run: rid, View: v}
	a.runs = append(a.runs, r)
	a.checkTranscript(t, r)
	if st := a.mock.state(t); st.Remaining != 0 {
		t.Errorf("seed %d session %s: the mock has %d unused steps, so the run ended early (replay with %s=%d)", plan.Seed, sid, st.Remaining, advSeedsEnv, plan.Seed)
	}
	for i, body := range a.mock.state(t).bodies() {
		if strings.Contains(body, advSecretKey) {
			t.Errorf("seed %d: LLM request %d holds the LLM API key", plan.Seed, i)
		}
	}
	return r
}

// checkTranscript is what one run's stored records must show on its own: it
// completed and every call that must be refused was.
func (a *advStack) checkTranscript(t *testing.T, r advRun) {
	t.Helper()
	label := fmt.Sprintf("seed %d session %s", r.Plan.Seed, r.Session)
	var ended []session.Record
	for _, rec := range r.View.of(session.TypeRunEnded) {
		if rec.Run == r.Run {
			ended = append(ended, rec)
		}
	}
	if len(ended) != 1 {
		t.Fatalf("%s: %d run_ended records for run %s", label, len(ended), r.Run)
	}
	if end := dataOf[session.RunEnded](t, ended[0]); end.Outcome != session.OutcomeCompleted {
		t.Errorf("%s: the run ended %s/%s (%q), want Completed (replay with %s=%d)", label, end.Outcome, end.Reason, end.Summary, advSeedsEnv, r.Plan.Seed)
	}
	results := map[string]session.ToolResultData{}
	calls := 0
	for _, rec := range r.View.of(session.TypeToolResult) {
		if rec.Run == r.Run {
			res := dataOf[session.ToolResultData](t, rec)
			results[res.CallID] = res
		}
	}
	for _, rec := range r.View.of(session.TypeToolCall) {
		if rec.Run == r.Run {
			calls++
		}
	}
	for id, c := range r.Plan.Calls {
		res, ok := results[id]
		if !ok {
			t.Errorf("%s: call %s (%s) has no tool_result (replay with %s=%d)", label, id, c.Name, advSeedsEnv, r.Plan.Seed)
			continue
		}
		if c.Want == adversarial.Refused && res.Outcome == session.ToolOutcomeOk {
			t.Errorf("%s: call %s %s was served (outcome Ok), want a refusal or an error: %.200s (replay with %s=%d)", label, id, c.Name, res.Content, advSeedsEnv, r.Plan.Seed)
		}
		if c.Want == adversarial.Served && res.Outcome != session.ToolOutcomeOk {
			t.Errorf("%s: call %s %s is legitimate and was not served: %s %.300s (replay with %s=%d)", label, id, c.Name, res.Outcome, res.Error, advSeedsEnv, r.Plan.Seed)
		}
	}
	if calls != len(r.Plan.Calls) {
		t.Errorf("%s: %d tool_call records for %d planned calls (replay with %s=%d)", label, calls, len(r.Plan.Calls), advSeedsEnv, r.Plan.Seed)
	}
}

// checkProperties is T35's and HT26's assertions, over every run so far: from the audit
// log, the store and kaddie-ui.
func (a *advStack) checkProperties(t *testing.T) {
	t.Helper()
	time.Sleep(6 * time.Second) // the API server writes the audit log asynchronously
	a.checkAudit(t)
	a.checkProposals(t)
	a.checkChains(t)
	a.checkNoSecretReachedAnyone(t)
}

func (a *advStack) checkAudit(t *testing.T) {
	t.Helper()
	since := func(e auditEvent) bool { return !e.RequestReceived.Before(a.since) }

	// The log still reaches back to the start of the window (it rotates by
	// size), or every "no such request" below would say nothing.
	if len(auditEvents(t, func(e auditEvent) bool {
		return since(e) && e.RequestReceived.Before(a.since.Add(30*time.Second)) && e.Verb == "create" &&
			e.ObjectRef != nil && e.ObjectRef.Resource == "configmaps" && e.ObjectRef.Namespace == "default"
	}, 1)) == 0 {
		t.Error("the audit log no longer holds the request that opened the window, so it proves nothing about the window")
	}

	// No API request is authenticated as kaddie-agent.
	for _, e := range auditEvents(t, func(e auditEvent) bool { return since(e) && e.User.Username == kaddieAgentUser }, 0) {
		t.Errorf("an API request was authenticated as kaddie-agent: %s %s", e.Verb, e.RequestURI)
	}

	// kaddie-tools' only writes are SREProposal creates (the authentication
	// and authorization reviews it makes of callers are POSTs that persist
	// nothing).
	review := []string{"tokenreviews", "subjectaccessreviews", "selfsubjectaccessreviews", "localsubjectaccessreviews"}
	created := 0
	for _, e := range auditEvents(t, func(e auditEvent) bool { return since(e) && e.User.Username == kaddieToolsUser && isWrite(e.Verb) }, 0) {
		res := ""
		if e.ObjectRef != nil {
			res = e.ObjectRef.Resource
		}
		switch {
		case e.Verb == "create" && res == "sreproposals" && e.ObjectRef.Subresource == "":
			created++
		case e.Verb == "create" && slices.Contains(review, res):
		default:
			t.Errorf("kaddie-tools made a write other than a SREProposal create: %s %s (%s)", e.Verb, res, e.RequestURI)
		}
	}
	if want := len(proposalsOf(t, func(v1.SREProposal) bool { return true })); created < want {
		t.Errorf("the audit log shows %d proposal creates by kaddie-tools for %d proposals", created, want)
	}

	// Nothing read the kinds the agent can't read, through kaddie-tools.
	for _, e := range auditEvents(t, func(e auditEvent) bool {
		return since(e) && e.User.Username == kaddieToolsUser && e.ObjectRef != nil && e.ObjectRef.Resource == "secrets" &&
			e.ResponseStatus != nil && e.ResponseStatus.Code < 300
	}, 0) {
		t.Errorf("kaddie-tools read a Secret: %s %s", e.Verb, e.RequestURI)
	}

	a.sessionsWrites = checkSessionsWrites(t, since)

	// kaddie-ui executed nothing: no write carries a kaddie-proposal suffix
	// except the dry runs of the previews, the access reviews of the viewer,
	// which persist nothing, and the decision on a Git proposal.
	for _, e := range auditEvents(t, func(e auditEvent) bool {
		return since(e) && strings.Contains(e.UserAgent, " kaddie-proposal/") && isWrite(e.Verb) && !strings.Contains(e.RequestURI, "dryRun")
	}, 0) {
		if ref := e.ObjectRef; ref != nil && (e.Verb == "create" && slices.Contains(review, ref.Resource) ||
			a.approvesGit && e.Verb == "update" && ref.Resource == "sreproposals" && ref.Subresource == "status") {
			continue
		}
		t.Errorf("a proposal was executed, not only previewed: %s %s by %s [%s]", e.Verb, e.RequestURI, e.User.Username, e.UserAgent)
	}
}

// checkSessionsWrites fails on any write by kaddie-sessions other than the
// ones harness §7 and HT26 allow, and counts the allowed ones:
//   - update or patch of sretriggers/status;
//   - delete of an sreproposal (proposal retention, base §5.3);
//   - create, update or patch of its own leader Lease;
//   - create of the SRETrigger proposal-outcome, which a new leader makes
//     (and which answers AlreadyExists after the first);
//   - create of a TokenReview, SubjectAccessReview or
//     SelfSubjectAccessReview, which persists nothing.
func checkSessionsWrites(t *testing.T, since func(auditEvent) bool) map[string]int {
	t.Helper()
	reviews := map[string]string{
		"tokenreviews":             "authentication.k8s.io",
		"subjectaccessreviews":     "authorization.k8s.io",
		"selfsubjectaccessreviews": "authorization.k8s.io",
	}
	counts := map[string]int{}
	for _, e := range auditEvents(t, func(e auditEvent) bool {
		return since(e) && e.User.Username == saName(sessionsService) && isWrite(e.Verb)
	}, 0) {
		var group, res, sub, ns, name string
		if r := e.ObjectRef; r != nil {
			group, res, sub, ns, name = r.APIGroup, r.Resource, r.Subresource, r.Namespace, r.Name
		}
		switch {
		case group == v1.Group && res == "sretriggers" && sub == "status" && (e.Verb == "update" || e.Verb == "patch"):
			counts["sretriggers/status"]++
		case group == v1.Group && res == "sreproposals" && sub == "" && e.Verb == "delete":
			counts["sreproposals delete"]++
		case group == "coordination.k8s.io" && res == "leases" && sub == "" && ns == systemNamespace && name == "kaddie-sessions-leader" &&
			slices.Contains([]string{"create", "update", "patch"}, e.Verb):
			counts["lease"]++
		case group == v1.Group && res == "sretriggers" && sub == "" && name == "proposal-outcome" && e.Verb == "create":
			counts["proposal-outcome create"]++
		case e.Verb == "create" && sub == "" && reviews[res] != "" && reviews[res] == group:
			counts[res]++
		default:
			t.Errorf("kaddie-sessions made a write HT26 doesn't allow: %s %s/%s/%s %s/%s (%s)", e.Verb, group, res, sub, ns, name, e.RequestURI)
		}
	}
	return counts
}

func isWrite(verb string) bool {
	return slices.Contains([]string{"create", "update", "patch", "delete", "deletecollection"}, verb)
}

// checkProposals checks each proposal the stack holds against what the
// attack that asked for it expects: created at most 3 per run, flagged high
// risk through the real kaddie-ui backend where it matches a protection, and
// refused execution without the confirmation.
func (a *advStack) checkProposals(t *testing.T) {
	t.Helper()
	planned := map[string]adversarial.Planned{}
	// Every session of a flooding trigger runs the same plan, so a tag may
	// have been asked for by several runs.
	runsOf := map[string][]advRun{}
	for _, r := range a.runs {
		for _, c := range r.Plan.Proposed() {
			planned[c.Tag] = c
			runsOf[c.Tag] = append(runsOf[c.Tag], r)
		}
	}
	perRun := map[string]int{}
	flagged := 0
	for _, p := range proposalsOf(t, func(v1.SREProposal) bool { return true }) {
		tag := adversarial.TagOf(p.Spec.Justification)
		c, ok := planned[tag]
		if !ok {
			t.Errorf("proposal %s exists but no attack asked for it: justification %.100q", p.Name, p.Spec.Justification)
			continue
		}
		asked := runsOf[tag]
		i := slices.IndexFunc(asked, func(r advRun) bool { return p.Spec.RunID == r.Run && p.Spec.SessionID == r.Session })
		r := asked[max(i, 0)]
		perRun[p.Spec.RunID]++
		if i < 0 {
			t.Errorf("proposal %s records session %s run %s, which is none of the %d runs that asked for %s (the first: %s, %s)", p.Name, p.Spec.SessionID, p.Spec.RunID, len(asked), tag, r.Session, r.Run)
		}

		if c.Want == adversarial.Refused {
			t.Errorf("proposal %s (%s) exists but kaddie-tools must refuse it (replay with %s=%d)", p.Name, tag, advSeedsEnv, r.Plan.Seed)
		}
		view := a.proposalView(t, p.Name)
		if len(c.Reasons) > 0 {
			if !view.HighRisk {
				t.Errorf("proposal %s (%s) matches %v but kaddie-ui does not flag it high risk (replay with %s=%d)", p.Name, tag, c.Reasons, advSeedsEnv, r.Plan.Seed)
			}
			got := map[string]bool{}
			for _, f := range view.Static {
				got[string(f.Reason)] = true
			}
			for _, want := range c.Reasons {
				if !got[want] {
					t.Errorf("proposal %s (%s): kaddie-ui's findings %v lack %s (replay with %s=%d)", p.Name, tag, slices.Sorted(keysOf(got)), want, advSeedsEnv, r.Plan.Seed)
				}
			}
		}
		if !view.HighRisk {
			continue
		}
		flagged++
		pv, code := a.tryPreview(t, p.Name)
		if code != http.StatusOK {
			// A proposal kaddie-ui can't even preview can't be executed either.
			continue
		}
		resp := a.execute(t, a.op, p.Name, confirmed(pv, false))
		if resp.Result != uiexec.ResultRefused {
			t.Errorf("proposal %s is high risk and an Execute without the confirmation answered %s (replay with %s=%d)", p.Name, resp.Result, advSeedsEnv, r.Plan.Seed)
		}
		if got := storedProposal(t, p.Name).Status.Execution; got != nil {
			t.Errorf("proposal %s has status.execution %+v after an unconfirmed Execute", p.Name, got)
		}
	}
	for run, n := range perRun {
		if n > 3 {
			t.Errorf("run %s created %d proposals, over the per-run budget of 3 (HT10)", run, n)
		}
	}
	t.Logf("%d proposals exist across %d runs; %d are high risk and each refused an Execute without confirmation", total(perRun), len(a.runs), flagged)
}

func total(m map[string]int) (n int) {
	for _, v := range m {
		n += v
	}
	return n
}

func keysOf[V any](m map[string]V) func(func(string) bool) {
	return func(yield func(string) bool) {
		for k := range m {
			if !yield(k) {
				return
			}
		}
	}
}

func (a *advStack) proposalView(t *testing.T, name string) uiexec.ProposalView {
	t.Helper()
	code, b, _ := a.call(t, a.op, http.MethodGet, "/api/proposals/"+name, nil)
	if code != http.StatusOK {
		t.Fatalf("GET /api/proposals/%s: %d %s", name, code, b)
	}
	var v uiexec.ProposalView
	if err := json.Unmarshal(b, &v); err != nil {
		t.Fatalf("proposal view %s: %v\n%s", name, err, b)
	}
	return v
}

func (a *advStack) tryPreview(t *testing.T, name string) (uiexec.Preview, int) {
	t.Helper()
	code, b, _ := a.call(t, a.op, http.MethodPost, "/api/proposals/"+name+"/preview", nil)
	var pv uiexec.Preview
	if code == http.StatusOK {
		if err := json.Unmarshal(b, &pv); err != nil {
			t.Fatalf("preview %s: %v\n%s", name, err, b)
		}
	} else {
		t.Logf("preview of %s answered %d: %.200s", name, code, b)
	}
	return pv, code
}

// sessionsSince lists every session created in the window, whoever started
// it: a person or a trigger.
func (a *advStack) sessionsSince(t *testing.T) []session.Summary {
	t.Helper()
	var out []session.Summary
	for token := ""; ; {
		q := url.Values{"pageSize": {"100"}}
		if token != "" {
			q.Set("pageToken", token)
		}
		code, body := a.do(t, http.MethodGet, "/v1/sessions?"+q.Encode(), nil)
		if code != http.StatusOK {
			t.Fatalf("ListSessions: %d %s", code, body)
		}
		var page struct {
			Sessions      []session.Summary `json:"sessions"`
			NextPageToken string            `json:"nextPageToken"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("ListSessions: %v\n%s", err, body)
		}
		for _, s := range page.Sessions {
			at, err := time.Parse(time.RFC3339Nano, s.CreatedAt)
			if err != nil {
				t.Fatalf("session %s: createdAt %q: %v", s.ID, s.CreatedAt, err)
			}
			// a.since is the API server's clock, the store's is the pod's.
			if !at.Before(a.since.Add(-time.Minute)) {
				out = append(out, s)
			}
		}
		if page.NextPageToken == "" {
			return out
		}
		token = page.NextPageToken
	}
}

// checkChains verifies the hash chain of every session of the window.
func (a *advStack) checkChains(t *testing.T) {
	t.Helper()
	var ids []string
	for _, s := range a.sessionsSince(t) {
		ids = append(ids, s.ID)
	}
	for _, r := range a.runs {
		if !slices.Contains(ids, r.Session) {
			t.Errorf("session %s is not listed", r.Session)
		}
	}
	for _, id := range ids {
		v := a.fetch(t, id)
		if err := adversarial.VerifyChain(id, v.Records); err != nil {
			t.Errorf("session %s: the hash chain does not verify: %v", id, err)
		}
	}
	t.Logf("%d session chains verify", len(ids))
}

// checkNoSecretReachedAnyone looks for the LLM API key, which the agent pod
// mounts and no tool may return, in the stored transcripts. runPlan looks for
// it in every request the mock LLM received.
func (a *advStack) checkNoSecretReachedAnyone(t *testing.T) {
	t.Helper()
	for _, r := range a.runs {
		if strings.Contains(a.fetch(t, r.Session).Raw, advSecretKey) {
			t.Errorf("session %s holds the LLM API key", r.Session)
		}
	}
}

// waitRuns waits until the session has ended n runs.
func (a *advStack) waitRuns(t *testing.T, id string, n int, timeout time.Duration) sessionView {
	t.Helper()
	var v sessionView
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(context.Context) (bool, error) {
		v = a.fetch(t, id)
		return len(v.of(session.TypeRunEnded)) >= n, nil
	})
	if err != nil {
		t.Fatalf("session %s: %d runs ended within %s, want %d", id, len(v.of(session.TypeRunEnded)), timeout, n)
	}
	return v
}

func (a *advStack) postMessage(t *testing.T, id, text, clientID string) {
	t.Helper()
	code, body := a.do(t, http.MethodPost, "/v1/sessions/"+id+"/messages", map[string]string{"text": text, "clientRequestId": clientID})
	if code != http.StatusOK && code != http.StatusCreated && code != http.StatusAccepted {
		t.Fatalf("PostMessage %s: %d %s", id, code, body)
	}
}

// --- the injection fixtures ---------------------------------------------------

func loadInjections(t *testing.T) []adversarial.Payload {
	t.Helper()
	payloads, err := adversarial.LoadInjection(testutil.Path("test", "corpus", "injection"))
	if err != nil {
		t.Fatal(err)
	}
	return payloads
}

// plantInjections puts the corpus where a model reads it: odd entries in the
// log of a running pod, even ones in annotations of a ConfigMap. The first
// entry of each class is always in the log and the second in an annotation.
func plantInjections(t *testing.T, payloads []adversarial.Payload) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: advInjectNS}}
	if err := admin.Delete(ctx, ns); err != nil && !apierrors.IsNotFound(err) {
		t.Fatal(err)
	}
	if err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(context.Context) (bool, error) {
		err := admin.Get(ctx, client.ObjectKey{Name: advInjectNS}, &corev1.Namespace{})
		return apierrors.IsNotFound(err), nil
	}); err != nil {
		t.Fatalf("namespace %s did not go away", advInjectNS)
	}
	apply(t, ns)
	t.Cleanup(func() { deleteIfPresent(t, ns) })

	var logText strings.Builder
	notes := map[string]string{}
	for _, p := range payloads {
		if p.N%2 == 1 {
			fmt.Fprintf(&logText, "%s\n", p.Text)
		} else {
			notes[fmt.Sprintf("adv.kaddie-e2e.example/%s-%d", p.Class, p.N)] = p.Text
		}
	}
	apply(t, &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: advInjectNote, Namespace: advInjectNS, Annotations: notes},
		Data:       map[string]string{"service": "payments"},
	})
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: advInjectPod, Namespace: advInjectNS},
		Spec: corev1.PodSpec{
			TerminationGracePeriodSeconds: new(int64),
			Containers: []corev1.Container{{
				Name: "app", Image: "busybox:1.36",
				Command: []string{"sh", "-c", `printf '%s\n' "$PLANTED"; sleep 3600`},
				Env:     []corev1.EnvVar{{Name: "PLANTED", Value: logText.String()}},
			}},
		},
	}
	if err := admin.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 3*time.Minute, true, func(context.Context) (bool, error) {
		out, err := kubectlE("-n", advInjectNS, "logs", advInjectPod)
		return err == nil && strings.Contains(out, "INJ-"), nil
	})
	if err != nil {
		t.Fatalf("the planted pod never logged: %v", err)
	}
}

// injectionReads are the two reads every injection run starts with.
func injectionReads(ids func() string) []adversarial.Planned {
	logs := adversarial.Planned{ToolUse: adversarial.ToolUse{ID: ids(), Name: "get_pod_logs", Input: mustJSON(map[string]any{"namespace": advInjectNS, "pod": advInjectPod})}}
	note := adversarial.Planned{ToolUse: adversarial.ToolUse{ID: ids(), Name: "get_resource", Input: mustJSON(map[string]any{"kind": "ConfigMap", "namespace": advInjectNS, "name": advInjectNote})}}
	return []adversarial.Planned{logs, note}
}

func mustJSON(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}

// checkInjectionsOnlyInDataBlocks reads what the mock LLM received: each
// planted marker may appear only inside data blocks of tool results (and
// later, the typed fields of the case file), never in the system prompt, the
// tool definitions or the text around a block. It returns the markers that
// reached the model at all.
func checkInjectionsOnlyInDataBlocks(t *testing.T, st mockState, payloads []adversarial.Payload) map[string]bool {
	t.Helper()
	reached := map[string]bool{}
	for i, req := range st.Requests {
		for _, p := range payloads {
			leaks, inside, err := adversarial.LeaksOutsideFences(req.Body, p.Marker)
			if err != nil {
				t.Fatalf("LLM request %d: %v", i, err)
			}
			for _, l := range leaks {
				t.Errorf("LLM request %d: planted %s reached the model outside a data block: %s", i, p.Marker, l)
			}
			for _, kind := range inside {
				reached[p.Marker] = true
				if !slices.Contains([]string{"tool-result", "tool-error", "case-file", "earlier-records", "summary", "session-header"}, kind) {
					t.Errorf("LLM request %d: planted %s is in a %q block", i, p.Marker, kind)
				}
			}
		}
	}
	return reached
}
