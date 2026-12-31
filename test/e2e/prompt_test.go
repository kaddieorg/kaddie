//go:build e2e

package e2e

import (
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/agent"
	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/prompts"
)

// sentPrompt is the static prefix of a Messages API request.
type sentPrompt struct {
	System []struct{ Text string }
	Tools  []struct {
		Name, Description string
		InputSchema       json.RawMessage `json:"input_schema"`
	}
}

// TestHT35_TheModelIsSentPromptSetV1AndTheRegisteredRepositories: the hash that
// context_assembled records is the hash of this repository's prompt set and of
// what the mock LLM received, and the policy summary follows SREConfig from one
// run to the next.
func TestHT35_TheModelIsSentPromptSetV1AndTheRegisteredRepositories(t *testing.T) {
	st := installAgentStack(t)
	set, err := prompts.Load(prompts.DefaultVersion)
	if err != nil {
		t.Fatal(err)
	}
	const url = "https://git.example.invalid/org/shop.git"

	policyOfARun := func(t *testing.T) string {
		t.Helper()
		st.mock.push(t, textStep("Nothing to do."))
		sid, _ := st.startSession(t, "Is anything wrong?")
		v := st.waitRunEnded(t, sid, 4*time.Minute)
		reqs := st.mock.state(t).Requests
		if len(reqs) != 1 {
			t.Fatalf("the model got %d requests, want 1", len(reqs))
		}
		var sent sentPrompt
		if err := json.Unmarshal(reqs[0].Body, &sent); err != nil {
			t.Fatal(err)
		}
		if len(sent.System) != 3 || sent.System[0].Text != set.System || sent.System[2].Text != set.Run[prompts.SourceHuman] {
			t.Fatalf("the model was not sent prompt set v1: %.300q", sent.System)
		}
		defs := make([]llm.ToolDef, len(sent.Tools))
		for i, tl := range sent.Tools {
			defs[i] = llm.ToolDef{Name: tl.Name, Description: tl.Description, InputSchema: tl.InputSchema}
		}
		want, err := agent.PromptHash(set, defs, sent.System[1].Text, sent.System[2].Text)
		if err != nil {
			t.Fatal(err)
		}
		assembled := v.of(session.TypeContextAssembled)
		if len(assembled) != 1 {
			t.Fatalf("%d context_assembled records", len(assembled))
		}
		if ca := dataOf[session.ContextAssembledData](t, assembled[0]); ca.PromptVersion != "v1" || ca.PromptHash != want {
			t.Errorf("context_assembled has %s %s, the request hashes to %s", ca.PromptVersion, ca.PromptHash, want)
		}
		if strings.Contains(string(reqs[0].Body), url) {
			t.Error("the request holds the repository's URL")
		}
		return sent.System[1].Text
	}

	registerRepositories(t)
	if got := policyOfARun(t); strings.Contains(got, "Registered repository") {
		t.Errorf("nothing is registered, and the summary says:\n%s", got)
	}
	registerRepositories(t, v1.Repository{Name: "shop", URL: url, TargetBranch: "main",
		DeployPaths: []v1.DeployPath{{Name: "web", Path: "apps/web", Tool: "Helm", Namespace: "shop", ExtraArgs: []string{"--name-template=web"}}}})
	const line = "\n" + `Registered repository "shop": target branch "main", deploy paths "web" at "apps/web"`
	if got := policyOfARun(t); !strings.HasSuffix(got, line) {
		t.Errorf("the summary doesn't end with %q:\n%s", line, got)
	}
}
