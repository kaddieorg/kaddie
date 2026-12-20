//go:build e2e

package e2e

import (
	"fmt"
	"reflect"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

func conditionOf(t *v1.SRETrigger, typ string) *v1.TriggerCondition {
	for i := range t.Status.Conditions {
		if t.Status.Conditions[i].Type == typ {
			return &t.Status.Conditions[i]
		}
	}
	return nil
}

func waitTrigger(t *testing.T, name, what string, ok func(*v1.SRETrigger) bool) *v1.SRETrigger {
	t.Helper()
	got := &v1.SRETrigger{}
	waitFor(t, 3*time.Minute, what, func() bool {
		if err := admin.Get(ctx, client.ObjectKey{Name: name}, got); err != nil {
			return false
		}
		return ok(got)
	})
	return got
}

// TestUT21_TriggerWorkbench drives the trigger workbench in the browser
// against kaddie-sessions' evaluator: two config maps make a Shadow trigger's
// instances fire; the operator reads them, promotes the trigger through the
// dialog, and each Active instance links to exactly the one session it
// started. A trigger whose CEL doesn't compile can't be promoted, and a viewer
// without get on sretriggers sees the permission named.
func TestUT21_TriggerWorkbench(t *testing.T) {
	st := installUIStack(t)
	ensureEnabledSREConfig(t)
	updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode, c.Spec.TriggersPaused = v1.ModeEnabled, false })

	ns := uiNamespace(t, "e2e-ut21")
	e2eMustCM(t, ns, "a", "x")
	e2eMustCM(t, ns, "b", "x")

	const goal = "e2e UT21: look at this config map and say it is fine."
	good := &v1.SRETrigger{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e-ut21-watch"},
		Spec: v1.SRETriggerSpec{
			Mode: v1.TriggerModeShadow,
			Watch: &v1.WatchSource{
				APIVersion: "v1", Resource: "configmaps",
				When: fmt.Sprintf(`object.metadata.namespace == %q && has(object.data) && "k" in object.data`, ns),
			},
			Session: v1.TriggerSession{Goal: goal},
		},
	}
	invalid := &v1.SRETrigger{
		ObjectMeta: metav1.ObjectMeta{Name: "e2e-ut21-invalid"},
		Spec: v1.SRETriggerSpec{
			Mode:    v1.TriggerModeShadow,
			Watch:   &v1.WatchSource{APIVersion: "v1", Resource: "configmaps", When: `object.metadata.name ==`},
			Session: v1.TriggerSession{Goal: goal},
		},
	}
	for _, tr := range []*v1.SRETrigger{good, invalid} {
		apply(t, tr)
		t.Cleanup(func() { deleteIfPresent(t, &v1.SRETrigger{ObjectMeta: metav1.ObjectMeta{Name: tr.Name}}) })
	}
	const instances = 2
	waitTrigger(t, good.Name, "the Shadow trigger's two instances to fire", func(g *v1.SRETrigger) bool {
		c := conditionOf(g, "Valid")
		return c != nil && c.Status == v1.ConditionStatus("True") && g.Status.FiringInstances != nil && *g.Status.FiringInstances == instances
	})
	waitTrigger(t, invalid.Name, "the invalid trigger to be reported", func(g *v1.SRETrigger) bool {
		c := conditionOf(g, "Valid")
		return c != nil && c.Status == v1.ConditionStatus("False") && c.Reason == "InvalidExpression"
	})

	t.Run("T2 UT21 an invalid trigger can't be promoted", func(t *testing.T) {
		st.playwrightCase(t, "e2e/triggers.spec.ts", `\bT2\b`, func(string) {
			var live v1.SRETrigger
			if err := admin.Get(ctx, client.ObjectKey{Name: invalid.Name}, &live); err != nil {
				t.Error(err)
			} else if live.Spec.Mode != v1.TriggerModeShadow {
				t.Errorf("the invalid trigger is %s, want Shadow", live.Spec.Mode)
			}
		}, caseEnv(t, map[string]string{"name": invalid.Name}))
	})

	t.Run("T3 UT25 a viewer without get on sretriggers sees the permission named", func(t *testing.T) {
		st.playwrightCase(t, "e2e/triggers.spec.ts", `\bT3\b`, nil)
	})

	t.Run("T1 UT21 instances, the promote dialog and the sessions each instance started", func(t *testing.T) {
		var before v1.SRETrigger
		if err := admin.Get(ctx, client.ObjectKey{Name: good.Name}, &before); err != nil {
			t.Fatal(err)
		}
		st.mock.push(t, textStep("Both config maps look fine."), textStep("Both config maps look fine."))
		st.playwrightCase(t, "e2e/triggers.spec.ts", `\bT1\b`, nil,
			caseEnv(t, map[string]string{"name": good.Name, "instances": fmt.Sprint(instances)}))
		var live v1.SRETrigger
		if err := admin.Get(ctx, client.ObjectKey{Name: good.Name}, &live); err != nil {
			t.Fatal(err)
		}
		want := before.Spec.DeepCopy()
		want.Mode = v1.TriggerModeActive
		if live.Spec.Mode != v1.TriggerModeActive || !reflect.DeepEqual(want, &live.Spec) {
			t.Errorf("spec after the promotion = %+v, want the original with only mode Active", live.Spec)
		}
	})
}
