package chart

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

func agentDeployment(t *testing.T, args ...string) *unstructured.Unstructured {
	t.Helper()
	d := find(render(t, chartDir, args...), "Deployment", "kaddie-agent")
	if d == nil {
		t.Fatal("no kaddie-agent Deployment rendered")
	}
	return d
}

func TestAgentDeploymentMatchesTheHarnessSample(t *testing.T) {
	d := agentDeployment(t)
	if r := nestedInt(d.Object, "spec", "replicas"); r != 2 {
		t.Errorf("replicas = %d, want 2", r)
	}
	spec := podSpec(t, d)
	if spec["serviceAccountName"] != "kaddie-agent" {
		t.Errorf("serviceAccountName = %v", spec["serviceAccountName"])
	}
	if spec["automountServiceAccountToken"] != false {
		t.Errorf("automountServiceAccountToken = %v, want false", spec["automountServiceAccountToken"])
	}
	c := containerNamed(t, spec, "kaddie-agent")
	if img, _ := c["image"].(string); !strings.Contains(img, "@sha256:") {
		t.Errorf("image %q is not pinned by digest", img)
	}
	if got, want := c["args"], []any{"--config=/etc/kaddie-agent/config.yaml"}; !reflect.DeepEqual(got, want) {
		t.Errorf("args = %v, want %v", got, want)
	}
	sc := c["securityContext"].(map[string]any)
	if sc["allowPrivilegeEscalation"] != false || sc["readOnlyRootFilesystem"] != true {
		t.Errorf("container securityContext = %v", sc)
	}
	psc := spec["securityContext"].(map[string]any)
	if psc["runAsNonRoot"] != true {
		t.Errorf("pod securityContext = %v", psc)
	}
	for _, p := range []string{"readinessProbe", "livenessProbe"} {
		if _, ok := c[p]; !ok {
			t.Errorf("no %s", p)
		}
	}
	for _, v := range []string{"config", "llm-credentials", "component-tokens", "kaddie-ca"} {
		if !contains(mountedVolumes(c), v) {
			t.Errorf("volume %s isn't mounted", v)
		}
		if volumeNamed(spec, v) == nil {
			t.Errorf("volume %s isn't declared", v)
		}
	}
	if _, ok := d.GetAnnotations()["checksum/config"]; ok {
		t.Error("checksum annotation belongs on the pod template")
	}
	ann, _, _ := unstructured.NestedStringMap(d.Object, "spec", "template", "metadata", "annotations")
	if ann["checksum/config"] == "" {
		t.Error("pod template has no checksum/config annotation")
	}
}

func TestAgentMountsTheLLMSecretTokensAndCA(t *testing.T) {
	spec := podSpec(t, agentDeployment(t))
	c := containerNamed(t, spec, "kaddie-agent")

	for volume, path := range map[string]string{
		"llm-credentials":  "/var/run/secrets/kaddie/llm",
		"component-tokens": "/var/run/secrets/kaddie/tokens",
		"kaddie-ca":        "/var/run/secrets/kaddie/ca",
		"config":           "/etc/kaddie-agent",
	} {
		if got := mountPath(t, c, volume); got != path {
			t.Errorf("%s mounted at %s, want %s", volume, got, path)
		}
	}

	llm := volumeNamed(spec, "llm-credentials")["secret"].(map[string]any)
	if llm["secretName"] != "kaddie-agent-llm" {
		t.Errorf("LLM Secret = %v, want kaddie-agent-llm", llm["secretName"])
	}
	if llm["optional"] != true {
		t.Error("the LLM Secret volume must be optional, so a missing Secret reaches decision 14's message instead of ContainerCreating")
	}

	ca := volumeNamed(spec, "kaddie-ca")["secret"].(map[string]any)
	if ca["secretName"] != "kaddie-ca" {
		t.Errorf("CA Secret = %v", ca["secretName"])
	}
	if got := ca["items"].([]any)[0].(map[string]any); got["key"] != "ca.crt" || got["path"] != "ca.crt" {
		t.Errorf("CA item = %v", got)
	}

	type token struct {
		path, audience string
		expiry         int64
	}
	var got []token
	proj := volumeNamed(spec, "component-tokens")["projected"].(map[string]any)
	for _, s := range proj["sources"].([]any) {
		sat := s.(map[string]any)["serviceAccountToken"].(map[string]any)
		got = append(got, token{sat["path"].(string), sat["audience"].(string), toInt64(sat["expirationSeconds"])})
	}
	want := []token{{"kaddie-sessions", "kaddie-sessions", 3600}, {"kaddie-tools", "kaddie-tools", 3600}}
	if !slices.Equal(got, want) {
		t.Errorf("projected tokens = %v, want %v", got, want)
	}
}

func TestAgentLLMSecretNameIsConfigurable(t *testing.T) {
	d := agentDeployment(t, "--set", "agent.llmSecretName=my-llm-key")
	llm := volumeNamed(podSpec(t, d), "llm-credentials")["secret"].(map[string]any)
	if llm["secretName"] != "my-llm-key" {
		t.Errorf("LLM Secret = %v, want my-llm-key", llm["secretName"])
	}
	cm := find(render(t, chartDir, "--set", "agent.llmSecretName=my-llm-key"), "ConfigMap", "kaddie-agent")
	if !strings.Contains(cm.Object["data"].(map[string]any)["config.yaml"].(string), "credentialsSecret: my-llm-key") {
		t.Error("the ConfigMap doesn't name the overridden Secret")
	}
}

func TestAgentReplicasAreConfigurable(t *testing.T) {
	for n, want := range map[string]int64{"0": 0, "3": 3} {
		d := agentDeployment(t, "--set", "agent.replicas="+n)
		if got := nestedInt(d.Object, "spec", "replicas"); got != want {
			t.Errorf("agent.replicas=%s rendered %d", n, got)
		}
	}
}

func TestAgentConfigMapMatchesTheHarnessSample(t *testing.T) {
	cm := find(render(t, chartDir), "ConfigMap", "kaddie-agent")
	if cm == nil {
		t.Fatal("no kaddie-agent ConfigMap rendered")
	}
	var got map[string]any
	if err := yaml.Unmarshal([]byte(cm.Object["data"].(map[string]any)["config.yaml"].(string)), &got); err != nil {
		t.Fatal(err)
	}
	const sampleConfig = `
llm:
  provider: anthropic
  endpoint: https://api.anthropic.com
  model: claude-opus-5-5
  credentialsSecret: kaddie-agent-llm
  contextWindowTokens: 200000
  maxOutputTokens: 32768
  timeoutSeconds: 600
  promptSet: v1
budgets:
  maxTurns: 20
  maxToolCalls: 50
  maxInputTokensPerRun: 3500000
  wallClock: 20m
  maxProposals: 3
  maxReadProposals: 10
  maxWaits: 12
  maxWait: 30m
context:
  clearAt: 0.60
  summarizeAt: 0.85
  keepRecentToolResults: 3
  keepRecentTurns: 4
  tailRecords: 20
  maxCompactionsPerRun: 3
  headerBytes: 73728
  caseFileBytes: 32768
  tailBytes: 65536
transcriptLogging: false
endpoints:
  sessions: https://kaddie-sessions.kaddie-system.svc:8443
  tools: https://kaddie-tools.kaddie-system.svc:8443
`
	var want map[string]any
	if err := yaml.Unmarshal([]byte(sampleConfig), &want); err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("config.yaml = %v\nwant %v", got, want)
	}
}

func TestAgentConfigRendersLargeNumbersAsIntegers(t *testing.T) {
	cm := find(render(t, chartDir, "--set", "agent.budgets.maxInputTokensPerRun=12000000"), "ConfigMap", "kaddie-agent")
	text := cm.Object["data"].(map[string]any)["config.yaml"].(string)
	if !strings.Contains(text, "maxInputTokensPerRun: 12000000") || strings.Contains(text, "e+") {
		t.Errorf("config.yaml prints a float:\n%s", text)
	}
}

func TestAgentTranscriptLoggingFollowsTheValue(t *testing.T) {
	cm := find(render(t, chartDir, "--set", "agent.transcriptLogging=true"), "ConfigMap", "kaddie-agent")
	if !strings.Contains(cm.Object["data"].(map[string]any)["config.yaml"].(string), "transcriptLogging: true") {
		t.Error("transcriptLogging isn't true in the ConfigMap")
	}
}

func TestAgentChartRefusals(t *testing.T) {
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"tag instead of digest", []string{"--set", "agent.image.digest=latest"}, "sha256 digest"},
		{"empty secret name", []string{"--set", "agent.llmSecretName="}, "/agent/llmSecretName"},
		{"unknown value", []string{"--set", "agent.nope=1"}, "nope"},
		{"negative waits", []string{"--set", "agent.budgets.maxWaits=-1"}, "/agent/budgets/maxWaits"},
		{"wait without a unit", []string{"--set-string", "agent.budgets.maxWait=30"}, "/agent/budgets/maxWait"},
		{"fractional replicas", []string{"--set", "agent.replicas=1.5"}, "replicas"},
		{"cleartext LLM endpoint", []string{"--set", "agent.llm.endpoint=http://llm.example.com"}, "endpoint"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			_, err := helmTemplate(chartDir, tc.args...)
			if err == nil {
				t.Fatal("rendered, want a refusal")
			}
			if !strings.Contains(err.Error(), tc.want) {
				t.Errorf("refusal %q doesn't contain %q", err, tc.want)
			}
		})
	}
}

func TestAgentCanBeLeftOut(t *testing.T) {
	objs := render(t, chartDir, "--set", "agent.enabled=false")
	if find(objs, "Deployment", "kaddie-agent") != nil || find(objs, "ConfigMap", "kaddie-agent") != nil {
		t.Error("agent objects rendered with agent.enabled=false")
	}
}
