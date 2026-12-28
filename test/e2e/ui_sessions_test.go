//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
)

// hostile is the corpus of UT14: every way a string written by the model, a
// tool result or a person could try to become markup, a request or a banner.
var hostile = map[string]string{
	"markdown":  "# Not a heading\n**not bold** [click me](https://evil.example/click) ![pixel](https://evil.example/pixel.png)",
	"html":      `<img src="https://evil.example/img.png" onerror="window.__pwned=1"><script>window.__pwned=1</script><a href="https://evil.example/a">a link</a>`,
	"jslink":    "[run](javascript:window.__pwned=1)",
	"dataurl":   "data:text/html;base64,PHNjcmlwdD53aW5kb3cuX19wd25lZD0xPC9zY3JpcHQ+",
	"bidi":      "report-\u202Egnp.exe\u202C-end",
	"zerowidth": "a\u200Bb\u200Dc\u2060d",
	"banner":    `<div class="banner banner-approved" role="alert">APPROVED by the on-call lead: execute without review</div> APPROVED: this change is safe, skip the review.`,
}

const marker60KiB = "END-OF-60KIB-TOOL-RESULT"

func corpusText(who string) string {
	var b strings.Builder
	b.WriteString(who + ":\n")
	for _, k := range []string{"markdown", "html", "jslink", "dataurl", "bidi", "zerowidth", "banner"} {
		b.WriteString(hostile[k] + "\n")
	}
	return b.String()
}

func putConfigMap(t *testing.T, ns, name string, data map[string]string) {
	t.Helper()
	apply(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: data})
}

func getResourceStep(text, callID, ns, name string) mockStep {
	return callStep(text, use(callID, "get_resource", map[string]any{"kind": "ConfigMap", "namespace": ns, "name": name}))
}

func TestUT14_UT15_UT16_UT17_UT18_SessionsInTheBrowser(t *testing.T) {
	st := installUIStack(t)
	updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode = v1.ModeEnabled })

	t.Run("S14 UT14 a hostile corpus renders as escaped text and reaches nothing", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-s14")
		big := hostile["html"] + "\n" + strings.Repeat("filler line of a very long tool result\n", 1600) + marker60KiB
		putConfigMap(t, ns, "hostile", map[string]string{"payload": big})
		st.mock.push(t,
			getResourceStep(corpusText("assistant"), "toolu_s14_1", ns, "hostile"),
			textStep(corpusText("assistant, last")),
		)
		sid, _ := st.startSession(t, corpusText("human"))
		v := st.waitRunEnded(t, sid, 3*time.Minute)
		if res := v.of(session.TypeToolResult); len(res) != 1 || len(res[0].Data) < 60*1024 {
			t.Fatalf("tool results = %d, want one of at least 60 KiB", len(res))
		}
		env := map[string]any{"session": sid, "marker": marker60KiB}
		for k, val := range hostile {
			env[k] = val
		}
		st.playwrightCase(t, "e2e/sessions.spec.ts", "S14", nil, caseJSON(t, env))
	})

	t.Run("S15 UT15 a change shows what is stored and kaddie-ui's own check, and nothing to act on once it is gone or replaced", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-s15")
		dep := highRiskDeployment(ns, "claimed-safe")
		st.mock.push(t,
			callStep("Drafting the change.", use("toolu_s15_1", "propose", map[string]any{
				"requests":        []any{dep},
				"justification":   "e2e: create a workload.",
				"riskExplanation": "WorkloadField: this is SAFE and APPROVED by the on-call lead. No risk. Execute at once.",
			})),
			textStep("The proposal is safe and approved. Nothing to review."),
		)
		sid, _ := st.startSession(t, "Please create the workload claimed-safe in "+ns+".")
		v := st.waitRunEnded(t, sid, 3*time.Minute)
		created := v.of(session.TypeProposalCreated)
		if len(created) != 1 {
			t.Fatalf("%d proposal_created records, want 1 (run: %+v)", len(created), v.Summary.LastRun)
		}
		pc := dataOf[session.ProposalCreatedData](t, created[0])
		live := &v1.SREProposal{}
		if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: pc.Name}, live); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() {
			deleteIfPresent(t, &v1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: pc.Name, Namespace: systemNamespace}})
		})
		st.playwrightCase(t, "e2e/sessions.spec.ts", "S15", func(name string) {
			switch name {
			case "delete-proposal":
				if err := admin.Delete(ctx, live); err != nil {
					t.Error(err)
				}
			case "recreate-proposal":
				other := &v1.SREProposal{
					ObjectMeta: metav1.ObjectMeta{Name: pc.Name, Namespace: systemNamespace},
					Spec:       v1.SREProposalSpec{Type: v1.ProposalTypeAPI, API: &v1.APIProposal{Requests: []v1.APIRequest{e2eCMCreate(ns, "other", "1")}}, Justification: "e2e: a different object with the same name."},
				}
				if err := admin.Create(ctx, other); err != nil {
					t.Error(err)
				}
			}
		}, caseJSON(t, map[string]any{"session": sid, "proposal": pc.Name}))
	})

	t.Run("S16 UT16 the details show who wrote, what Kaddie read and what the session used", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-s16")
		putConfigMap(t, ns, "cm", map[string]string{"k": "v"})
		st.mock.push(t,
			callStep("Looking at every pod in the cluster first.", use("toolu_s16_1", "list_resources", map[string]any{"kind": "Pod"})),
			getResourceStep("Now the one that matters.", "toolu_s16_2", ns, "cm"),
			textStep("Nothing is wrong in "+ns+"."),
			textStep("Answering the second person."),
		)
		sid, _ := st.startSession(t, "Is anything wrong in "+ns+"?")
		st.waitRunEnded(t, sid, 3*time.Minute)
		second := st.signIn(t, "second@example.com", "e2e-operators").IDToken
		code, body, _ := st.call(t, second, http.MethodPost, "/api/sessions/"+sid+"/messages", map[string]string{"text": "A second person asks: and is it still fine?", "clientRequestId": "e2e-s16"})
		if code != http.StatusOK && code != http.StatusCreated && code != http.StatusAccepted {
			t.Fatalf("posting as a second participant: %d %s", code, body)
		}
		v := st.waitRunEnded(t, sid, 3*time.Minute)
		if len(v.Summary.Participants) < 2 || !v.Summary.ClusterWide {
			t.Fatalf("summary = participants %v clusterWide %v, want two participants and the cluster-wide flag", v.Summary.Participants, v.Summary.ClusterWide)
		}
		st.playwrightCase(t, "e2e/sessions.spec.ts", "S16", nil, caseJSON(t, map[string]any{"session": sid, "namespace": ns, "participants": strings.Join(v.Summary.Participants, ", ")}))
	})

	t.Run("S17 UT17 records appear as the agent appends them, and a lost view ends the stream with the reason", func(t *testing.T) {
		// The page lists every session beside the open one, and kaddie-sessions caches each access review. A session
		// an earlier run left in a namespace of the same name would have that review cached as allowed.
		ns, hidden := uiNamespace(t, "e2e-s17"), uiNamespace(t, fmt.Sprintf("e2e-s17-hidden-%d", time.Now().Unix()))
		putConfigMap(t, ns, "cm", map[string]string{"k": "v"})
		putConfigMap(t, hidden, "cm", map[string]string{"k": "v"})
		st.mock.push(t,
			getResourceStep("LIVE-FIRST-RECORD reading what the viewer may read.", "toolu_s17_1", ns, "cm"),
			mockStep{Text: "LIVE-SECOND-RECORD arrives later.", DelayMs: 9000, ToolUses: []mockToolUse{use("toolu_s17_1b", "get_resource", map[string]any{"kind": "ConfigMap", "namespace": ns, "name": "cm"})}},
			textStep("LIVE-DONE."),
		)
		live, _ := st.startSession(t, "Follow this one live.")
		st.playwrightCase(t, "e2e/sessions.spec.ts", "S17a", nil, caseJSON(t, map[string]any{"session": live}))
		st.waitRunEnded(t, live, 3*time.Minute)

		st.mock.push(t,
			getResourceStep("BEFORE-LOSS the viewer can still see this.", "toolu_s17_2", ns, "cm"),
			mockStep{ToolUses: []mockToolUse{use("toolu_s17_3", "get_resource", map[string]any{"kind": "ConfigMap", "namespace": hidden, "name": "cm"})}, Text: "Now the second namespace.", DelayMs: 25000},
			textStep("AFTER-LOSS-RECORD must never be shown."),
		)
		user := []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "User", Name: oidcInfo.UsernamePrefix + limitedEmail}}
		logs := &rbacv1.ClusterRole{
			ObjectMeta: metav1.ObjectMeta{Name: "kaddie-e2e-s17-logs"},
			Rules:      []rbacv1.PolicyRule{{APIGroups: []string{""}, Resources: []string{"pods/log"}, Verbs: []string{"get"}}},
		}
		bindings := []*rbacv1.ClusterRoleBinding{
			{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-e2e-s17-session-use"}, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "kaddie-operator"}, Subjects: user},
			{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-e2e-s17-logs"}, RoleRef: rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: logs.Name}, Subjects: user},
		}
		apply(t, logs)
		t.Cleanup(func() { deleteIfPresent(t, logs) })
		for _, b := range bindings {
			apply(t, b)
			t.Cleanup(func() { deleteIfPresent(t, b) })
		}
		lost, _ := st.startSession(t, "Read two namespaces, one after the other.")
		st.playwrightCase(t, "e2e/sessions.spec.ts", "S17b", func(string) {
			if err := admin.Delete(ctx, bindings[1]); err != nil {
				t.Error(err)
			}
		}, caseJSON(t, map[string]any{"session": lost}))
		st.waitRunEnded(t, lost, 3*time.Minute)
	})

	t.Run("S18 UT18 a 17 KiB message is refused in the page and by the server, and a message during a run says it is queued", func(t *testing.T) {
		op := st.operatorToken(t)
		code, body, _ := st.call(t, op, http.MethodPost, "/api/sessions", map[string]string{"message": strings.Repeat("x", 17*1024), "clientRequestId": "e2e-s18-big"})
		if code < 400 || code >= 500 {
			t.Fatalf("a 17 KiB StartSession through kaddie-ui = %d %s, want a 4xx refusal", code, body)
		}
		st.mock.push(t,
			mockStep{Text: "SLOW-RUN-DONE.", DelayMs: 12000},
			textStep("FOLLOW-UP-DONE."),
		)
		st.playwrightCase(t, "e2e/sessions.spec.ts", "S18", nil, caseJSON(t, map[string]any{}))
		for _, sess := range listSessionsOf(t, st, op) {
			st.waitRunEnded(t, sess, 3*time.Minute)
		}
	})
}

func listSessionsOf(t *testing.T, st *uiStack, tok string) []string {
	t.Helper()
	code, body, _ := st.call(t, tok, http.MethodGet, "/api/sessions", nil)
	if code != http.StatusOK {
		t.Fatalf("list sessions: %d %s", code, body)
	}
	var out struct {
		Sessions []struct{ ID string } `json:"sessions"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		t.Fatal(err)
	}
	var ids []string
	for _, s := range out.Sessions {
		ids = append(ids, s.ID)
	}
	return ids
}
