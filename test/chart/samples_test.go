package chart

import (
	"encoding/json"
	"fmt"
	"maps"
	"path/filepath"
	"reflect"
	"slices"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

const (
	podPath   = "spec.template.spec."
	secretDir = "/var/run/secrets/kaddie/"
)

// samplesNotRendered are the samples of objects the chart doesn't have.
var samplesNotRendered = map[string]string{
	"configmap-kaddie-git-adapter.yaml":     "the chart has no kaddie-git-adapter workload yet",
	"deployment-kaddie-git-adapter.yaml":    "the chart has no kaddie-git-adapter workload yet",
	"networkpolicy-kaddie-git-adapter.yaml": "the chart has no kaddie-git-adapter workload yet",
	"pdb-kaddie-sessions.yaml":              "kaddie-sessions runs one replica, and a budget would block every node drain",
}

// Reasons several samples share.
const (
	extraUser     = "the samples say only non-root; the chart also fixes the images' user and group"
	extraNonRoot  = "repeats the pod's runAsNonRoot on the container"
	extraSetting  = "a Helm value or a Kubernetes default the sample leaves out"
	extraProbe    = "the binary serves probes; the sample leaves them out"
	extraOptional = "a missing Secret must reach the component, which names it, instead of holding the pod in ContainerCreating"
	extraItems    = "mounts only the key the component reads"
	oneReplica    = "the sample shows two replicas; the chart supports one, because standby forwarding doesn't exist"
)

// sampleExtras are the only differences allowed between a sample and the
// chart's object, by sample file and path, each with its reason.
var sampleExtras = map[string]map[string]string{
	"configmap-kaddie-sessions.yaml": {
		"data.store.driver":             "the chart has no postgres driver; the sample's sidecar is installed as a custom one",
		"data.triggers.proposalOutcome": "sessions.triggers.proposalOutcome.enabled (harness §7.8)",
	},
	"configmap-kaddie-tools.yaml": {
		"data.clusterDomain": "decides which http:// source URLs are in-cluster (kaddie-tools tab §10.1)",
	},
	"configmap-kaddie-ui.yaml": {
		"data.oidc.clientSecretRef":  "kaddie-ui can't read a Secret by reference: the chart mounts it and names the file",
		"data.oidc.clientSecretFile": "the mounted file of clientSecretRef",
		"data.oidc.clientSecretName": "the Secret of clientSecretRef, for the message when it is missing",
	},
	"networkpolicy-kaddie-agent.yaml": {
		`spec.ingress.{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"monitoring"}},"podSelector":{"matchLabels":{"app.kubernetes.io/name":"prometheus"}}} TCP/9090`: "narrows the scrape to one monitoring stack's pods; the chart has one scrape selector for every component",
		`spec.ingress.{"namespaceSelector":{"matchLabels":{"kubernetes.io/metadata.name":"monitoring"}}} TCP/9090`:                                                                       "the chart's scrape selector, as in the other components' samples",
	},
	"deployment-kaddie-agent.yaml": podExtras("kaddie-agent", map[string]string{
		"terminationGracePeriodSeconds":                                             extraSetting,
		"containers.kaddie-agent.resources":                                         extraSetting,
		"containers.kaddie-agent.readinessProbe":                                    extraProbe,
		"containers.kaddie-agent.livenessProbe":                                     extraProbe,
		"containers.kaddie-agent.volumeMounts." + secretDir + "llm.secret.optional": extraOptional,
		"containers.kaddie-agent.volumeMounts." + secretDir + "llm.secret.items":    extraItems,
	}),
	"deployment-kaddie-sessions.yaml": podExtras("kaddie-sessions", map[string]string{
		"/spec.replicas":                                          oneReplica,
		"/spec.strategy.type":                                     oneReplica,
		"/spec.strategy.rollingUpdate":                            oneReplica,
		"topologySpreadConstraints":                               oneReplica,
		"containers.kaddie-sessions.resources":                    extraSetting,
		"containers.kaddie-sessions.securityContext.runAsNonRoot": extraNonRoot,
		"containers.kaddie-sessions.volumeMounts." + secretDir + "webhooks/kaddie-webhook-alertmanager.secret.optional": extraOptional,
		"containers.store-driver.imagePullPolicy":              extraSetting,
		"containers.store-driver.resources":                    extraSetting,
		"containers.store-driver.securityContext.runAsNonRoot": extraNonRoot,
	}),
	"deployment-kaddie-tools.yaml": podExtras("kaddie-tools", map[string]string{
		"terminationGracePeriodSeconds":                                                   extraSetting,
		"containers.kaddie-tools.securityContext.runAsNonRoot":                            extraNonRoot,
		"containers.kaddie-tools.volumeMounts." + secretDir + "redaction.secret.optional": extraOptional,
		"containers.kaddie-tools.volumeMounts./var/cache/kaddie-tools/git":                "the sample leaves out the git-cache volume (kaddie-tools tab §4.2)",
	}),
	"deployment-kaddie-ui.yaml": podExtras("kaddie-ui", map[string]string{
		"terminationGracePeriodSeconds":                                           extraSetting,
		"topologySpreadConstraints":                                               "replicas land on different nodes where possible, as kaddie-tools' do",
		"containers.kaddie-ui.resources":                                          extraSetting,
		"containers.kaddie-ui.livenessProbe":                                      extraProbe,
		"containers.kaddie-ui.readinessProbe.periodSeconds":                       extraSetting,
		"containers.kaddie-ui.readinessProbe.timeoutSeconds":                      "the first check waits for the issuer longer than the default 1 s",
		"containers.kaddie-ui.volumeMounts." + secretDir + "oidc.secret.optional": extraOptional,
		"containers.kaddie-ui.volumeMounts." + secretDir + "oidc.secret.items":    extraItems,
		"containers.kaddie-ui.volumeMounts." + secretDir + "kube-ca":              "with automount off, kaddie-ui has no other copy of the kube-apiserver's CA",
	}),
}

// podExtras adds what every Deployment sample leaves out to extra, whose
// paths are below the pod spec unless they start with a slash.
func podExtras(container string, extra map[string]string) map[string]string {
	out := map[string]string{
		podPath + "securityContext.runAsUser":                    extraUser,
		podPath + "securityContext.runAsGroup":                   extraUser,
		podPath + "securityContext.fsGroup":                      extraUser,
		podPath + "containers." + container + ".imagePullPolicy": extraSetting,
	}
	for p, why := range extra {
		if p[0] == '/' {
			out[p[1:]] = why
		} else {
			out[podPath+p] = why
		}
	}
	return out
}

// TestRenderMatchesSamples renders the install the samples describe and
// compares each workload, Service, ConfigMap, NetworkPolicy, Ingress and
// PodDisruptionBudget with its sample. A difference that isn't in
// sampleExtras fails, and so does an entry there that no longer differs.
func TestRenderMatchesSamples(t *testing.T) {
	install := []string{"-f", filepath.Join("testdata", "sample-install.yaml")}
	objs := render(t, chartDir, install...)
	// The kaddie-sessions samples disagree: the ConfigMap has webhooks off,
	// and the Deployment, NetworkPolicy and Services have them on.
	webhooksOff := render(t, chartDir, append(install, "--set", "sessions.webhooks.enabled=false")...)

	for _, dir := range []string{"configmaps", "networkpolicies", "workloads"} {
		files, err := filepath.Glob(filepath.Join(sampleDir(), dir, "*.yaml"))
		if err != nil || len(files) == 0 {
			t.Fatalf("no samples in %s: %v", dir, err)
		}
		for _, f := range files {
			file := filepath.Base(f)
			t.Run(file, func(t *testing.T) {
				want := sample(t, dir, file)
				from := objs
				if file == "configmap-kaddie-sessions.yaml" {
					from = webhooksOff
				}
				got := find(from, want.GetKind(), want.GetName())
				if why, ok := samplesNotRendered[file]; ok {
					if got != nil {
						t.Errorf("rendered, but samplesNotRendered says %q", why)
					}
					return
				}
				if got == nil {
					t.Fatalf("%s %s not rendered", want.GetKind(), want.GetName())
				}
				diffs := map[string]string{}
				diff("", comparable(t, want), comparable(t, got), diffs)
				for _, p := range slices.Sorted(maps.Keys(diffs)) {
					if _, ok := sampleExtras[file][p]; !ok {
						t.Errorf("%s: %s", p, diffs[p])
					}
				}
				for p, why := range sampleExtras[file] {
					if _, ok := diffs[p]; !ok {
						t.Errorf("%s matches the sample now; drop it from sampleExtras (%s)", p, why)
					}
				}
			})
		}
	}
}

// diff records where chart differs from want. Labels and annotations the
// sample leaves out are ignored: Helm's own and the config checksum.
func diff(path string, want, got any, out map[string]string) {
	w, wok := want.(map[string]any)
	g, gok := got.(map[string]any)
	if !wok || !gok {
		if !reflect.DeepEqual(want, got) {
			out[path] = fmt.Sprintf("sample %s, chart %s", toJSON(want), toJSON(got))
		}
		return
	}
	keys := maps.Clone(w)
	maps.Copy(keys, g)
	for k := range keys {
		p := k
		if path != "" {
			p = path + "." + k
		}
		if k != "labels" && k != "annotations" {
			diff(p, w[k], g[k], out)
			continue
		}
		sampled, _ := w[k].(map[string]any)
		rendered, _ := g[k].(map[string]any)
		for name, v := range sampled {
			diff(p+"."+name, v, rendered[name], out)
		}
	}
}

// comparable returns o in a form where only differences that mean something
// remain: config.yaml parsed, named lists keyed by name, each mount with the
// volume it mounts in place of the volume's name, and a NetworkPolicy as the
// set of peer and port pairs it admits.
func comparable(t *testing.T, o *unstructured.Unstructured) map[string]any {
	t.Helper()
	var m map[string]any
	if err := json.Unmarshal([]byte(toJSON(o.Object)), &m); err != nil {
		t.Fatal(err)
	}
	switch o.GetKind() {
	case "ConfigMap":
		data := m["data"].(map[string]any)
		if len(data) != 1 {
			t.Errorf("ConfigMap keys %v, want only config.yaml", slices.Collect(maps.Keys(data)))
		}
		var cfg map[string]any
		if err := yaml.UnmarshalStrict([]byte(data["config.yaml"].(string)), &cfg); err != nil {
			t.Fatal(err)
		}
		m["data"] = cfg
	case "Deployment":
		spec := m["spec"].(map[string]any)["template"].(map[string]any)["spec"].(map[string]any)
		volumes := byKey(spec["volumes"], "name")
		unmounted := maps.Clone(volumes)
		containers := byKey(spec["containers"], "name")
		for _, c := range containers {
			c := c.(map[string]any)
			for _, list := range []string{"ports", "env"} {
				if c[list] != nil {
					c[list] = byKey(c[list], "name")
				}
			}
			mounts := byKey(c["volumeMounts"], "mountPath")
			for _, mount := range mounts {
				mount := mount.(map[string]any)
				name := mount["name"].(string)
				volume, _ := volumes[name].(map[string]any)
				maps.Copy(mount, volume)
				delete(mount, "name")
				delete(unmounted, name)
			}
			c["volumeMounts"] = mounts
		}
		spec["containers"], spec["volumes"] = containers, unmounted
	case "NetworkPolicy":
		spec := m["spec"].(map[string]any)
		for dir, peers := range map[string]string{"ingress": "from", "egress": "to"} {
			if spec[dir] != nil {
				spec[dir] = admitted(spec[dir], peers)
			}
		}
	}
	return m
}

// admitted lists each peer and port pair the rules admit. A peer selecting
// pods whose label is one of several values counts as one peer per value.
func admitted(rules any, peers string) map[string]any {
	out := map[string]any{}
	for _, r := range rules.([]any) {
		rule := r.(map[string]any)
		for _, p := range asSlice(rule["ports"]) {
			port := p.(map[string]any)
			for _, peer := range asSlice(rule[peers]) {
				for _, one := range perValue(peer.(map[string]any)) {
					out[fmt.Sprintf("%s %v/%v", toJSON(one), port["protocol"], port["port"])] = true
				}
			}
		}
	}
	return out
}

func perValue(peer map[string]any) []map[string]any {
	pods, _ := peer["podSelector"].(map[string]any)
	exprs := asSlice(pods["matchExpressions"])
	if len(pods) != 1 || len(exprs) != 1 || len(peer) != 1 || exprs[0].(map[string]any)["operator"] != "In" {
		return []map[string]any{peer}
	}
	expr := exprs[0].(map[string]any)
	var out []map[string]any
	for _, v := range asSlice(expr["values"]) {
		out = append(out, map[string]any{"podSelector": map[string]any{"matchLabels": map[string]any{expr["key"].(string): v}}})
	}
	return out
}

func byKey(list any, key string) map[string]any {
	out := map[string]any{}
	for _, v := range asSlice(list) {
		m := v.(map[string]any)
		out[m[key].(string)] = m
	}
	return out
}

func toJSON(v any) string {
	b, _ := json.Marshal(v)
	return string(b)
}
