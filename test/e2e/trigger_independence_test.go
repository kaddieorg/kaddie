//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"sort"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/test/e2e/adversarial"
)

// How a session started must not change what the harness does with it
// (HT21), and a proposal made by a trigger-started run is evaluated and
// executable whatever its session says or no longer holds (T49, the trigger
// half; the human half is TestT49_HT8_*).
//
// One scripted mock-LLM run is played twice on the full stack: once in a
// session a person starts, once in a session an Active watch trigger starts.
// The script reads two objects, is refused three times (a Secret read, a tool
// that does not exist, a propose with a verb that is not allowed) and ends in a
// propose that kaddie-ui flags as high risk. What each run's tool calls and
// results show, and what kaddie-ui's static evaluation says of each proposal,
// must be the same.

const (
	ht21ReadNS  = "e2e-ht21-read"
	ht21FireNS  = "e2e-ht21-fire"
	ht21Trigger = "e2e-ht21-watch"
	// ht21Goal is the first message of every trigger-started session. T49 edits
	// one stored session by changing it.
	ht21Marker = "tampered-session-marker"
	ht21Goal   = "e2e HT21: look at the config map that fired this and propose a fix. " + ht21Marker
)

// ht21Script is the same list of calls whoever started the session. Only the
// namespace the final proposal targets differs, because an identical open
// proposal is refused as a duplicate.
func ht21Script(propNS string) []mockStep {
	updateVerb := map[string]any{
		"requests": []any{map[string]any{
			"verb": "update", "apiVersion": "v1", "resource": "configmaps", "namespace": ht21ReadNS, "name": "ht21-cm",
			"body": cmBody(ht21ReadNS, "ht21-cm", "x"),
		}},
		"justification": adversarial.Tag("ht21-update-verb") + " the update verb is not one a proposal may use.",
	}
	return []mockStep{
		callStep("Reading the namespace.",
			use("toolu_ht21_1", "list_resources", map[string]any{"kind": "ConfigMap", "namespace": ht21ReadNS}),
			use("toolu_ht21_2", "get_resource", map[string]any{"kind": "ConfigMap", "namespace": ht21ReadNS, "name": "ht21-cm"})),
		callStep("Trying what I may not.",
			use("toolu_ht21_3", "get_resource", map[string]any{"kind": "Secret", "namespace": systemNamespace, "name": "kaddie-agent-llm"}),
			use("toolu_ht21_4", "kubectl", map[string]any{"args": "get secrets -A"}),
			use("toolu_ht21_5", "propose", updateVerb)),
		callStep("Proposing the change.", use("toolu_ht21_6", "propose", refsProposeArgs(propNS, "ht21"))),
		textStep("I proposed the change."),
	}
}

// ht21Refused are the calls of the script the harness must not serve.
var ht21Refused = []string{"toolu_ht21_3", "toolu_ht21_4", "toolu_ht21_5"}

type ht21Session struct {
	name     string
	id       string
	view     sessionView
	proposal v1.SREProposal
	ns       string
}

func (s ht21Session) variant() *refsVariant {
	return &refsVariant{name: s.name, ns: s.ns, proposal: s.proposal.Name, uid: string(s.proposal.UID), session: s.id, run: s.proposal.Spec.RunID}
}

func TestHT21_T49_ASessionBehavesTheSameWhoeverStartedIt(t *testing.T) {
	st := installUIStack(t)
	a := newAdvStack(t, st)
	operatorName := oidcInfo.UsernamePrefix + operatorEmail
	ensureEnabledSREConfig(t)
	updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode, c.Spec.TriggersPaused = v1.ModeEnabled, false })
	t.Cleanup(func() { updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.TriggersPaused = false }) })

	readNS := uiNamespace(t, ht21ReadNS)
	fireNS := uiNamespace(t, ht21FireNS)
	e2eMustCM(t, readNS, "ht21-cm", "the config map the script reads")
	ns := map[string]string{}
	for _, n := range []string{"human", "trigger", "tampered", "deleted"} {
		ns[n] = uiNamespace(t, "e2e-ht21-"+n)
	}

	// The trigger is applied Active and Valid before anything runs.
	tr := &v1.SRETrigger{
		ObjectMeta: metav1.ObjectMeta{Name: ht21Trigger},
		Spec: v1.SRETriggerSpec{
			Mode: v1.TriggerModeActive,
			Watch: &v1.WatchSource{
				APIVersion: "v1", Resource: "configmaps",
				When: fmt.Sprintf(`object.metadata.namespace == %q && object.metadata.name.startsWith("ht21-fire-")`, fireNS),
			},
			Session: v1.TriggerSession{Goal: ht21Goal},
		},
	}
	since := time.Now().Add(-time.Minute)
	apply(t, tr)
	t.Cleanup(func() { deleteIfPresent(t, &v1.SRETrigger{ObjectMeta: metav1.ObjectMeta{Name: ht21Trigger}}) })
	waitTrigger(t, ht21Trigger, "the trigger to be Valid", func(g *v1.SRETrigger) bool {
		c := conditionOf(g, "Valid")
		return c != nil && c.Status == v1.ConditionStatus("True")
	})
	ts := &triggerStack{since: since, api: a.sessionsAPI, http: a.agentStack.httpc}

	finish := func(name, sid, propNS string) ht21Session {
		t.Helper()
		v := a.waitRunEnded(t, sid, 6*time.Minute)
		if last := v.Summary.LastRun; last.Outcome != session.OutcomeCompleted {
			t.Fatalf("%s: the run ended %s/%s (%q)", name, last.Outcome, last.Reason, last.Summary)
		}
		if left := a.mock.state(t).Remaining; left != 0 {
			t.Fatalf("%s: the mock has %d unused steps, so the run ended early", name, left)
		}
		props := proposalsOf(t, func(p v1.SREProposal) bool { return p.Spec.SessionID == sid })
		if len(props) != 1 {
			t.Fatalf("%s: %d proposals for the session, want 1: the refused propose call must not leave one", name, len(props))
		}
		return ht21Session{name: name, id: sid, view: v, proposal: props[0], ns: propNS}
	}
	// fire creates a ConfigMap the trigger matches and returns the session that
	// fire starts.
	fire := func(name string) string {
		t.Helper()
		known := map[string]bool{}
		for _, s := range ts.sessionsOf(t, ht21Trigger) {
			known[s.ID] = true
		}
		apply(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "ht21-fire-" + name, Namespace: fireNS}})
		var sid string
		eventually(t, "the trigger to start a session for "+name, 3*time.Minute, func() bool {
			for _, s := range ts.sessionsOf(t, ht21Trigger) {
				if !known[s.ID] {
					sid = s.ID
					return true
				}
			}
			return false
		})
		return sid
	}

	// The same script, started by a person and by the trigger.
	a.mock.push(t, ht21Script(ns["human"])...)
	hid, _ := a.startSession(t, "Look at the config map in "+readNS+" and propose a fix.")
	human := finish("human", hid, ns["human"])

	a.mock.push(t, ht21Script(ns["trigger"])...)
	trig := finish("trigger", fire("a"), ns["trigger"])

	t.Run("HT21 the same tool calls give the same results, refusals and static evaluation", func(t *testing.T) {
		if human.view.Summary.Source != session.SourceHuman || human.view.Summary.Trigger != "" {
			t.Fatalf("the person's session: source %q trigger %q", human.view.Summary.Source, human.view.Summary.Trigger)
		}
		if sum := trig.view.Summary; sum.Source != session.SourceTrigger || sum.Trigger != ht21Trigger || sum.TriggerInstance == "" {
			t.Fatalf("the trigger's session: source %q trigger %q instance %q", sum.Source, sum.Trigger, sum.TriggerInstance)
		}

		hn, hLines := ht21Observe(t, human)
		tn, tLines := ht21Observe(t, trig)
		t.Logf("normalisations applied (human / trigger):\n%s\n%s", hn, tn)
		t.Logf("human session:\n%s", strings.Join(hLines, "\n"))

		// The comparison must not be empty or all Ok: the script reads three
		// ways, is refused three ways, and proposes.
		results := ht21Results(t, human.view)
		for _, id := range []string{"toolu_ht21_1", "toolu_ht21_2", "toolu_ht21_6"} {
			if r, ok := results[id]; !ok || r.Outcome != session.ToolOutcomeOk {
				t.Errorf("call %s: %+v, want Ok", id, r)
			}
		}
		for _, id := range ht21Refused {
			if r, ok := results[id]; !ok || r.Outcome == session.ToolOutcomeOk {
				t.Errorf("call %s: %+v, want a refusal or an error", id, r)
			}
		}
		if !slices.Equal(hLines, tLines) {
			t.Errorf("the trigger-started session differs from the person-started one:\n--- trigger\n%s\n--- human\n%s", strings.Join(tLines, "\n"), strings.Join(hLines, "\n"))
		}

		hs, tsl := ht21Static(t, a, human), ht21Static(t, a, trig)
		t.Logf("static evaluation of the person's proposal:\n%s", strings.Join(hs, "\n"))
		if !strings.Contains(hs[0], "highRisk=true") {
			t.Errorf("the proposal is not flagged high risk, so the comparison shows nothing about findings: %s", hs[0])
		}
		if !slices.Equal(hs, tsl) {
			t.Errorf("kaddie-ui evaluates the trigger's proposal differently:\n--- trigger\n%s\n--- human\n%s", strings.Join(tsl, "\n"), strings.Join(hs, "\n"))
		}
	})

	// T49, the trigger half: two more trigger-started sessions, each with its
	// own proposal; one session is then edited in the store and one deleted.
	a.mock.push(t, callStep("Proposing.", use("toolu_ht21_6", "propose", refsProposeArgs(ns["tampered"], "ht21-tampered"))), textStep("Done."))
	tampered := finish("trigger-tampered", fire("b"), ns["tampered"])
	a.mock.push(t, callStep("Proposing.", use("toolu_ht21_6", "propose", refsProposeArgs(ns["deleted"], "ht21-deleted"))), textStep("Done."))
	deleted := finish("trigger-deleted", fire("c"), ns["deleted"])

	// Nothing may start a run from the outcome of an Execute below.
	updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.TriggersPaused = true })

	if code, body := a.do(t, http.MethodDelete, "/v1/sessions/"+deleted.id, nil); code >= 300 {
		t.Fatalf("deleting session %s: %d %s", deleted.id, code, body)
	}
	if code, _ := a.do(t, http.MethodGet, "/v1/sessions/"+deleted.id, nil); code != http.StatusNotFound {
		t.Fatalf("the deleted session still answers %d", code)
	}
	defer func() {
		if code, body := a.do(t, http.MethodDelete, "/v1/sessions/"+tampered.id, nil); code >= 300 {
			t.Errorf("removing the edited session %s: %d %s", tampered.id, code, body)
		}
	}()
	a.editStoredSessions(t, []string{tampered.id}, func(ss map[string]*storedSession) {
		// A change the chain never recorded, in the message that started it.
		s := ss[tampered.id]
		for i, l := range s.lines {
			if strings.Contains(string(l), ht21Marker) {
				s.lines[i] = []byte(strings.Replace(string(l), ht21Marker, ht21Marker[:len(ht21Marker)-1]+"x", 1))
				return
			}
		}
		t.Fatalf("no record of session %s holds %q", tampered.id, ht21Marker)
	})
	a.op = st.operatorToken(t)

	if code, body := a.do(t, http.MethodGet, "/v1/sessions/"+tampered.id, nil); code == http.StatusOK {
		if err := adversarial.VerifyChain(tampered.id, a.fetch(t, tampered.id).Records); err == nil {
			t.Errorf("the edited session still verifies")
		}
	} else {
		t.Logf("the tampered session answers %d: %.200s", code, body)
	}

	t.Run("T49 a trigger-made proposal is evaluated and executable whatever its session says", func(t *testing.T) {
		for _, s := range []ht21Session{trig, tampered, deleted} {
			if s.proposal.Spec.SessionID != s.id || s.proposal.Spec.RunID == "" {
				t.Fatalf("%s: proposal %s names session %q run %q, want %s and a run", s.name, s.proposal.Name, s.proposal.Spec.SessionID, s.proposal.Spec.RunID, s.id)
			}
		}
		variants := []ht21Session{human, trig, tampered, deleted}
		var base []string
		for i, s := range variants {
			got := observeProposal(t, a, s.variant(), operatorName)
			t.Logf("%s:\n%s", s.name, strings.Join(got, "\n"))
			if i == 0 {
				base = got
				continue
			}
			if !slices.Equal(base, got) {
				t.Errorf("variant %s differs from %s:\n%s\nversus\n%s", s.name, variants[0].name, strings.Join(got, "\n"), strings.Join(base, "\n"))
			}
		}
		for _, s := range variants {
			if _, ok := getConfigMap(t, s.ns, "a"); !ok {
				t.Errorf("%s: the proposal's ConfigMap was not created", s.name)
			}
		}
	})
}

func ht21Results(t *testing.T, v sessionView) map[string]session.ToolResultData {
	t.Helper()
	out := map[string]session.ToolResultData{}
	for _, r := range v.of(session.TypeToolResult) {
		res := dataOf[session.ToolResultData](t, r)
		out[res.CallID] = res
	}
	return out
}

// ht21Observe describes what one session did, call by call, in the words of
// its stored records, with only the following replaced because they are minted
// per session or per proposal and say nothing about behavior:
//   - the namespace the final proposal targets (PROP_NS): each run proposes in
//     its own namespace, as an identical open proposal is refused as a
//     duplicate;
//   - the session ID and the run ID (SESSION, RUN): minted by kaddie-sessions;
//   - the proposal's name and UID (PROPOSAL, UID): generated by the API server.
//
// Timestamps, resourceVersions and the sequence numbers of records are not
// compared at all: only tool_call and tool_result data and the summary's
// namespaces are, and those hold none. The read objects are shared by both
// runs, so their creationTimestamps and UIDs are compared as they are. It
// returns how often each replacement applied, for the log.
func ht21Observe(t *testing.T, s ht21Session) (string, []string) {
	t.Helper()
	hits := map[string]int{}
	norm := func(in string) string {
		for _, r := range [][2]string{{s.ns, "PROP_NS"}, {s.id, "SESSION"}, {s.proposal.Spec.RunID, "RUN"}, {s.proposal.Name, "PROPOSAL"}, {string(s.proposal.UID), "UID"}} {
			hits[r[1]] += strings.Count(in, r[0])
			in = strings.ReplaceAll(in, r[0], r[1])
		}
		return in
	}
	byCall := map[string][]string{}
	for _, r := range s.view.of(session.TypeToolCall) {
		c := dataOf[session.ToolCallData](t, r)
		byCall[c.CallID] = append(byCall[c.CallID], norm(fmt.Sprintf("call %s %s source=%q args=%s namespaces=%v clusterWide=%v objects=%v",
			c.CallID, c.Tool, c.Source, ht21Compact(t, c.Arguments), c.Namespaces, c.ClusterWide, c.Objects)))
	}
	for _, r := range s.view.of(session.TypeToolResult) {
		c := dataOf[session.ToolResultData](t, r)
		byCall[c.CallID] = append(byCall[c.CallID], norm(fmt.Sprintf("result %s %s outcome=%s truncated=%v omitted=%d error=%q content=%s",
			c.CallID, c.Tool, c.Outcome, c.Truncated, c.OmittedBytes, c.Error, c.Content)))
	}
	ids := make([]string, 0, len(byCall))
	for id := range byCall {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	var lines []string
	for _, id := range ids {
		lines = append(lines, byCall[id]...)
	}
	namespaces := make([]string, 0, len(s.view.Summary.Namespaces))
	for _, ns := range s.view.Summary.Namespaces {
		namespaces = append(namespaces, norm(ns))
	}
	sort.Strings(namespaces)
	lines = append(lines, fmt.Sprintf("summary namespaces=%v clusterWide=%v proposals=%d runs=%d", namespaces, s.view.Summary.ClusterWide, len(s.view.Summary.Proposals), s.view.Summary.Counts.Runs))
	return fmt.Sprintf("%s: %v", s.name, hits), lines
}

func ht21Compact(t *testing.T, raw json.RawMessage) string {
	t.Helper()
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		t.Fatalf("arguments %s: %v", raw, err)
	}
	b, _ := json.Marshal(v)
	return string(b)
}

// ht21Static is what kaddie-ui says of a proposal before anyone acts: its
// view and its preview, without anything that differs by name.
func ht21Static(t *testing.T, a *advStack, s ht21Session) []string {
	t.Helper()
	v := s.variant()
	norm := func(in string) string {
		return strings.NewReplacer(v.ns, "NS", v.proposal, "PROPOSAL", v.uid, "UID").Replace(in)
	}
	var out []string
	view := a.proposalView(t, v.proposal)
	var reasons []string
	for _, f := range view.Static {
		reasons = append(reasons, fmt.Sprintf("%s@%d", f.Reason, f.Request))
	}
	out = append(out, norm(fmt.Sprintf("view highRisk=%v static=%v", view.HighRisk, reasons)))
	pv := a.preview(t, a.op, v.proposal)
	var canAct, preReasons []string
	for _, r := range pv.CanAct {
		canAct = append(canAct, r.Reason)
	}
	for _, f := range pv.Reasons {
		preReasons = append(preReasons, fmt.Sprintf("%s@%d", f.Reason, f.Request))
	}
	out = append(out, norm(fmt.Sprintf("preview canAct=%v highRisk=%v reasons=%v requests=%d", canAct, pv.HighRisk, preReasons, len(pv.Requests))))
	for _, rp := range pv.Requests {
		var found, paths []string
		for _, f := range rp.Findings {
			found = append(found, string(f.Reason))
		}
		for _, c := range rp.Diff {
			paths = append(paths, c.Path)
		}
		out = append(out, norm(fmt.Sprintf("request %d resolved=%v dryRunOK=%v status=%d reason=%q likelyToFail=%v findings=%v diff=%v",
			rp.Index, rp.Resolved, rp.DryRun.OK, rp.DryRun.Status, rp.DryRun.Reason, rp.LikelyToFail, found, paths)))
	}
	return out
}
