package triggers_test

import (
	"context"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/sessions/triggers"
)

// series is every sample of a registry as `name{label=value,...}` → value.
func series(t *testing.T, reg *prometheus.Registry) map[string]float64 {
	t.Helper()
	families, err := reg.Gather()
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]float64{}
	for _, f := range families {
		for _, m := range f.GetMetric() {
			var ls []string
			for _, l := range m.GetLabel() {
				ls = append(ls, l.GetName()+"="+l.GetValue())
			}
			slices.Sort(ls)
			out[f.GetName()+"{"+strings.Join(ls, ",")+"}"] = m.GetCounter().GetValue() + m.GetGauge().GetValue()
		}
	}
	return out
}

func wantSeries(t *testing.T, got map[string]float64, want map[string]float64) {
	t.Helper()
	for k, v := range want {
		if g, ok := got[k]; !ok || g != v {
			t.Errorf("%s = %v (present %v), want %v", k, g, ok, v)
		}
	}
}

func metricsEnv(t *testing.T, opts ...option) (*env, *prometheus.Registry) {
	t.Helper()
	reg := prometheus.NewRegistry()
	m := triggers.NewMetrics()
	if err := m.Register(reg); err != nil {
		t.Fatal(err)
	}
	return newEnv(t, append(opts, func(c *triggers.Config) { c.Metrics = m })...), reg
}

func TestMetrics_AWatchTriggersSeriesFollowItAndLeaveWithIt(t *testing.T) {
	e, reg := metricsEnv(t)
	tr := watchTrigger("crash", v1alpha1.TriggerModeActive, "v1", "pods", crashing)
	e.install(tr)

	// Counters exist at zero before the first event, so increase() sees it.
	wantSeries(t, series(t, reg), map[string]float64{
		"kaddie_sessions_trigger_evaluations_total{outcome=matched,trigger=crash}":     0,
		"kaddie_sessions_trigger_fired_total{mode=Active,trigger=crash}":               0,
		"kaddie_sessions_trigger_suppressed_total{reason=Cooldown,trigger=crash}":      0,
		"kaddie_sessions_trigger_invalid{trigger=crash}":                               0,
		"kaddie_sessions_trigger_instances{firing=true,mode=Active,trigger=crash}":     0,
		"kaddie_sessions_trigger_instances{firing=false,mode=Shadow,trigger=crash}":    0,
		"kaddie_sessions_trigger_evaluations_total{outcome=not_matched,trigger=crash}": 0,
	})

	e.cluster.apply(podsGVR, pod("web-1", "p1", 0))
	e.cluster.apply(podsGVR, pod("web-2", "p2", 9))
	e.tick()
	wantSeries(t, series(t, reg), map[string]float64{
		"kaddie_sessions_trigger_evaluations_total{outcome=matched,trigger=crash}":     1,
		"kaddie_sessions_trigger_evaluations_total{outcome=not_matched,trigger=crash}": 1,
		"kaddie_sessions_trigger_fired_total{mode=Active,trigger=crash}":               1,
		"kaddie_sessions_trigger_instances{firing=true,mode=Active,trigger=crash}":     1,
	})

	e.cluster.apply(podsGVR, pod("web-2", "p2", 0))
	e.tick()
	wantSeries(t, series(t, reg), map[string]float64{
		"kaddie_sessions_trigger_instances{firing=true,mode=Active,trigger=crash}":  0,
		"kaddie_sessions_trigger_instances{firing=false,mode=Active,trigger=crash}": 1,
	})

	e.ev.TriggerDeleted("crash", tr.UID)
	e.tick()
	for k := range series(t, reg) {
		if strings.Contains(k, "trigger=crash") {
			t.Errorf("%s outlived its trigger", k)
		}
	}
}

func TestMetrics_AnInvalidTriggerReadsOneAndAFailedExpressionCountsAsAnError(t *testing.T) {
	e, reg := metricsEnv(t)
	e.install(watchTrigger("bad", v1alpha1.TriggerModeShadow, "v1", "pods", "object.status.restarts >"))
	e.install(watchTrigger("fails", v1alpha1.TriggerModeShadow, "v1", "pods", "object.status.restarts"))
	wantSeries(t, series(t, reg), map[string]float64{
		"kaddie_sessions_trigger_invalid{trigger=bad}":   1,
		"kaddie_sessions_trigger_invalid{trigger=fails}": 0,
	})

	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.tick()
	wantSeries(t, series(t, reg), map[string]float64{
		"kaddie_sessions_trigger_evaluations_total{outcome=error,trigger=fails}": 1,
		"kaddie_sessions_trigger_invalid{trigger=fails}":                         1,
	})
}

func TestMetrics_AWebhookPathIsReportedGoneWithItsLastTrigger(t *testing.T) {
	var gone []string
	e, reg := metricsEnv(t, func(c *triggers.Config) {
		c.WebhooksEnabled, c.WebhookSecrets = true, []string{"s"}
		c.WebhookPathGone = func(p string) { gone = append(gone, p) }
	})
	hook := func(name, path string) *v1alpha1.SRETrigger {
		return trig(name, v1alpha1.SRETriggerSpec{
			Webhook: &v1alpha1.WebhookSource{
				Path: path, Auth: v1alpha1.WebhookAuth{Type: "Bearer", SecretName: "s"},
				When: "payload.status == 'firing'", Subject: "payload.name",
			},
			Session: v1alpha1.TriggerSession{Goal: "look"},
		})
	}
	first, second := hook("first", "alerts"), hook("second", "alerts")
	e.install(first)
	e.install(second)
	for _, status := range []string{"firing", "resolved"} {
		if err := e.ev.Deliver(context.Background(), "alerts", map[string]any{"status": status, "name": "a"}, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	e.tick()
	// Both name the path, so neither is valid and neither is evaluated.
	wantSeries(t, series(t, reg), map[string]float64{
		"kaddie_sessions_trigger_evaluations_total{outcome=matched,trigger=first}": 0,
		"kaddie_sessions_trigger_invalid{trigger=first}":                           1,
	})

	e.ev.TriggerDeleted("second", second.UID)
	for _, status := range []string{"firing", "resolved"} {
		if err := e.ev.Deliver(context.Background(), "alerts", map[string]any{"status": status, "name": "a"}, []byte(`{}`)); err != nil {
			t.Fatal(err)
		}
	}
	e.tick()
	wantSeries(t, series(t, reg), map[string]float64{
		"kaddie_sessions_trigger_evaluations_total{outcome=matched,trigger=first}":     1,
		"kaddie_sessions_trigger_evaluations_total{outcome=not_matched,trigger=first}": 1,
	})
	if len(gone) != 0 {
		t.Fatalf("paths reported gone while a trigger still names them: %v", gone)
	}

	e.ev.TriggerDeleted("first", first.UID)
	e.tick()
	if !slices.Equal(gone, []string{"alerts"}) {
		t.Fatalf("gone = %v, want [alerts]", gone)
	}
}
