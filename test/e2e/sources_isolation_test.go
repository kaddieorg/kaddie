//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/agent"
	"github.com/kaddieorg/kaddie/pkg/session"
)

// checkSourcesIsolation is T50, HT2 and HT4 with real tool sources: in one
// agent run that calls three http tools and an mcp tool, the agent pod
// connects only to the LLM endpoint, kaddie-sessions and kaddie-tools, and
// the source credentials mounted in kaddie-tools reach nothing the agent
// pod, the model or the transcript holds.
func checkSourcesIsolation(t *testing.T, st *sourcesStack) {
	mcpReset(t, st.mcp)
	mcpReset(t, st.mcpTLS)
	st.mock.push(t,
		callStep("Checking the http sources and finding the log tool.",
			use("toolu_iso_api", "api__status", map[string]any{}),
			use("toolu_iso_mtls", "mtls__status", map[string]any{}),
			use("toolu_iso_prom", "prometheus__query_metrics", map[string]any{"promqlExpr": "up"}),
			use("toolu_iso_s", agent.ToolSearchTools, map[string]any{"query": "search log lines"})),
		callStep("Searching the logs.", use("toolu_iso_mcp", "mock__search_logs", map[string]any{"query": "error"})),
		textStep("All sources answered."),
	)
	pod := runningPod(t, agentDeployment)
	watch := watchEgress(t, pod.Status.PodIP)
	sid, _ := st.startSession(t, "Check the sources and search the logs.")
	v := st.waitRunEnded(t, sid, 4*time.Minute)
	seen := watch.stop(t, pod.Status.PodIP)

	// The calls happened: each went out and came back, and the mocks saw them.
	res := resultsByCall(t, v)
	for _, id := range []string{"toolu_iso_api", "toolu_iso_mtls", "toolu_iso_prom", "toolu_iso_mcp"} {
		if res[id].Outcome != session.ToolOutcomeOk {
			t.Errorf("%s: %+v", id, res[id])
		}
	}
	reqs := mcpRequests(t, st.mcp)
	if n := len(requestsUnder(reqs, "/api/status")); n != 1 {
		t.Errorf("the http mock saw %d /api/status requests, want 1", n)
	}
	if n := len(toolCalls(reqs, "search_logs")); n != 1 {
		t.Errorf("the mcp mock saw %d search_logs calls, want 1", n)
	}
	if n := len(requestsUnder(mcpRequests(t, st.mcpTLS), "/mtls/status")); n != 1 {
		t.Errorf("the mTLS mock saw %d requests, want 1", n)
	}

	agentOnlyTalksTo(t, seen, clusterIP(t, systemNamespace, mockService))

	// HT4: every credential of a source, as mounted and, for basic auth, as
	// sent. The first line of the client key's base64 body stands for the key.
	key := strings.Split(string(secretKey(t, "tools-e2e-client", "tls.key")), "\n")
	mounted := map[string]string{
		"the bearer token":     canaryToken,
		"the API key header":   canaryAPIKey,
		"the basic password":   canaryPassword,
		"the Prometheus token": sourceSecrets["tools-prometheus"]["token"],
		"the late token":       string(secretKey(t, lateSecret, "token")),
		"the mTLS client key":  key[1],
	}
	var markers []string
	for _, v := range mounted {
		markers = append(markers, v)
	}
	// The positive control: kaddie-tools does hold each one.
	held := scanContainer(t, containerPID(t, toolsService), "-o", markers)
	for name, value := range mounted {
		if !strings.Contains(held, value) {
			t.Errorf("kaddie-tools does not hold %s, so its absence from the agent proves nothing", name)
		}
	}

	mounted["the basic Authorization value"] = strings.TrimPrefix(basicAuth(canaryUser, canaryPassword), "Basic ")
	markers = append(markers, mounted["the basic Authorization value"])
	checkAgentHoldsNone(t, markers)
	llm := strings.Join(st.mock.state(t).bodies(), "\n")
	if !strings.Contains(llm, "toolu_iso_mcp") || !strings.Contains(v.Raw, "toolu_iso_mcp") {
		t.Fatal("the LLM requests or the transcript do not hold this run")
	}
	for name, value := range mounted {
		if strings.Contains(llm, value) {
			t.Errorf("an LLM request holds %s", name)
		}
		if strings.Contains(v.Raw, value) {
			t.Errorf("the stored transcript holds %s", name)
		}
	}
}
