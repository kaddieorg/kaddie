//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/prompts"
)

// TestHT39_AWaitingSessionIsWokenAfterARestart: the wait is in the session's
// records alone, so a new kaddie-sessions pod wakes the session once, and the
// woken run is refused a wait past the limit.
func TestHT39_AWaitingSessionIsWokenAfterARestart(t *testing.T) {
	st := installAgentStack(t, stackOption{helm: []string{"--set", "agent.budgets.maxWaits=1"}})
	set, err := prompts.Load(prompts.DefaultVersion)
	if err != nil {
		t.Fatal(err)
	}
	wait := map[string]any{"minutes": 1, "reason": "the rollout of web"}
	st.mock.push(t,
		callStep("The rollout is still going.", use("toolu_wait1", "wait", wait)),
		callStep("", use("toolu_wait2", "wait", wait)),
		textStep("I stopped watching."))
	sid, _ := st.startSession(t, "Did the rollout of web work?")

	waiting := st.waitRunEnded(t, sid, 4*time.Minute).Summary
	if waiting.LastRun.Reason != session.ReasonWaiting || waiting.LastRun.WakeAt == "" {
		t.Fatalf("the first run ended %+v, want a wait", waiting.LastRun)
	}

	if _, err := kubectlE("-n", systemNamespace, "delete", "pod", "-l", "app.kubernetes.io/name="+sessionsService, "--wait=true"); err != nil {
		t.Fatal(err)
	}
	waitRolledOut(t, sessionsService)
	st.sessionsAPI = portForward(t, "svc/"+sessionsService, sessionsAPIPort)
	eventually(t, "kaddie-sessions to serve the session after the restart", 2*time.Minute, func() bool {
		code, _ := st.do(t, "GET", "/v1/sessions/"+sid, nil)
		return code == http.StatusOK
	})
	eventually(t, "the woken run to end", 4*time.Minute, func() bool {
		sum := st.fetch(t, sid).Summary
		return sum.CurrentRun == nil && sum.LastRun != nil && sum.LastRun.ID != waiting.LastRun.ID
	})
	v := st.fetch(t, sid)
	if v.Summary.LastRun.Reason != "Done" || v.Summary.LastRun.WakeAt != "" {
		t.Fatalf("the woken run ended %+v, want Done", v.Summary.LastRun)
	}

	queued := v.of(session.TypeRunQueued)
	if len(queued) != 2 || dataOf[session.RunQueued](t, queued[1]).Reason != session.ReasonWake {
		t.Fatalf("%d run_queued records, want the start and one wake", len(queued))
	}
	ended, err1 := time.Parse(time.RFC3339Nano, v.of(session.TypeRunEnded)[0].TS)
	woken, err2 := time.Parse(time.RFC3339Nano, queued[1].TS)
	if err1 != nil || err2 != nil || woken.Sub(ended) < time.Minute {
		t.Errorf("the session was woken %s after its run ended (%v, %v), want at least a minute", woken.Sub(ended), err1, err2)
	}

	results := v.of(session.TypeToolResult)
	if len(results) != 2 {
		t.Fatalf("%d tool results, want one per wait", len(results))
	}
	if r := dataOf[session.ToolResultData](t, results[1]); r.Outcome != session.ToolOutcomeError || !strings.Contains(r.Error, "which is the limit") {
		t.Errorf("the second wait in a row = %+v, want it refused for the limit", r)
	}

	reqs := st.mock.state(t).Requests
	if len(reqs) != 3 {
		t.Fatalf("the model got %d requests, want 3", len(reqs))
	}
	var sent sentPrompt
	if err := json.Unmarshal(reqs[1].Body, &sent); err != nil {
		t.Fatal(err)
	}
	if len(sent.System) != 3 || sent.System[2].Text != set.Run[prompts.SourceWake] {
		t.Errorf("the woken run was not sent run-wake.txt: %.300q", sent.System)
	}
}
