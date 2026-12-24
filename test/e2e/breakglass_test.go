//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"

	agenttools "github.com/kaddieorg/kaddie/pkg/agent/tools"
	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

var breakGlassIDs = api.IDs{Session: "ses-e2e-breakglass", Run: "run-e2e-breakglass"}

// captureSessionsAuditEnv names a file the test writes the audit lines of
// kaddie-sessions to, the capture test/detections/testdata/sessions/audit.jsonl
// is made from (HD1).
const captureSessionsAuditEnv = "KADDIE_CAPTURE_SESSIONS_AUDIT"

// TestT31_BreakGlassLevelsTakeEffect runs the commands of docs/runbook.md on
// the agent stack, as written: L1 (Halted), L2 (the propose RoleBinding), L3
// (the read ClusterRoleBinding), L4 (the agent to zero), L5 (triggersPaused)
// and L6 (kaddie-sessions to zero). L2 and L3 must take effect on the very next
// request, and the helm upgrade the runbook gives as their undo must bring them
// back. The cluster is left as found.
//
// Needs the images of test/infra/e2e-images.sh (skips without them).
func TestT31_BreakGlassLevelsTakeEffect(t *testing.T) {
	st := installAgentStack(t)
	createBrokenWorkload(t)
	t.Cleanup(func() { deleteAllProposals(t) })

	forward := portForward(t, "svc/"+toolsService, toolsAPIPort)
	dir := t.TempDir()
	caFile, tokenFile := filepath.Join(dir, "ca.crt"), filepath.Join(dir, "token")
	writeE2EFile(t, caFile, string(st.caPEM))
	writeE2EFile(t, tokenFile, audienceToken(t, "kaddie-agent", "kaddie-tools"))
	tools, err := agenttools.New(agenttools.Config{Endpoint: "https://" + forward, TokenFile: tokenFile, CAFile: caFile, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	call := func(tool, args string) (api.CallResult, *api.Error) {
		t.Helper()
		res, err := tools.Call(ctx, breakGlassIDs, tool, json.RawMessage(args))
		var e *api.Error
		if errors.As(err, &e) {
			return res, e
		}
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		return res, nil
	}
	read := func() *api.Error {
		t.Helper()
		_, e := call("list_resources", fmt.Sprintf(`{"kind":"Deployment","group":"apps","namespace":%q}`, ck5Namespace))
		return e
	}
	propose := func() (api.ProposalCreated, *api.Error) {
		t.Helper()
		args, _ := json.Marshal(scaleProposal(ck5Workload, 1, "break-glass e2e: any proposal will do"))
		res, e := call("propose", string(args))
		if e != nil {
			return api.ProposalCreated{}, e
		}
		var pc api.ProposalCreated
		if err := json.Unmarshal([]byte(res.Content), &pc); err != nil {
			t.Fatalf("propose result %s: %v", res.Content, err)
		}
		return pc, nil
	}
	waitMode := func(want string) {
		t.Helper()
		err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(context.Context) (bool, error) {
			m, err := tools.Mode(ctx, breakGlassIDs)
			return err == nil && m.Mode == want, nil
		})
		if err != nil {
			t.Fatalf("kaddie-tools never reported %s", want)
		}
	}
	// upgrade is the undo the runbook gives for L2 and L3.
	upgrade := func() {
		t.Helper()
		if _, err := helmE("upgrade", releaseName, chartPath(), "--namespace", releaseNamespace, "--reuse-values", "--wait"); err != nil {
			t.Fatal(err)
		}
	}

	if e := read(); e != nil {
		t.Fatalf("before any break-glass step, a read fails: %v", e)
	}
	if _, e := propose(); e != nil {
		t.Fatalf("before any break-glass step, a proposal fails: %v", e)
	}
	deleteAllProposals(t)

	t.Run("L1 Halted refuses new sessions and every tool call, and Enabled undoes it", func(t *testing.T) {
		t.Cleanup(func() { setE2EMode(t, v1.ModeEnabled) })
		kubectl(t, "patch", "sreconfig", "default", "--type", "merge", "-p", `{"spec":{"mode":"Halted","reason":"break-glass e2e","changedBy":"e2e-operator"}}`)
		waitMode("Halted")
		if e := read(); e == nil || e.Reason != api.ReasonHalted {
			t.Errorf("a read while Halted: %v, want Halted", e)
		}
		if _, e := propose(); e == nil || e.Reason != api.ReasonHalted {
			t.Errorf("a proposal while Halted: %v, want Halted", e)
		}
		code, body := st.do(t, "POST", "/v1/sessions", map[string]string{"message": "anyone there?", "clientRequestId": "e2e-l1-halted"})
		if code == http.StatusCreated {
			t.Errorf("StartSession while Halted: %d %s, want a refusal", code, body)
		}
		if n := len(proposalsOf(t, func(v1.SREProposal) bool { return true })); n != 0 {
			t.Errorf("%d proposals exist after Halted", n)
		}

		kubectl(t, "patch", "sreconfig", "default", "--type", "merge", "-p", `{"spec":{"mode":"Enabled","reason":"break-glass e2e over","changedBy":"e2e-operator"}}`)
		waitMode("Enabled")
		if e := read(); e != nil {
			t.Errorf("a read after Enabled: %v", e)
		}
	})

	t.Run("L2 deleting the propose RoleBinding stops proposing at once, reads go on, helm upgrade restores it", func(t *testing.T) {
		t.Cleanup(func() { deleteAllProposals(t) })
		kubectl(t, "-n", systemNamespace, "delete", "rolebinding", "kaddie-agent-propose")
		// No wait: the next request after the delete returns is refused.
		if _, e := propose(); e == nil {
			t.Fatal("a proposal right after the RoleBinding was deleted succeeded")
		} else {
			t.Logf("proposal after L2: %v", e)
		}
		if n := len(proposalsOf(t, func(v1.SREProposal) bool { return true })); n != 0 {
			t.Errorf("%d proposals were created with the binding gone", n)
		}
		if e := read(); e != nil {
			t.Errorf("a read after L2: %v, want reads to go on", e)
		}
		if got := mustMode(t, tools); got != "Enabled" {
			t.Errorf("kaddie-tools reports %s after L2, want Enabled", got)
		}

		upgrade()
		if _, e := propose(); e != nil {
			t.Errorf("a proposal after helm upgrade: %v, want the binding restored", e)
		}
	})

	t.Run("L3 deleting the read ClusterRoleBinding stops reads at once, proposing goes on, helm upgrade restores it", func(t *testing.T) {
		t.Cleanup(func() { deleteAllProposals(t) })
		kubectl(t, "delete", "clusterrolebinding", "kaddie-agent-read")
		e := read()
		if e == nil {
			t.Fatal("a read right after the ClusterRoleBinding was deleted succeeded")
		}
		t.Logf("read after L3: %v", e)
		if e.Reason != api.ReasonForbidden {
			t.Errorf("a read after L3: %v, want Forbidden", e)
		}
		if _, e := propose(); e != nil {
			t.Errorf("a proposal after L3: %v, want proposing to go on", e)
		}

		upgrade()
		if e := read(); e != nil {
			t.Errorf("a read after helm upgrade: %v, want the binding restored", e)
		}
	})

	t.Run("L4 scaling kaddie-agent to zero stops all LLM traffic, scaling it back resumes", func(t *testing.T) {
		scaleAgent(t, 0)
		t.Cleanup(func() { scaleAgent(t, 1) })
		before := len(st.mock.state(t).Requests)
		st.mock.push(t, textStep("All quiet."))
		sessionID, _ := st.startSession(t, "Is "+ck5Workload+" in "+ck5Namespace+" healthy?")
		time.Sleep(15 * time.Second) // the run stays queued: nothing claims it
		if got := len(st.mock.state(t).Requests); got != before {
			t.Errorf("the mock saw %d LLM requests with the agent at zero, want %d", got, before)
		}
		if v := st.fetch(t, sessionID); v.Summary.CurrentRun == nil || v.Summary.LastRun != nil {
			t.Error("the run ended or never queued with no agent")
		}

		scaleAgent(t, 1)
		v := st.waitRunEnded(t, sessionID, 3*time.Minute)
		if last := v.Summary.LastRun; last.Outcome != session.OutcomeCompleted {
			t.Errorf("after scaling back, the run ended %s/%s (%q), want Completed", last.Outcome, last.Reason, last.Summary)
		}
	})

	captureSessionsAudit(t) // the pod still holds the start and the claim of L4's session

	t.Run("L5 triggersPaused stops automatic sessions, not a person's, and undoing it lets the trigger fire", func(t *testing.T) {
		checkPauseTriggers(t, st)
	})

	t.Run("L6 scaling kaddie-sessions to zero ends sessions, leaves proposals and the kill switch alone", func(t *testing.T) {
		kubectl(t, "-n", systemNamespace, "scale", "deploy/"+sessionsService, "--replicas=0")
		t.Cleanup(func() {
			kubectl(t, "-n", systemNamespace, "scale", "deploy/"+sessionsService, "--replicas=1")
			waitRolledOut(t, sessionsService)
		})
		waitRolledOut(t, sessionsService)

		var pods string
		err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(context.Context) (bool, error) {
			pods = kubectl(t, "-n", systemNamespace, "get", "pods", "-l", "app.kubernetes.io/name="+sessionsService, "-o", "name")
			return strings.TrimSpace(pods) == "", nil
		})
		if err != nil {
			t.Errorf("kaddie-sessions pods remain at zero replicas: %s", pods)
		}
		if ep := kubectl(t, "-n", systemNamespace, "get", "endpoints", sessionsService, "-o", "jsonpath={.subsets}"); strings.TrimSpace(ep) != "" {
			t.Errorf("the kaddie-sessions Service still has endpoints: %s", ep)
		}
		if pc, e := propose(); e != nil {
			t.Errorf("a proposal with kaddie-sessions at zero: %v, want proposals unaffected", e)
		} else {
			t.Logf("proposal %s created with kaddie-sessions at zero", pc.Name)
		}
		if got := mustMode(t, tools); got != "Enabled" {
			t.Errorf("kaddie-tools reports %s with kaddie-sessions at zero, want Enabled", got)
		}
		deleteAllProposals(t)
	})

	t.Run("the cluster is left as found", func(t *testing.T) {
		for _, kind := range [][]string{
			{"-n", systemNamespace, "get", "rolebinding", "kaddie-agent-propose"},
			{"get", "clusterrolebinding", "kaddie-agent-read"},
			{"-n", systemNamespace, "get", "deploy", agentDeployment},
		} {
			kubectl(t, kind...)
		}
		if got := getSREConfig(t).Spec.Mode; got != v1.ModeEnabled {
			t.Errorf("the mode is %s, want Enabled", got)
		}
	})
}

// checkPauseTriggers runs L5 of the runbook against an Active watch trigger.
func checkPauseTriggers(t *testing.T, st *agentStack) {
	const name = "breakglass-cm"
	grantOperatorVisibility(t)
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: triggerNamespace}}
	if err := admin.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	tr := watchConfigMaps(name, v1.TriggerModeActive)
	t.Cleanup(func() {
		setConfig(t, func(s *v1.SREConfigSpec) { s.TriggersPaused = false })
		deleteIfPresent(t, tr)
		deleteIfPresent(t, ns)
	})
	if err := admin.Create(ctx, tr); err != nil {
		t.Fatal(err)
	}
	s := newTriggerStack(t, st.sessionsCA)
	eventually(t, name+" to become Valid", 2*time.Minute, func() bool {
		status, _ := validCondition(t, name)
		return status == "True"
	})
	broken := func(cm string) {
		t.Helper()
		if err := admin.Create(ctx, configMap(cm)); err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { deleteIfPresent(t, configMap(cm)) })
	}
	broken("broken-before-pause")
	eventually(t, "the trigger to start a session before the pause", 2*time.Minute, func() bool { return len(s.sessionsOf(t, name)) == 1 })

	metrics := portForward(t, "deploy/"+sessionsService, 9090)
	paused := func(want string) {
		t.Helper()
		eventually(t, "kaddie_sessions_triggers_paused to be "+want, time.Minute, func() bool {
			res, err := http.Get("http://" + metrics + "/metrics")
			if err != nil {
				return false
			}
			defer res.Body.Close()
			b, err := io.ReadAll(res.Body)
			return err == nil && strings.Contains(string(b), "\nkaddie_sessions_triggers_paused "+want+"\n")
		})
	}

	kubectl(t, "patch", "sreconfig", "default", "--type", "merge", "-p", `{"spec":{"triggersPaused":true}}`)
	if got := kubectl(t, "get", "sreconfig", "default", "-o", "jsonpath={.spec.triggersPaused}"); strings.TrimSpace(got) != "true" {
		t.Errorf("the runbook's check prints %q, want true", got)
	}
	paused("1")
	broken("broken-while-paused")
	stays(t, "no instance and no session while paused", 30*time.Second, func() bool {
		return len(s.instances(t, name)) == 1 && len(s.sessionsOf(t, name)) == 1
	})
	st.startSession(t, "A person can still start a session while triggers are paused.")

	kubectl(t, "patch", "sreconfig", "default", "--type", "merge", "-p", `{"spec":{"triggersPaused":false}}`)
	paused("0")
	eventually(t, "the object that matched while paused to start a session", 2*time.Minute, func() bool { return len(s.sessionsOf(t, name)) == 2 })
}

func mustMode(t *testing.T, tools *agenttools.Client) string {
	t.Helper()
	m, err := tools.Mode(ctx, breakGlassIDs)
	if err != nil {
		t.Fatal(err)
	}
	return m.Mode
}

func kubectl(t *testing.T, args ...string) string {
	t.Helper()
	out, err := kubectlE(args...)
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// captureSessionsAudit writes kaddie-sessions' audit log lines to the file
// named by KADDIE_CAPTURE_SESSIONS_AUDIT, when it is set.
func captureSessionsAudit(t *testing.T) {
	path := os.Getenv(captureSessionsAuditEnv)
	if path == "" {
		return
	}
	out, err := kubectlE("-n", systemNamespace, "logs", "deploy/"+sessionsService, "-c", "kaddie-sessions", "--since=1h")
	if err != nil {
		t.Errorf("reading the kaddie-sessions log: %v", err)
		return
	}
	var kept []string
	for _, line := range strings.Split(out, "\n") {
		var m map[string]any
		if json.Unmarshal([]byte(line), &m) == nil && m["audit"] == true {
			kept = append(kept, line)
		}
	}
	if err := os.WriteFile(path, []byte(strings.Join(kept, "\n")+"\n"), 0o600); err != nil {
		t.Errorf("writing %s: %v", path, err)
	}
}
