package triggers_test

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// The cert-manager, argocd and flux examples (docs/triggers) watch kinds a kind
// cluster does not serve, so they run here: the shipped YAML, promoted to
// Active, against objects with the status their controllers write.

// thirdPartyExample is one shipped example and one object of the kind it is for.
type thirdPartyExample struct {
	name       string
	gvr        schema.GroupVersionResource
	apiVersion string
	kind       string
	hold       time.Duration // `for` as docs/triggers.md states it
	failing    map[string]any
	recovered  map[string]any
}

func readyCondition(status, reason, message string) map[string]any {
	return map[string]any{
		"type": "Ready", "status": status, "reason": reason, "message": message,
		"observedGeneration": int64(1), "lastTransitionTime": "2026-12-19T10:00:00Z",
	}
}

// certificateStatus is cert-manager.io/v1 Certificate status.
func certificateStatus(ready map[string]any) map[string]any {
	return map[string]any{"revision": int64(1), "conditions": []any{ready}}
}

// applicationStatus is argoproj.io/v1alpha1 Application status.
func applicationStatus(health string) map[string]any {
	return map[string]any{
		"sync":         map[string]any{"status": "Synced", "revision": "5f2c1ab"},
		"health":       map[string]any{"status": health, "lastTransitionTime": "2026-12-19T10:00:00Z"},
		"reconciledAt": "2026-12-19T10:00:00Z",
		"sourceType":   "Kustomize",
		"resources": []any{map[string]any{
			"group": "apps", "version": "v1", "kind": "Deployment", "namespace": "prod", "name": "web",
			"status": "Synced", "health": map[string]any{"status": health},
		}},
	}
}

// kustomizationStatus is kustomize.toolkit.fluxcd.io/v1 Kustomization status.
func kustomizationStatus(conditions ...any) map[string]any {
	return map[string]any{
		"observedGeneration":    int64(1),
		"lastAttemptedRevision": "main@sha1:5f2c1ab",
		"conditions":            conditions,
	}
}

var fluxExample = thirdPartyExample{
	name:       "flux",
	gvr:        schema.GroupVersionResource{Group: "kustomize.toolkit.fluxcd.io", Version: "v1", Resource: "kustomizations"},
	apiVersion: "kustomize.toolkit.fluxcd.io/v1", kind: "Kustomization",
	hold:      10 * time.Minute,
	failing:   kustomizationStatus(readyCondition("False", "BuildFailed", "kustomize build failed: missing resource")),
	recovered: kustomizationStatus(readyCondition("True", "ReconciliationSucceeded", "Applied revision: main@sha1:5f2c1ab")),
}

var thirdPartyExamples = []thirdPartyExample{
	{
		name:       "cert-manager",
		gvr:        certsGVR,
		apiVersion: "cert-manager.io/v1", kind: "Certificate",
		hold: 10 * time.Minute,
		failing: certificateStatus(readyCondition("False", "DoesNotExist",
			"Issuing certificate as Secret does not exist")),
		recovered: certificateStatus(readyCondition("True", "Ready", "Certificate is up to date and has not expired")),
	},
	{
		name:       "argocd",
		gvr:        schema.GroupVersionResource{Group: "argoproj.io", Version: "v1alpha1", Resource: "applications"},
		apiVersion: "argoproj.io/v1alpha1", kind: "Application",
		hold:      10 * time.Minute,
		failing:   applicationStatus("Degraded"),
		recovered: applicationStatus("Healthy"),
	},
	fluxExample,
}

func (x thirdPartyExample) object(name string, status map[string]any) map[string]any {
	return obj(x.apiVersion, x.kind, "prod", name, "uid-"+name, map[string]any{"status": status})
}

// activate installs the shipped YAML, changed only in its mode, on a cluster
// that serves the kind.
func (x thirdPartyExample) activate(t *testing.T) *env {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "docs", "triggers", x.name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var tr v1alpha1.SRETrigger
	if err := yaml.UnmarshalStrict(raw, &tr); err != nil {
		t.Fatal(err)
	}
	tr.UID, tr.ResourceVersion = "uid-trigger", "1"
	tr.Spec.Mode = v1alpha1.TriggerModeActive
	e := newEnv(t)
	e.cluster.serve(x.apiVersion, x.kind, x.gvr, true)
	e.install(&tr)
	return e
}

func TestHT16_ShippedThirdPartyExampleStartsOneSessionForTheFailingObjectAfterFor(t *testing.T) {
	for _, x := range thirdPartyExamples {
		t.Run(x.name, func(t *testing.T) {
			e := x.activate(t)
			e.cluster.apply(x.gvr, x.object("fine", x.recovered))
			e.cluster.apply(x.gvr, x.object("broken", x.failing))

			e.advance(x.hold - time.Second)
			if n := e.sessions.startCount(); n != 0 {
				t.Fatalf("%d sessions before for (%s) passed", n, x.hold)
			}
			e.advance(2 * time.Second)
			if n := e.sessions.startCount(); n != 1 {
				t.Fatalf("%d sessions once for (%s) passed, want 1", n, x.hold)
			}
			want := trigger.ObjectSubject{APIVersion: x.apiVersion, Resource: x.gvr.Resource, Namespace: "prod", Name: "broken"}
			if in := e.onlyInstance(); in.Subject.Object == nil || *in.Subject.Object != want {
				t.Fatalf("instance subject %+v, want %+v", in.Subject.Object, want)
			}
			sig := decodeSignal(t, e.sessions.starts[0].Signal)
			if sig.Object == nil || sig.Object.Kind != x.kind || sig.Object.Name != "broken" {
				t.Fatalf("signal object %+v, want %s broken", sig.Object, x.kind)
			}

			e.advance(24 * time.Hour)
			if n := e.sessions.startCount(); n != 1 {
				t.Fatalf("an object that stays failing started %d sessions", n)
			}
		})
	}
}

func TestHT16_ShippedThirdPartyExampleStartsNothingForAnObjectThatRecoversBeforeFor(t *testing.T) {
	for _, x := range thirdPartyExamples {
		t.Run(x.name, func(t *testing.T) {
			e := x.activate(t)
			e.cluster.apply(x.gvr, x.object("flap", x.failing))
			e.advance(x.hold - time.Minute)
			e.cluster.apply(x.gvr, x.object("flap", x.recovered))
			e.advance(24 * time.Hour)
			if n := e.sessions.startCount(); n != 0 {
				t.Fatalf("started %d sessions", n)
			}
		})
	}
}

// kustomize-controller sets Ready to Unknown at the start of every reconcile,
// retries of a failed one included, and retries every spec.retryInterval (or
// spec.interval).
func TestHT16_FluxExampleFiresForAKustomizationThatKeepsFailingItsRetries(t *testing.T) {
	x := fluxExample
	e := x.activate(t)
	reconciling := kustomizationStatus(
		map[string]any{"type": "Reconciling", "status": "True", "reason": "Progressing", "message": "Building manifests"},
		readyCondition("Unknown", "Progressing", "Reconciliation in progress"),
	)
	for range 12 {
		e.cluster.apply(x.gvr, x.object("broken", x.failing))
		e.advance(5 * time.Minute)
		e.cluster.apply(x.gvr, x.object("broken", reconciling))
		e.advance(5 * time.Second)
	}
	if n := e.sessions.startCount(); n != 1 {
		t.Fatalf("an hour of failed retries 5m apart started %d sessions, want 1", n)
	}
}
