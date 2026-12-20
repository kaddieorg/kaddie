package trigger_test

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

func TestHT9_WatchSignalHoldsTheReferenceNeverTheBody(t *testing.T) {
	obj := map[string]any{
		"apiVersion": "apps/v1", "kind": "Deployment",
		"metadata": map[string]any{
			"namespace": "payments", "name": "api", "uid": "u-1", "resourceVersion": "42",
			"annotations": map[string]any{"note": "PLANTED-SECRET-TOKEN"},
		},
		"spec": map[string]any{"template": map[string]any{"env": "PLANTED-SECRET-ENV"}},
	}
	ref := trigger.ObjectRefOf(obj, "deployments")
	sig := trigger.Signal{
		Trigger: "rollout-stuck", TriggerInstance: "tri_x", Fire: 2, Mode: v1alpha1.TriggerModeActive,
		MatchedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC), HeldFor: "5m12s", Object: &ref,
	}
	raw := sig.JSON()
	if strings.Contains(string(raw), "PLANTED") {
		t.Fatalf("the signal holds the object's body: %s", raw)
	}
	var got map[string]any
	if err := json.Unmarshal(raw, &got); err != nil {
		t.Fatal(err)
	}
	object := got["object"].(map[string]any)
	for k, want := range map[string]string{"apiVersion": "apps/v1", "apiGroup": "apps", "resource": "deployments", "kind": "Deployment", "namespace": "payments", "name": "api", "uid": "u-1", "resourceVersion": "42"} {
		if object[k] != want {
			t.Fatalf("object.%s = %v, want %s", k, object[k], want)
		}
	}
	if got["fire"] != float64(2) || got["trigger"] != "rollout-stuck" || got["heldFor"] != "5m12s" {
		t.Fatalf("signal envelope: %v", got)
	}

	var asRecord struct {
		Object *session.ObjectRef `json:"object"`
	}
	if err := json.Unmarshal(raw, &asRecord); err != nil || asRecord.Object == nil || asRecord.Object.Kind != "Deployment" || asRecord.Object.APIGroup != "apps" {
		t.Fatalf("session.Summary cannot fold the object: %+v %v", asRecord.Object, err)
	}
}

func TestHT9_WebhookPayloadOver64KiBKeepsTheNameAndDropsTheBody(t *testing.T) {
	small := []byte(`{"name":"g1","alerts":[1,2]}`)
	sig := trigger.Signal{Trigger: "am"}.WithWebhook("g1", small)
	if sig.BodyOmitted || !bytes.Equal(sig.Payload, small) || string(sig.Subject) != `"g1"` {
		t.Fatalf("small payload: %+v", sig)
	}

	huge := []byte(`{"name":"g1","pad":"` + strings.Repeat("x", trigger.MaxPayloadBytes) + `"}`)
	sig = trigger.Signal{Trigger: "am"}.WithWebhook("g1", huge)
	if !sig.BodyOmitted || sig.Payload != nil || string(sig.Subject) != `"g1"` {
		t.Fatalf("over-limit payload: omitted=%v payload=%d bytes subject=%s", sig.BodyOmitted, len(sig.Payload), sig.Subject)
	}
	if raw := sig.JSON(); bytes.Contains(raw, []byte("xxxx")) || !bytes.Contains(raw, []byte(`"bodyOmitted":true`)) {
		t.Fatalf("stored signal: %.200s", raw)
	}

	exact := []byte(`{"a":"` + strings.Repeat("x", trigger.MaxPayloadBytes-8) + `"}`)
	if len(exact) != trigger.MaxPayloadBytes {
		t.Fatalf("test setup: %d bytes", len(exact))
	}
	if sig = (trigger.Signal{}).WithWebhook("g1", exact); sig.BodyOmitted {
		t.Fatal("a payload of exactly 64 KiB is kept")
	}
}

func TestProposalOutcomeOf(t *testing.T) {
	obj := func(status map[string]any) map[string]any {
		return map[string]any{"spec": map[string]any{"type": "Git"}, "status": status}
	}
	for name, tc := range map[string]struct {
		status map[string]any
		want   string
	}{
		"executed":      {map[string]any{"execution": map[string]any{"phase": "Executed"}}, "Executed"},
		"partial":       {map[string]any{"execution": map[string]any{"phase": "PartiallyExecuted"}}, "PartiallyExecuted"},
		"failed":        {map[string]any{"execution": map[string]any{"phase": "Failed"}}, "Failed"},
		"dismissed":     {map[string]any{"approval": map[string]any{"phase": "Dismissed"}}, "Dismissed"},
		"render failed": {map[string]any{"render": map[string]any{"phase": "Failed"}}, "RenderFailed"},
		"merged":        {map[string]any{"pr": map[string]any{"state": "Merged"}}, "Merged"},
		"closed":        {map[string]any{"pr": map[string]any{"state": "Closed"}}, "Closed"},
		"push failed":   {map[string]any{"pushFailure": map[string]any{"reason": "x"}}, "PushFailed"},
		"open":          {map[string]any{"pr": map[string]any{"state": "Open"}, "approval": map[string]any{"phase": "ReadyForPR"}}, ""},
		"no status":     {nil, ""},
	} {
		got, ok := trigger.ProposalOutcomeOf(obj(tc.status))
		if ok != (tc.want != "") || got.Outcome != tc.want {
			t.Fatalf("%s: %+v %v, want %q", name, got, ok, tc.want)
		}
		if ok && got.Type != "Git" {
			t.Fatalf("%s: type %q", name, got.Type)
		}
	}
}
