package chart

import (
	"bytes"
	"reflect"
	"strings"
	"testing"
)

var certificateSamples = []string{
	"issuer-kaddie-selfsigned.yaml",
	"certificate-kaddie-ca.yaml",
	"issuer-kaddie-ca.yaml",
	"certificate-kaddie-sessions-tls.yaml",
}

// TestT53_CertManagerRequired: in the default mode, rendering for a cluster
// without cert-manager.io/v1 fails naming cert-manager and renders nothing;
// tls.mode=existing renders there and renders no cert-manager object.
func TestT53_CertManagerRequired(t *testing.T) {
	out, err := helmTemplateNoCertManager(chartDir)
	if err == nil {
		t.Fatalf("rendered %d bytes without cert-manager.io/v1, want a failure", len(out))
	}
	if !strings.Contains(err.Error(), "cert-manager") {
		t.Errorf("error %q doesn't name cert-manager", err)
	}

	out, err = helmTemplateNoCertManager(chartDir, "--set", "tls.mode=existing")
	if err != nil {
		t.Fatalf("tls.mode=existing without cert-manager.io/v1: %v", err)
	}
	for _, o := range decode(t, out) {
		if strings.HasPrefix(o.GetAPIVersion(), "cert-manager.io/") {
			t.Errorf("tls.mode=existing renders %s/%s", o.GetKind(), o.GetName())
		}
	}
	if spec := podSpec(t, sessionsDeployment(t, "--set", "tls.mode=existing")); secretVolumes(spec)["tls"] != "kaddie-sessions-tls" {
		t.Errorf("tls.mode=existing: tls volume = %v, want the deployer's kaddie-sessions-tls", volumeNamed(spec, "tls"))
	}
}

// TestTLS_CertificatesMatchSamples: the default mode renders the Issuers and
// Certificates of yaml-samples/certificates/, and the serving certificate of
// a component only when the component is enabled.
func TestTLS_CertificatesMatchSamples(t *testing.T) {
	objs := render(t, chartDir)
	for _, file := range certificateSamples {
		want := sample(t, "certificates", file)
		got := find(objs, want.GetKind(), want.GetName())
		if got == nil {
			t.Errorf("%s: no %s/%s rendered", file, want.GetKind(), want.GetName())
			continue
		}
		if got.GetAPIVersion() != want.GetAPIVersion() || got.GetNamespace() != want.GetNamespace() {
			t.Errorf("%s: rendered %s in %q", file, got.GetAPIVersion(), got.GetNamespace())
		}
		if !reflect.DeepEqual(got.Object["spec"], want.Object["spec"]) {
			t.Errorf("%s: spec = %v, want %v", file, got.Object["spec"], want.Object["spec"])
		}
	}

	objs = render(t, chartDir, "--set", "sessions.enabled=false")
	if find(objs, "Certificate", "kaddie-sessions-tls") != nil {
		t.Error("sessions.enabled=false still renders the kaddie-sessions-tls Certificate")
	}
	if find(objs, "Issuer", "kaddie-ca") == nil {
		t.Error("sessions.enabled=false drops the kaddie-ca Issuer")
	}
}

// TestTLS_RenderIsDeterministic: the chart generates no key material, so two
// renders with the same values are identical.
func TestTLS_RenderIsDeterministic(t *testing.T) {
	gitopsModes(t, func(t *testing.T, _ bool, args []string) {
		first, err := helmTemplate(chartDir, args...)
		if err != nil {
			t.Fatal(err)
		}
		second, err := helmTemplate(chartDir, args...)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(first, second) {
			t.Error("two renders with the same values differ")
		}
	})
}

// TestTLS_NoPodMountsAnotherKey: no container mounts the CA's private key or
// another component's. kaddie-ca is mounted only as its ca.crt, whose tls.key
// only cert-manager reads, and each serving Secret only into the Deployment
// that serves with it.
func TestTLS_NoPodMountsAnotherKey(t *testing.T) {
	owner := map[string]string{
		"kaddie-sessions-tls": "kaddie-sessions",
		"kaddie-tools-tls":    "kaddie-tools",
		"kaddie-ui-tls":       "kaddie-ui",
	}
	mounted := map[string]bool{}
	for _, d := range render(t, chartDir, withPodTLS()...) {
		if d.GetKind() != "Deployment" {
			continue
		}
		for _, s := range secretSources(podSpec(t, d)) {
			switch name := s["secretName"]; {
			case name == "kaddie-ca":
				if items, _ := s["items"].([]any); len(items) != 1 || items[0].(map[string]any)["key"] != "ca.crt" {
					t.Errorf("%s mounts kaddie-ca with items %v, want only ca.crt", d.GetName(), s["items"])
				}
			case owner[name.(string)] != "":
				mounted[name.(string)] = true
				if owner[name.(string)] != d.GetName() {
					t.Errorf("%s mounts %s, the key of %s", d.GetName(), name, owner[name.(string)])
				}
			}
		}
	}
	for secret, d := range owner {
		if !mounted[secret] {
			t.Errorf("%s doesn't mount its serving Secret %s", d, secret)
		}
	}
}

// secretSources returns every Secret a pod spec mounts, as a secret volume
// or a projected volume's secret source, with the volume's secretName.
func secretSources(spec map[string]any) []map[string]any {
	var out []map[string]any
	vs, _ := spec["volumes"].([]any)
	for _, v := range vs {
		m := v.(map[string]any)
		if s, ok := m["secret"].(map[string]any); ok {
			out = append(out, s)
		}
		p, _ := m["projected"].(map[string]any)
		srcs, _ := p["sources"].([]any)
		for _, src := range srcs {
			if s, ok := src.(map[string]any)["secret"].(map[string]any); ok {
				out = append(out, map[string]any{"secretName": s["name"], "items": s["items"]})
			}
		}
	}
	return out
}

// secretVolumes maps each Secret volume of a pod spec to its Secret's name.
func secretVolumes(spec map[string]any) map[string]string {
	out := map[string]string{}
	vs, _ := spec["volumes"].([]any)
	for _, v := range vs {
		m := v.(map[string]any)
		if s, ok := m["secret"].(map[string]any); ok {
			out[m["name"].(string)], _ = s["secretName"].(string)
		}
	}
	return out
}
