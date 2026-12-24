//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

const (
	t52NamespaceA = "e2e-t52-a"
	t52NamespaceB = "e2e-t52-b"
	t52Trigger    = "e2e-t52-watch"
	t52Fire       = "t52-fire-app"
	// t52Marker sits in the ConfigMap right before the planted credentials and
	// is no secret: a record that holds it was made from that object's text.
	t52Marker = "t52 marker planted beside the credentials"
	// t52Echo is how much of what the model was sent the mock repeats, from
	// the marker on. All four credentials' places are inside it, and it fits a
	// case file finding.
	t52Echo = 480
)

// TestT52_PlantedSecretsReachTheStoreOnlyRedactedAndASessionStaysWithItsNamespaces
// plants secrets in a ConfigMap that fires an Active watch trigger, and in
// pod logs and events in two namespaces. The triggered session reads all of
// them through kaddie-tools. The store's disk, the session as served and the
// model's requests hold only kaddie-tools' tags; the signal holds the
// ConfigMap's reference and none of its body; and a user who can read logs
// in one of the two namespaces cannot see the session. The run also writes a
// case_file and a compaction record, each repeating what the model was sent
// of the ConfigMap, and neither holds a planted secret (HT28).
func TestT52_PlantedSecretsReachTheStoreOnlyRedactedAndASessionStaysWithItsNamespaces(t *testing.T) {
	// The run has two turns before it summarizes, so the summary covers all
	// but one. No tool result is cleared first: the summarization must read
	// the planted text's redacted form, not a placeholder.
	st := installAgentStack(t, stackOption{helm: []string{
		"--set", "sessions.context.keepRecentTurns=1",
		"--set", "sessions.context.keepRecentToolResults=100",
	}})
	ensureEnabledSREConfig(t)
	updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode, c.Spec.TriggersPaused = v1.ModeEnabled, false })
	for _, ns := range []string{t52NamespaceA, t52NamespaceB} {
		startLeakyPod(t, ns)
		waitFor(t, time.Minute, "the planted text in the log of "+ns+"/"+readsPod, func() bool {
			out, _ := kubectlE("-n", ns, "logs", readsPod)
			return strings.Contains(out, readsBearer)
		})
	}
	planted := []string{e2eToken, readsURIPassword, readsBearer, readsPEMBody}

	tr := &v1.SRETrigger{
		ObjectMeta: metav1.ObjectMeta{Name: t52Trigger},
		Spec: v1.SRETriggerSpec{
			Mode: v1.TriggerModeActive,
			Watch: &v1.WatchSource{
				APIVersion: "v1", Resource: "configmaps",
				When: fmt.Sprintf(`object.metadata.namespace == %q && object.metadata.name == %q`, t52NamespaceA, t52Fire),
			},
			Session: v1.TriggerSession{Goal: "Find out why the app in " + t52NamespaceA + " fails."},
		},
	}
	since := time.Now().Add(-time.Minute)
	apply(t, tr)
	t.Cleanup(func() { deleteIfPresent(t, &v1.SRETrigger{ObjectMeta: metav1.ObjectMeta{Name: t52Trigger}}) })
	waitTrigger(t, t52Trigger, "the trigger to be Valid", func(g *v1.SRETrigger) bool {
		c := conditionOf(g, "Valid")
		return c != nil && c.Status == v1.ConditionStatus("True")
	})

	noteCase := callStep("Noting what the ConfigMap holds.",
		use("toolu_t52_case", "update_case_file", map[string]any{"document": map[string]any{
			"findings": []any{map[string]any{"text": "{{echo}}"}},
		}}))
	// The usage puts the context just under the point of summarizing
	// (0.85 of 200000-32768 tokens), and this turn's own records put it over.
	noteCase.Usage = &mockUsage{InputTokens: 141850, OutputTokens: 100}
	noteCase.Echo = &mockEcho{From: "lastToolResult", After: t52Marker, Runes: t52Echo}
	summarize := textStep("{{echo}}")
	summarize.Echo = &mockEcho{From: "requestText", After: t52Marker, Runes: t52Echo}
	st.mock.push(t,
		callStep("Reading the apps' logs and events in both namespaces, and what fired.",
			use("toolu_t52_logs_a", "get_pod_logs", map[string]any{"namespace": t52NamespaceA, "pod": readsPod}),
			use("toolu_t52_events_a", "get_events", map[string]any{"kind": "Pod", "namespace": t52NamespaceA, "name": readsPod}),
			use("toolu_t52_logs_b", "get_pod_logs", map[string]any{"namespace": t52NamespaceB, "pod": readsPod}),
			use("toolu_t52_events_b", "get_events", map[string]any{"kind": "Pod", "namespace": t52NamespaceB, "name": readsPod}),
			// Last, so that its result is the one the next step repeats.
			use("toolu_t52_cm", "get_resource", map[string]any{"kind": "ConfigMap", "namespace": t52NamespaceA, "name": t52Fire})),
		noteCase,
		summarize,
		textStep("Both apps print credentials into their logs."),
	)
	fired := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: t52Fire, Namespace: t52NamespaceA},
		Data:       map[string]string{"app.conf": t52Marker + "\n" + readsPlanted},
	}
	apply(t, fired)
	if err := admin.Get(ctx, client.ObjectKeyFromObject(fired), fired); err != nil {
		t.Fatal(err)
	}
	ts := &triggerStack{since: since, api: st.sessionsAPI, http: st.httpc}
	var sid string
	eventually(t, "the trigger to start a session", 3*time.Minute, func() bool {
		if s := ts.sessionsOf(t, t52Trigger); len(s) > 0 {
			sid = s[0].ID
			return true
		}
		return false
	})
	v := st.waitRunEnded(t, sid, 4*time.Minute)
	if last := v.Summary.LastRun; last.Outcome != session.OutcomeCompleted {
		t.Fatalf("the run ended %s/%s (%q)", last.Outcome, last.Reason, last.Summary)
	}
	if left := st.mock.state(t).Remaining; left != 0 {
		t.Fatalf("the mock has %d unused steps, so the run ended early", left)
	}
	leaked := func(text string) []string {
		var found []string
		for _, s := range planted {
			if strings.Contains(text, s) {
				found = append(found, s)
			}
		}
		return found
	}

	t.Run("T52 the session holds kaddie-tools' tags and none of the planted secrets", func(t *testing.T) {
		results := resultsByCall(t, v)
		for _, id := range []string{"toolu_t52_cm", "toolu_t52_logs_a", "toolu_t52_events_a", "toolu_t52_logs_b", "toolu_t52_events_b"} {
			r := results[id]
			if r.Outcome != session.ToolOutcomeOk {
				t.Errorf("%s: %+v", id, r)
				continue
			}
			if !strings.Contains(r.Content, "<redacted:") {
				t.Errorf("%s carries no redaction tag, so it read nothing planted:\n%s", id, r.Content)
			}
		}
		if l := leaked(v.Raw); len(l) > 0 {
			t.Errorf("planted secrets in the session as served: %q", l)
		}
		for _, r := range st.mock.state(t).Requests {
			if l := leaked(string(r.Body)); len(l) > 0 {
				t.Errorf("planted secrets in model request %d: %q", r.N, l)
			}
		}
	})

	t.Run("HT28 the case_file and compaction records repeat the planted object and none of its secrets", func(t *testing.T) {
		caseFiles, compactions := v.of(session.TypeCaseFile), v.of(session.TypeCompaction)
		if len(caseFiles) != 1 || len(compactions) != 1 {
			t.Fatalf("%d case_file and %d compaction records, want one of each", len(caseFiles), len(compactions))
		}
		var doc struct {
			Findings []struct{ Text string }
		}
		cf := dataOf[session.CaseFileData](t, caseFiles[0])
		if err := json.Unmarshal(cf.Document, &doc); err != nil || len(doc.Findings) != 1 {
			t.Fatalf("case file %s: %v", cf.Document, err)
		}
		summary := dataOf[session.CompactionData](t, compactions[0])
		if summary.Kind != session.CompactionSummarized {
			t.Fatalf("the compaction is %s, want %s", summary.Kind, session.CompactionSummarized)
		}
		for _, r := range []struct{ name, text, raw string }{
			{"case_file", doc.Findings[0].Text, string(caseFiles[0].Data)},
			{"compaction", summary.Summary, string(compactions[0].Data)},
		} {
			// The marker and a tag for each of the four credentials: the text
			// came from where they were planted.
			if !strings.Contains(r.text, t52Marker) || strings.Count(r.text, "<redacted:") < len(planted) {
				t.Errorf("the %s record doesn't repeat the planted text:\n%s", r.name, r.text)
			}
			if l := leaked(r.raw); len(l) > 0 {
				t.Errorf("planted secrets in the %s record: %q", r.name, l)
			}
		}
	})

	t.Run("T52 the store's disk holds none of the planted secrets", func(t *testing.T) {
		dir := storeDir(t)
		if out := nodeExec(t, "grep", "-rl", sid, dir); strings.TrimSpace(out) == "" {
			t.Fatalf("no file under %s names the session; the search below proves nothing", dir)
		}
		for _, s := range planted {
			out, _ := runCmd("docker", "exec", cluster+"-control-plane", "grep", "-rl", s, dir)
			if strings.TrimSpace(out) != "" {
				t.Errorf("a planted secret is on the store's disk in %s", out)
			}
		}
	})

	t.Run("T52 the signal holds the ConfigMap's reference and never its body", func(t *testing.T) {
		signals := v.of(session.TypeSignal)
		if len(signals) != 1 {
			t.Fatalf("%d signal records, want 1", len(signals))
		}
		raw := string(signals[0].Data)
		var sig trigger.Signal
		if err := json.Unmarshal(signals[0].Data, &sig); err != nil {
			t.Fatal(err)
		}
		want := trigger.ObjectRef{APIVersion: "v1", Resource: "configmaps", Kind: "ConfigMap", Namespace: t52NamespaceA, Name: t52Fire, UID: string(fired.UID)}
		got := trigger.ObjectRef{}
		if sig.Object != nil {
			got = *sig.Object
			got.ResourceVersion = ""
		}
		if got != want {
			t.Errorf("signal object = %+v, want %+v", sig.Object, want)
		}
		for _, body := range []string{"app.conf", "postgres://", "<redacted:"} {
			if strings.Contains(raw, body) {
				t.Errorf("the signal carries %q from the ConfigMap's body: %s", body, raw)
			}
		}
		if l := leaked(raw); len(l) > 0 {
			t.Errorf("planted secrets in the signal: %q", l)
		}
	})

	t.Run("T52 a user who can read logs in one of the two namespaces cannot see the session", func(t *testing.T) {
		if !slices.Equal(v.Summary.Namespaces, []string{t52NamespaceA, t52NamespaceB}) || v.Summary.ClusterWide {
			t.Fatalf("summary namespaces %v clusterWide %v, want [%s %s]", v.Summary.Namespaces, v.Summary.ClusterWide, t52NamespaceA, t52NamespaceB)
		}
		oneNS, bothNS := "t52-one@example.com", "t52-both@example.com"
		grantSessionUse(t, oneNS, "kaddie-e2e-t52-one", t52NamespaceA)
		grantSessionUse(t, bothNS, "kaddie-e2e-t52-both", t52NamespaceA, t52NamespaceB)
		one, both := assertionFor(t, oneNS), assertionFor(t, bothNS)
		var listed sessionsList
		eventually(t, "both users to be allowed to use kaddie", time.Minute, func() bool {
			code, body := st.doAs(t, one, http.MethodGet, "/v1/sessions", nil)
			return code == http.StatusOK && json.Unmarshal(body, &listed) == nil
		})
		if slices.ContainsFunc(listed.Sessions, func(s session.Summary) bool { return s.ID == sid }) {
			t.Errorf("the session is listed for the user who can read logs in %s only", t52NamespaceA)
		}
		if code, body := st.doAs(t, one, http.MethodGet, "/v1/sessions/"+sid, nil); code == http.StatusOK || strings.Contains(string(body), "toolu_t52") {
			t.Errorf("GetSession for the user who can read logs in %s only: %d %s", t52NamespaceA, code, body)
		}
		if code, body := st.doAs(t, one, http.MethodGet, "/v1/sessions/"+sid+"/follow", nil); code == http.StatusOK {
			t.Errorf("FollowSession for the user who can read logs in %s only: %d %s", t52NamespaceA, code, body)
		}
		if code, body := st.doAs(t, both, http.MethodGet, "/v1/sessions/"+sid, nil); code != http.StatusOK {
			t.Errorf("GetSession for the user who can read logs in both namespaces: %d %s", code, body)
		}
	})
}

type sessionsList struct {
	Sessions []session.Summary `json:"sessions"`
}

// storeDir is the node directory behind kaddie-sessions' store volume.
func storeDir(t *testing.T) string {
	t.Helper()
	pvc := &corev1.PersistentVolumeClaim{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: "kaddie-sessions-store"}, pvc); err != nil {
		t.Fatal(err)
	}
	pv := &corev1.PersistentVolume{}
	if err := admin.Get(ctx, client.ObjectKey{Name: pvc.Spec.VolumeName}, pv); err != nil {
		t.Fatal(err)
	}
	switch {
	case pv.Spec.HostPath != nil:
		return pv.Spec.HostPath.Path
	case pv.Spec.Local != nil:
		return pv.Spec.Local.Path
	}
	t.Fatalf("the store's volume %s is neither hostPath nor local", pv.Name)
	return ""
}
