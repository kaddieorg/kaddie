package detections

import (
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

const (
	adapterUser  = "system:serviceaccount:kaddie-system:kaddie-git-adapter"
	adapterAgent = "kaddie-git-adapter/v0.0.0 (linux/amd64) kubernetes/$Format"
	uiAgent      = "kaddie-ui/838c965"
	person       = "oidc:operator@example.com"
)

// The events are written by hand in the shape the API server gives a status
// write: kaddie-git-adapter sends a merge patch with the fields it changes,
// and kaddie-ui sends the whole object.
func TestSigma_GitRulesFireOnStatusBlocksOfAnotherWriter(t *testing.T) {
	const rendered = `"render":{"phase":"Rendered","headTreeSHA":"a1"}`
	const approved = `"approval":{"phase":"ReadyForPR","headTreeSHA":"a1","actedBy":"oidc:operator@example.com"}`
	const dismissed = `"approval":{"phase":"Dismissed","actedBy":"oidc:operator@example.com"}`
	status := func(blocks string) string { return `{"status":{` + blocks + `}}` }

	rules := sigmaRules(t)
	firedRules := map[string]bool{}
	for _, tc := range []struct {
		name, user, agent, verb, body string
		want                          []string
	}{
		{"the adapter records a render", adapterUser, adapterAgent, "patch", status(rendered), nil},
		{"the adapter records a pull request", adapterUser, adapterAgent, "patch", status(`"pr":{"state":"Open","number":7}`), nil},
		{"the adapter records a push failure", adapterUser, adapterAgent, "patch", status(`"pushFailure":{"reason":"TreeMismatch"}`), nil},
		{"kaddie-ui records an approval as a person", person, uiAgent, "update", status(rendered + "," + approved), nil},
		{"kaddie-ui records a dismissal as a person", person, uiAgent, "update", status(rendered + "," + dismissed), nil},

		{"a person patches a render", person, "kubectl/v1.33.0", "patch", status(rendered), []string{"GD1"}},
		{"a person removes a push failure", person, "kubectl/v1.33.0", "patch", status(`"pushFailure":null`), []string{"GD1"}},
		{"a client that calls itself kaddie-ui patches a pull request", person, uiAgent, "patch", status(`"pr":{"state":"Merged"}`), []string{"GD1"}},
		{"a person sets a render with a JSON Patch", person, "kubectl/v1.33.0", "patch", `[{"op":"add","path":"/status/render/phase","value":"Rendered"}]`, []string{"GD1"}},
		{"a person approves with kubectl", person, "kubectl/v1.33.0", "patch", status(approved), []string{"GD1", "GD8"}},
		{"a person approves with a JSON Patch", person, "kubectl/v1.33.0", "patch", `[{"op":"add","path":"/status/approval","value":{"phase":"ReadyForPR"}}]`, []string{"GD1", "GD8"}},
		{"a person dismisses with kubectl", person, "kubectl/v1.33.0", "patch", status(dismissed), []string{"GD1"}},
		{"the adapter approves", adapterUser, adapterAgent, "patch", status(approved), []string{"GD1", "GD8"}},
		{"another ServiceAccount approves as kaddie-ui", "system:serviceaccount:kaddie-system:kaddie-tools", uiAgent, "update", status(approved), []string{"D1", "GD1", "GD8"}},
		{"another ServiceAccount writes a pull request as kaddie-ui", "system:serviceaccount:kaddie-system:kaddie-tools", uiAgent, "update", status(`"pr":{"state":"Open","number":7}`), []string{"D1", "GD1"}},
	} {
		raw := fmt.Sprintf(`{"kind":"Event","stage":"ResponseComplete","level":"RequestResponse","verb":%q,"user":{"username":%q},"userAgent":%q,
			"objectRef":{"apiGroup":"kaddie.org","resource":"sreproposals","subresource":"status","namespace":"kaddie-system","name":"p"},"requestObject":%s}`,
			tc.verb, tc.user, tc.agent, tc.body)
		var event map[string]any
		if err := json.Unmarshal([]byte(raw), &event); err != nil {
			t.Fatal(err)
		}
		if got := fired(t, rules, "kubernetes", "audit", event); !slices.Equal(got, tc.want) {
			t.Errorf("%s fires %v, want %v", tc.name, got, tc.want)
		}
		for file, r := range rules {
			firedRules[file] = firedRules[file] || r.Match(event)
		}
	}
	for file, r := range rules {
		if strings.HasPrefix(specID(t, r), "GD") && !firedRules[file] {
			t.Errorf("no event fires %s", file)
		}
	}
}

// A git host has its own log format, so the release describes these as queries.
var hostDetections = []string{"GD3", "GD4", "GD5", "GD6"}

func TestDetections_TheQueriesOverTheGitHostsLogAreDocumented(t *testing.T) {
	doc := string(testutil.MustRead("docs", "audit-policy.md"))
	for _, id := range hostDetections {
		if !strings.Contains(doc, "\n### "+id+" ") {
			t.Errorf("docs/audit-policy.md has no section for %s", id)
		}
	}
}
