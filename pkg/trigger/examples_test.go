package trigger_test

import (
	"context"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// exampleNames are the ten example triggers in docs/triggers, each applied
// by the operator and none installed by the chart (harness §7.8).
var exampleNames = []string{
	"alertmanager", "argocd", "cert-manager", "crashloop", "daily-digest",
	"failed-scheduling", "flux", "job-failed", "node-not-ready", "rollout-stuck",
}

// chartLimits are the chart's defaults for triggers.celCostLimit and
// triggers.celTimeout, so an example that compiles here compiles in a
// default install.
var chartLimits = trigger.Limits{CostLimit: 1000000, Timeout: 100 * time.Millisecond}

func loadExample(t *testing.T, name string) v1alpha1.SRETrigger {
	t.Helper()
	raw, err := os.ReadFile(filepath.Join("..", "..", "docs", "triggers", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var tr v1alpha1.SRETrigger
	if err := yaml.UnmarshalStrict(raw, &tr); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return tr
}

func compiledExample(t *testing.T, name string) *trigger.Compiled {
	t.Helper()
	return mustCompile(t, loadExample(t, name).Spec, chartLimits)
}

func TestHT16_ExampleTriggersAreTheTenInDocsAndEachCompilesInShadow(t *testing.T) {
	files, err := filepath.Glob(filepath.Join("..", "..", "docs", "triggers", "*.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var found []string
	for _, f := range files {
		found = append(found, strings.TrimSuffix(filepath.Base(f), ".yaml"))
	}
	slices.Sort(found)
	if !slices.Equal(found, exampleNames) {
		t.Fatalf("docs/triggers holds %v, want %v", found, exampleNames)
	}
	for _, name := range exampleNames {
		tr := loadExample(t, name)
		if tr.Name != name || tr.Kind != "SRETrigger" || tr.APIVersion != "kaddie.org/v1alpha1" {
			t.Errorf("%s: %s %s named %q", name, tr.APIVersion, tr.Kind, tr.Name)
		}
		if tr.Spec.Mode != v1alpha1.TriggerModeShadow {
			t.Errorf("%s: mode %q, want Shadow", name, tr.Spec.Mode)
		}
		if tr.Spec.Session.Goal == "" || len(tr.Spec.Session.Goal) > 2000 {
			t.Errorf("%s: the goal is %d characters", name, len(tr.Spec.Session.Goal))
		}
		if _, err := trigger.Compile(tr.Spec, chartLimits); err != nil {
			t.Errorf("%s does not compile: %v", name, err)
		}
	}
}

func TestHT16_ExampleTriggersHaveTheSourcesAndNoiseControlsTheDocsSay(t *testing.T) {
	type want struct {
		source   trigger.Source
		cooldown time.Duration
		hold     time.Duration
		subject  bool
	}
	for name, w := range map[string]want{
		"rollout-stuck":     {trigger.SourceWatch, time.Hour, 5 * time.Minute, false},
		"node-not-ready":    {trigger.SourceWatch, time.Hour, 5 * time.Minute, false},
		"crashloop":         {trigger.SourceWatch, time.Hour, 0, true},
		"failed-scheduling": {trigger.SourceWatch, time.Hour, 0, true},
		"job-failed":        {trigger.SourceWatch, time.Hour, 0, true},
		"cert-manager":      {trigger.SourceWatch, 6 * time.Hour, 10 * time.Minute, false},
		"argocd":            {trigger.SourceWatch, time.Hour, 10 * time.Minute, false},
		"flux":              {trigger.SourceWatch, time.Hour, 10 * time.Minute, false},
		"daily-digest":      {trigger.SourceSchedule, 0, 0, false},
		"alertmanager":      {trigger.SourceWebhook, 30 * time.Minute, 0, false},
	} {
		c := compiledExample(t, name)
		if c.Source != w.source || c.Cooldown != w.cooldown || c.For != w.hold || c.HasSubject() != w.subject {
			t.Errorf("%s: source %s, cooldown %s, for %s, subject %v; want %+v", name, c.Source, c.Cooldown, c.For, c.HasSubject(), w)
		}
	}
	if tr := loadExample(t, "alertmanager"); tr.Spec.Webhook.Path != "alertmanager" ||
		tr.Spec.Webhook.Auth.Type != "HMAC" || tr.Spec.Webhook.Auth.SecretName != "kaddie-webhook-alertmanager" ||
		tr.Spec.Webhook.Subject != "payload.groupKey" || tr.Spec.Webhook.ExpireAfter != "24h" {
		t.Errorf("alertmanager webhook: %+v", tr.Spec.Webhook)
	}
	// 2026-12-18 is a Friday: the digest after it is Monday 08:00 UTC.
	c := compiledExample(t, "daily-digest")
	fri := time.Date(2026, 12, 18, 8, 0, 0, 0, time.UTC)
	if got, want := c.Schedule.Next(fri.Add(-time.Minute)), fri; !got.Equal(want) {
		t.Errorf("daily-digest next before Friday 08:00 is %s, want %s", got, want)
	}
	if got, want := c.Schedule.Next(fri), time.Date(2026, 12, 21, 8, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Errorf("daily-digest next after Friday 08:00 is %s, want Monday %s", got, want)
	}
}

func cond(typ, status, reason string) map[string]any {
	return map[string]any{"type": typ, "status": status, "reason": reason}
}

func withConditions(conds ...any) map[string]any {
	return map[string]any{"status": map[string]any{"conditions": conds}}
}

func crashingPod(restarts int64, waiting string) map[string]any {
	state := map[string]any{"running": map[string]any{}}
	if waiting != "" {
		state = map[string]any{"waiting": map[string]any{"reason": waiting}}
	}
	return map[string]any{"status": map[string]any{"containerStatuses": []any{
		map[string]any{"name": "ok", "restartCount": int64(0), "state": map[string]any{"running": map[string]any{}}},
		map[string]any{"name": "app", "restartCount": restarts, "state": state},
	}}}
}

func event(reason string, first, last time.Time) map[string]any {
	return map[string]any{
		"reason":         reason,
		"involvedObject": map[string]any{"apiVersion": "v1", "kind": "Pod", "namespace": "prod", "name": "web-1"},
		"firstTimestamp": first.UTC().Format(time.RFC3339),
		"lastTimestamp":  last.UTC().Format(time.RFC3339),
	}
}

func TestHT16_ExampleWatchTriggersMatchTheObjectsTheyAreFor(t *testing.T) {
	now := time.Date(2026, 12, 19, 12, 0, 0, 0, time.UTC)
	cases := []struct {
		trigger string
		name    string
		object  map[string]any
		want    bool
	}{
		{"rollout-stuck", "deadline exceeded", withConditions(cond("Available", "True", "MinimumReplicasAvailable"), cond("Progressing", "False", "ProgressDeadlineExceeded")), true},
		{"rollout-stuck", "progressing", withConditions(cond("Progressing", "True", "NewReplicaSetAvailable")), false},
		{"rollout-stuck", "no status yet", map[string]any{}, false},

		{"node-not-ready", "ready false", withConditions(cond("MemoryPressure", "False", ""), cond("Ready", "False", "KubeletNotReady")), true},
		{"node-not-ready", "ready unknown", withConditions(cond("Ready", "Unknown", "NodeStatusUnknown")), true},
		{"node-not-ready", "ready", withConditions(cond("Ready", "True", "KubeletReady")), false},
		{"node-not-ready", "memory pressure alone", withConditions(cond("Ready", "True", ""), cond("MemoryPressure", "True", "")), false},

		{"crashloop", "five restarts in backoff", crashingPod(5, "CrashLoopBackOff"), true},
		{"crashloop", "four restarts in backoff", crashingPod(4, "CrashLoopBackOff"), false},
		{"crashloop", "many restarts, running", crashingPod(9, ""), false},
		{"crashloop", "many restarts, other wait", crashingPod(9, "ImagePullBackOff"), false},
		{"crashloop", "pending pod", map[string]any{"status": map[string]any{"phase": "Pending"}}, false},

		{"failed-scheduling", "repeated for 15 minutes and still going", event("FailedScheduling", now.Add(-15*time.Minute), now.Add(-time.Minute)), true},
		{"failed-scheduling", "first seen 3 minutes ago", event("FailedScheduling", now.Add(-3*time.Minute), now.Add(-time.Minute)), false},
		{"failed-scheduling", "stopped 20 minutes ago", event("FailedScheduling", now.Add(-2*time.Hour), now.Add(-20*time.Minute)), false},
		{"failed-scheduling", "another reason", event("Scheduled", now.Add(-15*time.Minute), now.Add(-time.Minute)), false},
		{"failed-scheduling", "no timestamps", map[string]any{"reason": "FailedScheduling", "involvedObject": map[string]any{"kind": "Pod"}}, false},

		{"job-failed", "failed", withConditions(cond("Failed", "True", "BackoffLimitExceeded")), true},
		{"job-failed", "complete", withConditions(cond("Complete", "True", "")), false},
		{"job-failed", "failed condition false", withConditions(cond("Failed", "False", "")), false},

		{"cert-manager", "not ready", withConditions(cond("Ready", "False", "Failed")), true},
		{"cert-manager", "ready unknown", withConditions(cond("Ready", "Unknown", "")), true},
		{"cert-manager", "ready", withConditions(cond("Ready", "True", "Ready")), false},
		{"cert-manager", "no conditions yet", map[string]any{"status": map[string]any{}}, false},

		{"argocd", "degraded", map[string]any{"status": map[string]any{"health": map[string]any{"status": "Degraded"}}}, true},
		{"argocd", "progressing", map[string]any{"status": map[string]any{"health": map[string]any{"status": "Progressing"}}}, false},
		{"argocd", "healthy", map[string]any{"status": map[string]any{"health": map[string]any{"status": "Healthy"}}}, false},
		{"argocd", "not synced yet", map[string]any{"status": map[string]any{}}, false},

		{"flux", "failed", withConditions(cond("Ready", "False", "BuildFailed")), true},
		{"flux", "reconciling", withConditions(cond("Ready", "Unknown", "Progressing")), false},
		{"flux", "ready", withConditions(cond("Ready", "True", "ReconciliationSucceeded")), false},
	}
	for _, tc := range cases {
		got, err := compiledExample(t, tc.trigger).WatchWhen(context.Background(), tc.object, now)
		if err != nil || got != tc.want {
			t.Errorf("%s, %s: when = %v, %v; want %v", tc.trigger, tc.name, got, err, tc.want)
		}
	}
}

func TestHT16_ExampleAlertmanagerFiresOnFiringCriticalAndWarningGroupsOnly(t *testing.T) {
	c := compiledExample(t, "alertmanager")
	payload := func(status, severity string) map[string]any {
		return map[string]any{"status": status, "groupKey": "{}:{alertname=\"KubePodCrashLooping\"}", "commonLabels": map[string]any{"severity": severity}}
	}
	for _, tc := range []struct {
		status, severity string
		want             bool
	}{
		{"firing", "critical", true}, {"firing", "warning", true},
		{"firing", "info", false}, {"resolved", "critical", false},
	} {
		got, err := c.WebhookWhen(context.Background(), payload(tc.status, tc.severity))
		if err != nil || got != tc.want {
			t.Errorf("%s/%s: %v, %v; want %v", tc.status, tc.severity, got, err, tc.want)
		}
	}
	if got, err := c.WebhookWhen(context.Background(), map[string]any{"status": "firing"}); err != nil || got {
		t.Errorf("no commonLabels: %v, %v; want false", got, err)
	}
	if name, ok := c.WebhookSubject(context.Background(), payload("firing", "critical")); !ok || name != `{}:{alertname="KubePodCrashLooping"}` {
		t.Errorf("subject %q, %v; want the groupKey", name, ok)
	}
}

func TestHT16_ExampleSubjectsFollowTheOwnerSoOneWorkloadIsOneInstance(t *testing.T) {
	g, pod := chain()
	w := &trigger.Walker{Getter: g, TTL: time.Minute}

	got, err := compiledExample(t, "crashloop").WatchSubject(context.Background(), pod, w)
	if err != nil || got != depRef {
		t.Errorf("crashloop: the pod's subject is %+v, %v; want its Deployment", got, err)
	}

	ev := event("FailedScheduling", time.Now().Add(-time.Hour), time.Now())
	got, err = compiledExample(t, "failed-scheduling").WatchSubject(context.Background(), ev, w)
	if err != nil || got != depRef {
		t.Errorf("failed-scheduling: the event's subject is %+v, %v; want the involved pod's Deployment", got, err)
	}

	cronJob := trigger.Ref{APIVersion: "batch/v1", Kind: "CronJob", Namespace: "prod", Name: "nightly"}
	jobObj := object("batch/v1", "Job", "prod", "nightly-29", "j1", controllerRef("batch/v1", "CronJob", "nightly", "c1"))
	g.objects[cronJob] = object("batch/v1", "CronJob", "prod", "nightly", "c1", nil)
	got, err = compiledExample(t, "job-failed").WatchSubject(context.Background(), jobObj, w)
	if err != nil || got != cronJob {
		t.Errorf("job-failed: the Job's subject is %+v, %v; want its CronJob", got, err)
	}
}
