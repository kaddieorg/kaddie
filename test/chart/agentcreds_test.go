package chart

import "testing"

// TestHT4_AgentPodHoldsNoToolOrStoreCredential: the only Secrets the agent pod
// mounts are the LLM key and the CA, whatever store driver the chart is
// configured with, and no env var is read from a Secret.
func TestHT4_AgentPodHoldsNoToolOrStoreCredential(t *testing.T) {
	for _, tc := range []struct {
		name, llm string
		args      []string
	}{
		{"filesystem driver", "kaddie-agent-llm", nil},
		{"custom driver", "kaddie-agent-llm", customImageArgs},
		{"renamed LLM Secret", "my-llm-key", []string{"--set", "agent.llmSecretName=my-llm-key"}},
		{"tool sources", "kaddie-agent-llm", []string{"--set-json", `tools.sources=[{"name":"g","type":"mcp","url":"https://g.example.com",
			"secret":"tools-g","auth":{"type":"bearer","keys":{"token":"token"}},"tls":{"caSecret":"g-ca","clientCertSecret":"g-client"}}]`}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			gitopsModes(t, func(t *testing.T, _ bool, args []string) {
				objs := render(t, chartDir, append(append([]string{}, args...), tc.args...)...)
				spec := podSpec(t, find(objs, "Deployment", "kaddie-agent"))
				for _, v := range asSlice(spec["volumes"]) {
					v := v.(map[string]any)
					if sec, ok := v["secret"].(map[string]any); ok {
						if n := sec["secretName"]; n != tc.llm && n != "kaddie-ca" {
							t.Errorf("volume %v mounts Secret %v", v["name"], n)
						}
					}
					if proj, ok := v["projected"].(map[string]any); ok {
						for _, src := range asSlice(proj["sources"]) {
							if _, ok := src.(map[string]any)["serviceAccountToken"]; !ok {
								t.Errorf("projected volume %v has source %v, want only ServiceAccount tokens", v["name"], src)
							}
						}
					}
				}
				for _, c := range asSlice(spec["containers"]) {
					c := c.(map[string]any)
					if len(asSlice(c["envFrom"])) != 0 {
						t.Errorf("container %v has envFrom", c["name"])
					}
					for _, e := range asSlice(c["env"]) {
						if _, ok := e.(map[string]any)["valueFrom"]; ok {
							t.Errorf("container %v env %v is read from a Secret or field", c["name"], e)
						}
					}
				}
			})
		})
	}
}
