package chart

import (
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"sigs.k8s.io/yaml"
)

var webhooksOn = []string{"--set=sessions.webhooks.enabled=true", "--set=sessions.webhooks.secrets={alerts,grafana}"}

func TestHT19_WebhooksEnabledRendersPortSecretsServiceAndPolicy(t *testing.T) {
	objs := render(t, chartDir, webhooksOn...)
	d := find(objs, "Deployment", "kaddie-sessions")
	spec := podSpec(t, d)
	c := containerNamed(t, spec, "kaddie-sessions")

	var ports []string
	for _, p := range c["ports"].([]any) {
		pm := p.(map[string]any)
		ports = append(ports, pm["name"].(string)+":"+strconv.FormatInt(toInt64(pm["containerPort"]), 10))
	}
	if got := strings.Join(ports, " "); got != "api:8443 webhooks:9443 metrics:9090" {
		t.Errorf("ports = %s", got)
	}

	for _, name := range []string{"alerts", "grafana"} {
		vol := volumeNamed(spec, "webhook-"+name)
		if vol == nil {
			t.Fatalf("no volume for Secret %s", name)
		}
		want := map[string]any{"name": "webhook-" + name, "secret": map[string]any{"secretName": name, "optional": true}}
		if !reflect.DeepEqual(vol, want) {
			t.Errorf("volume = %v, want %v", vol, want)
		}
		found := false
		for _, m := range c["volumeMounts"].([]any) {
			mm := m.(map[string]any)
			if mm["name"] == "webhook-"+name {
				found = true
				if mm["mountPath"] != "/var/run/secrets/kaddie/webhooks/"+name || mm["readOnly"] != true {
					t.Errorf("mount = %v", mm)
				}
			}
		}
		if !found {
			t.Errorf("Secret %s isn't mounted into kaddie-sessions", name)
		}
		for _, m := range containerNamed(t, spec, "store-driver")["volumeMounts"].([]any) {
			if m.(map[string]any)["name"] == "webhook-"+name {
				t.Errorf("Secret %s is mounted into the store driver", name)
			}
		}
	}

	svc := find(objs, "Service", "kaddie-sessions-webhooks")
	if svc == nil {
		t.Fatal("no kaddie-sessions-webhooks Service")
	}
	sp, _, _ := unstructured.NestedSlice(svc.Object, "spec", "ports")
	if len(sp) != 1 || toInt64(sp[0].(map[string]any)["port"]) != 9443 || sp[0].(map[string]any)["targetPort"] != "webhooks" {
		t.Errorf("Service ports = %v, want 9443 to the webhooks port", sp)
	}
	sel, _, _ := unstructured.NestedMap(svc.Object, "spec", "selector")
	if !reflect.DeepEqual(sel, map[string]any{"app.kubernetes.io/name": "kaddie-sessions"}) {
		t.Errorf("selector = %v", sel)
	}
	api := find(objs, "Service", "kaddie-sessions")
	if p, _, _ := unstructured.NestedSlice(api.Object, "spec", "ports"); len(p) != 1 {
		t.Errorf("the API Service ports = %v: the webhook port must not share it", p)
	}

	np := find(objs, "NetworkPolicy", "kaddie-sessions")
	var fromIngress, fromSessions bool
	var peers int
	for _, r := range policyRules(t, np, "ingress") {
		if !slices.Contains(r.ports, 9443) {
			continue
		}
		peers += len(r.peers)
		for _, p := range r.peers {
			ns, _ := p["namespaceSelector"].(map[string]any)
			fromIngress = fromIngress || reflect.DeepEqual(ns, nsSelector("ingress-nginx"))
			fromSessions = fromSessions || isSessionsPeer(p)
		}
	}
	if !fromIngress || !fromSessions {
		t.Errorf("ingress on 9443 from the ingress namespace (%v) and kaddie-sessions pods (%v)", fromIngress, fromSessions)
	}
	if peers != 2 {
		t.Errorf("%d peers are admitted on 9443, want only those two", peers)
	}
	if got := sessionsPorts(t, np, "egress"); !reflect.DeepEqual(got, []int64{8443, 9443}) {
		t.Errorf("egress to kaddie-sessions on %v, want 8443 and 9443", got)
	}
	for _, r := range policyRules(t, np, "ingress") {
		for _, p := range r.peers {
			if _, ok := p["ipBlock"]; ok {
				t.Error("an ingress rule admits an IP block")
			}
		}
	}
}

func TestHT19_WebhookIngressNamespaceIsConfigurable(t *testing.T) {
	np := find(render(t, chartDir, append([]string{"--set=sessions.networkPolicy.ingressNamespaceSelector.matchLabels.kubernetes\\.io/metadata\\.name=traefik"}, webhooksOn...)...), "NetworkPolicy", "kaddie-sessions")
	var got any
	for _, r := range policyRules(t, np, "ingress") {
		if reflect.DeepEqual(r.ports, []int64{9443}) {
			got = r.peers[0]["namespaceSelector"]
		}
	}
	if !reflect.DeepEqual(got, nsSelector("traefik")) {
		t.Errorf("webhook ingress namespace = %v, want traefik", got)
	}
}

func TestHT20_WebhooksPortFollowsTheValue(t *testing.T) {
	objs := render(t, chartDir, append([]string{"--set=sessions.webhooks.port=9555"}, webhooksOn...)...)
	svc := find(objs, "Service", "kaddie-sessions-webhooks")
	sp, _, _ := unstructured.NestedSlice(svc.Object, "spec", "ports")
	if toInt64(sp[0].(map[string]any)["port"]) != 9555 {
		t.Errorf("Service ports = %v", sp)
	}
	var opened []int64
	for _, r := range policyRules(t, find(objs, "NetworkPolicy", "kaddie-sessions"), "ingress") {
		if slices.Contains(r.ports, 9443) || slices.Contains(r.ports, 9555) {
			opened = append(opened, r.ports...)
		}
	}
	if !slices.Equal(opened, []int64{9555}) {
		t.Errorf("the webhook ingress rule opens %v, want 9555 only", opened)
	}
	c := containerNamed(t, podSpec(t, find(objs, "Deployment", "kaddie-sessions")), "kaddie-sessions")
	for _, p := range c["ports"].([]any) {
		if pm := p.(map[string]any); pm["name"] == "webhooks" && toInt64(pm["containerPort"]) != 9555 {
			t.Errorf("containerPort = %v", pm["containerPort"])
		}
	}
	cm := find(objs, "ConfigMap", "kaddie-sessions")
	raw, _, _ := unstructured.NestedString(cm.Object, "data", "config.yaml")
	var cfg struct {
		Webhooks struct {
			Enabled bool  `json:"enabled"`
			Port    int64 `json:"port"`
		} `json:"webhooks"`
	}
	if err := yaml.Unmarshal([]byte(raw), &cfg); err != nil {
		t.Fatal(err)
	}
	if !cfg.Webhooks.Enabled || cfg.Webhooks.Port != 9555 {
		t.Errorf("config webhooks = %+v, want enabled on 9555", cfg.Webhooks)
	}
}

func TestHT20_WebhooksDisabledRendersNothingEvenWithSecretsListed(t *testing.T) {
	objs := render(t, chartDir, "--set=sessions.webhooks.secrets={alerts}")
	if find(objs, "Service", "kaddie-sessions-webhooks") != nil {
		t.Error("a webhooks Service is rendered")
	}
	if volumeNamed(podSpec(t, find(objs, "Deployment", "kaddie-sessions")), "webhook-alerts") != nil {
		t.Error("a webhook Secret is mounted")
	}
	np := find(objs, "NetworkPolicy", "kaddie-sessions")
	for _, dir := range []string{"ingress", "egress"} {
		for _, r := range policyRules(t, np, dir) {
			for _, port := range r.ports {
				if port == 9443 {
					t.Errorf("%s rule opens 9443", dir)
				}
			}
		}
	}
}
