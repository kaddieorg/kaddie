package chart

import (
	"reflect"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

func nameSelector(name string) map[string]any {
	return map[string]any{"matchLabels": map[string]any{"app.kubernetes.io/name": name}}
}

func nsSelector(ns string) map[string]any {
	return map[string]any{"matchLabels": map[string]any{"kubernetes.io/metadata.name": ns}}
}

func tcp(port int64) map[string]any { return map[string]any{"protocol": "TCP", "port": port} }

func scrapeRule(ns string) map[string]any {
	return map[string]any{
		"from":  []any{map[string]any{"namespaceSelector": nsSelector(ns)}},
		"ports": []any{tcp(9090)},
	}
}

// ingressOnlySpec is the whole spec an ingress-only policy must render.
func ingressOnlySpec(pods string, rules ...any) map[string]any {
	return map[string]any{
		"podSelector": nameSelector(pods),
		"policyTypes": []any{"Ingress"},
		"ingress":     rules,
	}
}

func TestT50_HT2_TT3_IngressOnlyPolicies(t *testing.T) {
	objs := render(t, chartDir, withUI()...)
	want := map[string]map[string]any{
		// Nothing reaches the agent but the scrape (T50, HT2).
		"kaddie-agent": ingressOnlySpec("kaddie-agent", scrapeRule("monitoring")),
		// The agent's and kaddie-ui's pods on the API port and the scrape (TT3).
		"kaddie-tools": ingressOnlySpec("kaddie-tools",
			map[string]any{
				"from":  []any{map[string]any{"podSelector": nameSelector("kaddie-agent")}, map[string]any{"podSelector": nameSelector("kaddie-ui")}},
				"ports": []any{tcp(8443)},
			},
			scrapeRule("monitoring")),
		"kaddie-ui": ingressOnlySpec("kaddie-ui",
			map[string]any{
				"from":  []any{map[string]any{"namespaceSelector": nsSelector("ingress-nginx")}},
				"ports": []any{tcp(8443)},
			},
			scrapeRule("monitoring")),
	}
	for name, spec := range want {
		np := find(objs, "NetworkPolicy", name)
		if np == nil {
			t.Errorf("no %s NetworkPolicy", name)
			continue
		}
		got, _, _ := unstructured.NestedMap(np.Object, "spec")
		if !sameJSON(got, spec) {
			t.Errorf("%s spec = %v, want %v", name, got, spec)
		}
		if np.GetNamespace() != "kaddie-system" {
			t.Errorf("%s is in namespace %q", name, np.GetNamespace())
		}
	}
	sessions := find(objs, "NetworkPolicy", "kaddie-sessions")
	if sessions == nil {
		t.Fatal("the kaddie-sessions NetworkPolicy is gone")
	}
	if got, _, _ := unstructured.NestedStringSlice(sessions.Object, "spec", "policyTypes"); !slices.Equal(got, []string{"Ingress", "Egress"}) {
		t.Errorf("kaddie-sessions policyTypes = %v", got)
	}
}

func TestNetworkPoliciesFollowTheirComponent(t *testing.T) {
	objs := render(t, chartDir)
	if find(objs, "NetworkPolicy", "kaddie-ui") != nil {
		t.Error("a kaddie-ui NetworkPolicy is rendered with ui.enabled=false")
	}
	for _, tc := range []struct{ off, policy string }{
		{"agent.enabled=false", "kaddie-agent"},
		{"tools.enabled=false", "kaddie-tools"},
		{"sessions.enabled=false", "kaddie-sessions"},
		{"gitAdapter.enabled=false", "kaddie-git-adapter"},
	} {
		if find(render(t, chartDir, "--set", tc.off), "NetworkPolicy", tc.policy) != nil {
			t.Errorf("%s: the %s NetworkPolicy is still rendered", tc.off, tc.policy)
		}
	}
}

func TestMetricsNamespaceSelectorIsOneValueForEveryPolicy(t *testing.T) {
	objs := render(t, chartDir, withUI("--set", "networkPolicy.metricsNamespaceSelector.matchLabels.kubernetes\\.io/metadata\\.name=obs")...)
	for _, name := range []string{"kaddie-agent", "kaddie-git-adapter", "kaddie-sessions", "kaddie-tools", "kaddie-ui"} {
		np := find(objs, "NetworkPolicy", name)
		if np == nil {
			t.Fatalf("no %s NetworkPolicy", name)
		}
		var scrape int
		for _, r := range policyRules(t, np, "ingress") {
			if !reflect.DeepEqual(r.ports, []int64{9090}) {
				continue
			}
			scrape++
			if got := r.peers[0]["namespaceSelector"]; !sameJSON(got, nsSelector("obs")) {
				t.Errorf("%s scrapes from %v, want namespace obs", name, got)
			}
		}
		if scrape != 1 {
			t.Errorf("%s has %d scrape rules, want 1", name, scrape)
		}
	}
}

func TestUIIngressSourceIsConfigurable(t *testing.T) {
	np := find(render(t, chartDir, withUI("--set", "ui.networkPolicy.ingressNamespaceSelector.matchLabels.kubernetes\\.io/metadata\\.name=edge")...), "NetworkPolicy", "kaddie-ui")
	got := policyRules(t, np, "ingress")[0].peers[0]["namespaceSelector"]
	if !sameJSON(got, nsSelector("edge")) {
		t.Errorf("ui ingress source = %v, want namespace edge", got)
	}
}

func TestSessionsMetricsSelectorMovedToTheSharedValue(t *testing.T) {
	_, err := helmTemplate(chartDir, "--set", "sessions.networkPolicy.metricsNamespaceSelector.matchLabels.a=b")
	if err == nil || !strings.Contains(err.Error(), "metricsNamespaceSelector") {
		t.Errorf("the old sessions.networkPolicy.metricsNamespaceSelector is accepted: %v", err)
	}
}
