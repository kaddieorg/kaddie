package chart

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

// notesProbe renders the install-notes Secret section into a ConfigMap, since
// helm template doesn't emit NOTES.txt.
const notesProbe = `apiVersion: v1
kind: ConfigMap
metadata:
  name: notes-probe
data:
  secrets: {{ include "kaddie.installSecrets" . | quote }}
`

var createSecret = regexp.MustCompile(`create secret (?:generic|tls) (\S+)`)

// mountedSecrets are the Secrets any workload in objs mounts or reads.
func mountedSecrets(objs []*unstructured.Unstructured) []string {
	set := map[string]bool{}
	for _, o := range ofKind(objs, "Deployment", "StatefulSet", "DaemonSet", "Job", "CronJob") {
		spec, _, _ := unstructured.NestedMap(o.Object, "spec", "template", "spec")
		vols, _ := spec["volumes"].([]any)
		for _, v := range vols {
			vm, _ := v.(map[string]any)
			if s, ok := vm["secret"].(map[string]any); ok {
				set[s["secretName"].(string)] = true
			}
			proj, _ := vm["projected"].(map[string]any)
			srcs, _ := proj["sources"].([]any)
			for _, src := range srcs {
				if s, ok := src.(map[string]any)["secret"].(map[string]any); ok {
					set[s["name"].(string)] = true
				}
			}
		}
		for _, key := range []string{"containers", "initContainers"} {
			cs, _ := spec[key].([]any)
			for _, c := range cs {
				cm, _ := c.(map[string]any)
				envs, _ := cm["env"].([]any)
				for _, e := range envs {
					vf, _ := e.(map[string]any)["valueFrom"].(map[string]any)
					if ref, ok := vf["secretKeyRef"].(map[string]any); ok {
						set[ref["name"].(string)] = true
					}
				}
				from, _ := cm["envFrom"].([]any)
				for _, f := range from {
					if ref, ok := f.(map[string]any)["secretRef"].(map[string]any); ok {
						set[ref["name"].(string)] = true
					}
				}
			}
		}
	}
	// cert-manager creates the Secrets of its Certificates; they need no command.
	for _, c := range ofKind(objs, "Certificate") {
		name, _, _ := unstructured.NestedString(c.Object, "spec", "secretName")
		delete(set, name)
	}
	var out []string
	for n := range set {
		out = append(out, n)
	}
	slices.Sort(out)
	return out
}

// Decision 14: the install notes name exactly the Secrets the rendered
// Deployments mount that the installer must create, each with a command.
func TestInstallNotes_ListExactlytheSecretsTheDeploymentsMount(t *testing.T) {
	probe := t.TempDir()
	copyDir(t, chartDir, probe)
	if err := os.WriteFile(filepath.Join(probe, "templates", "zz-notes-probe.yaml"), []byte(notesProbe), 0o600); err != nil {
		t.Fatal(err)
	}
	cases := map[string][]string{
		"default":          nil,
		"ui":               withUI(),
		"ui-public-client": withUI("--set", "ui.oidc.clientSecretName="),
		"ui-ca":            withUI("--set", "ui.oidc.caSecretName=idp-ca"),
		"ui-ingress-tls":   withUI("--set", "ui.ingress.enabled=true", "--set", "ui.ingress.host=kaddie.example.com"),
		"tls-existing":     {"--set", "tls.mode=existing"},
		"ui-tls-existing":  withPodTLS("--set", "tls.mode=existing"),
		"ui-tls-ingress":   withUI("--set", "tls.mode=existing"),
		"webhooks":         {"--set", "sessions.webhooks.enabled=true", "--set", "sessions.webhooks.secrets={alerts,grafana}"},
		"webhooks-off":     {"--set", "sessions.webhooks.secrets={alerts}"},
		"names-changed":    {"--set", "agent.llmSecretName=llm", "--set", "tools.redactionKeySecretName=redact", "--set", "gitCredentialsSecretName=git"},
		"git-adapter-only": {"--set", "tools.enabled=false"},
		"tools-only":       {"--set", "gitAdapter.enabled=false"},
		"no-git":           {"--set", "tools.enabled=false", "--set", "gitAdapter.enabled=false"},
		"tool-sources": {"--set-json", `tools.sources=[
			{"name":"a","type":"mcp","url":"https://a.example.com","secret":"a-token","auth":{"type":"bearer","keys":{"token":"token"}},
			 "tls":{"caSecret":"a-ca","clientCertSecret":"a-client"}},
			{"name":"b","type":"mcp","url":"https://b.example.com","secret":"a-token","tls":{"caConfigMap":"b-ca","clientCertSecret":"a-ca"}},
			{"name":"c","type":"mcp","url":"https://c.example.com"}]`},
		"tool-sources-odd-shapes": sources(oddSources),
		"custom-store": {"--set", "sessions.store.driver=custom", "--set", "sessions.store.custom.image.repository=example.com/store",
			"--set", "sessions.store.custom.image.digest=sha256:" + zeros64, "--set", "sessions.store.custom.secretName=store-creds"},
	}
	for name, args := range cases {
		t.Run(name, func(t *testing.T) {
			objs := render(t, probe, args...)
			cm := find(objs, "ConfigMap", "notes-probe")
			if cm == nil {
				t.Fatal("the probe ConfigMap did not render")
			}
			text, _, _ := unstructured.NestedString(cm.Object, "data", "secrets")
			var listed []string
			for _, m := range createSecret.FindAllStringSubmatch(text, -1) {
				listed = append(listed, m[1])
			}
			slices.Sort(listed)
			mounted := mountedSecrets(objs)
			if !slices.Equal(listed, mounted) {
				t.Errorf("the notes create %v but the Deployments mount %v\n%s", listed, mounted, text)
			}
		})
	}
}

func TestInstallNotes_RedactionKeyCommandGenerates32RandomBytes(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join(chartDir, "templates", "_notes.tpl"))
	if err != nil {
		t.Fatal(err)
	}
	if !regexp.MustCompile(`hmacKey="\$\(openssl rand -base64 32\)"`).Match(raw) {
		t.Error("the redaction key command must generate 32 random bytes (openssl rand -base64 32)")
	}
}

const zeros64 = "0000000000000000000000000000000000000000000000000000000000000000"
