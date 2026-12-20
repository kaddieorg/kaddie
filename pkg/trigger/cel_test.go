package trigger_test

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

var lim = trigger.Limits{CostLimit: 100000, Timeout: time.Second}

func watchSpec(when, subject string) v1alpha1.SRETriggerSpec {
	return v1alpha1.SRETriggerSpec{Watch: &v1alpha1.WatchSource{APIVersion: "v1", Resource: "pods", When: when, Subject: subject}}
}

func mustCompile(t *testing.T, spec v1alpha1.SRETriggerSpec, l trigger.Limits) *trigger.Compiled {
	t.Helper()
	c, err := trigger.Compile(spec, l)
	if err != nil {
		t.Fatalf("Compile: %v", err)
	}
	return c
}

func invalidReason(t *testing.T, err error) trigger.InvalidReason {
	t.Helper()
	var inv *trigger.InvalidError
	if !errors.As(err, &inv) {
		t.Fatalf("want an InvalidError, got %v", err)
	}
	return inv.Reason
}

func TestOverCostExpressionIsInvalidRatherThanSlow(t *testing.T) {
	c := mustCompile(t, watchSpec("object.items.all(a, object.items.all(b, a >= 0))", ""), trigger.Limits{CostLimit: 1000, Timeout: time.Second})
	items := make([]any, 300)
	for i := range items {
		items[i] = int64(i)
	}
	start := time.Now()
	_, err := c.WatchWhen(context.Background(), map[string]any{"items": items}, time.Now())
	if !errors.Is(err, trigger.ErrOverLimit) || invalidReason(t, err) != trigger.InvalidExpression {
		t.Fatalf("over-cost when: want InvalidExpression wrapping ErrOverLimit, got %v", err)
	}
	if d := time.Since(start); d > 2*time.Second {
		t.Fatalf("the over-cost expression ran for %s", d)
	}
}

func TestExpressionsThatDoNotCompileAreInvalid(t *testing.T) {
	for name, spec := range map[string]v1alpha1.SRETriggerSpec{
		"syntax":            watchSpec("object.status.(", ""),
		"not a bool":        watchSpec("1 + 1", ""),
		"owner in when":     watchSpec("owner(object).kind == 'Deployment'", ""),
		"unknown variable":  watchSpec("payload.x == 1", ""),
		"subject syntax":    watchSpec("true", "owner("),
		"bad duration":      {Watch: &v1alpha1.WatchSource{APIVersion: "v1", Resource: "pods", When: "true", For: "soon"}},
		"webhook not bool":  {Webhook: &v1alpha1.WebhookSource{Path: "x", When: "'x'"}},
		"webhook owner":     {Webhook: &v1alpha1.WebhookSource{Path: "x", When: "true", Subject: "owner(payload).name"}},
		"webhook non-str":   {Webhook: &v1alpha1.WebhookSource{Path: "x", When: "true", Subject: "1"}},
		"webhook object":    {Webhook: &v1alpha1.WebhookSource{Path: "x", When: "object.a == 1"}},
		"six-field cron":    {Schedule: &v1alpha1.ScheduleSource{Cron: "0 0 * * * *"}},
		"descriptor cron":   {Schedule: &v1alpha1.ScheduleSource{Cron: "@daily"}},
		"unknown time zone": {Schedule: &v1alpha1.ScheduleSource{Cron: "0 0 * * *", Timezone: "Mars/Olympus"}},
	} {
		t.Run(name, func(t *testing.T) {
			_, err := trigger.Compile(spec, lim)
			want := trigger.InvalidExpression
			if spec.Schedule != nil {
				want = trigger.InvalidSchedule
			}
			if got := invalidReason(t, err); got != want {
				t.Fatalf("reason %s, want %s", got, want)
			}
		})
	}
}

func TestWatchWhenOverObjectAndNow(t *testing.T) {
	c := mustCompile(t, watchSpec(
		"object.status.conditions.exists(c, c.type == 'Ready' && c.status == 'False') && now > timestamp('2026-01-01T00:00:00Z')", ""), lim)
	obj := map[string]any{"status": map[string]any{"conditions": []any{map[string]any{"type": "Ready", "status": "False"}}}}
	for _, tc := range []struct {
		name string
		obj  map[string]any
		want bool
	}{
		{"holds", obj, true},
		{"missing key is false, not an error", map[string]any{}, false},
		{"clears", map[string]any{"status": map[string]any{"conditions": []any{}}}, false},
	} {
		got, err := c.WatchWhen(context.Background(), tc.obj, time.Date(2026, 6, 1, 0, 0, 0, 0, time.UTC))
		if err != nil || got != tc.want {
			t.Fatalf("%s: got %v, %v; want %v", tc.name, got, err, tc.want)
		}
	}
}

func TestWebhookWhenAndSubject(t *testing.T) {
	c := mustCompile(t, v1alpha1.SRETriggerSpec{Webhook: &v1alpha1.WebhookSource{Path: "am", When: "payload.status == 'firing'"}}, lim)
	ctx := context.Background()
	if ok, err := c.WebhookWhen(ctx, map[string]any{"status": "firing"}); err != nil || !ok {
		t.Fatalf("firing payload: %v %v", ok, err)
	}
	if name, ok := c.WebhookSubject(ctx, map[string]any{"name": "disk-full"}); !ok || name != "disk-full" {
		t.Fatalf("default subject payload.name: %q %v", name, ok)
	}
	long := make([]byte, 254)
	for i := range long {
		long[i] = 'a'
	}
	for name, p := range map[string]map[string]any{
		"missing":  {},
		"empty":    {"name": ""},
		"not text": {"name": 7},
		"too long": {"name": string(long)},
	} {
		if n, ok := c.WebhookSubject(ctx, p); ok {
			t.Fatalf("%s name accepted as %q", name, n)
		}
	}
	if c.ExpireAfter != 24*time.Hour {
		t.Fatalf("expireAfter default %s, want 24h", c.ExpireAfter)
	}
}

func TestDurationsAreParsed(t *testing.T) {
	spec := watchSpec("true", "")
	spec.Watch.For = "5m"
	spec.Controls = &v1alpha1.TriggerControls{Cooldown: "1h30m"}
	c := mustCompile(t, spec, lim)
	if c.For != 5*time.Minute || c.Cooldown != 90*time.Minute {
		t.Fatalf("for %s cooldown %s", c.For, c.Cooldown)
	}
}

type staticOwners map[string]trigger.Ref

func (s staticOwners) Owner(_ context.Context, from trigger.Ref, _ map[string]any) (trigger.Ref, error) {
	if r, ok := s[from.Name]; ok {
		return r, nil
	}
	return trigger.Ref{}, fmt.Errorf("%w: %s", trigger.ErrTransient, from.Name)
}

func TestWatchSubjectUsesOwnerAndRefusesWhatIsNotAReference(t *testing.T) {
	pod := map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "web-1", "namespace": "prod"}}
	owners := staticOwners{"web-1": {APIVersion: "apps/v1", Kind: "Deployment", Namespace: "prod", Name: "web"}}
	c := mustCompile(t, watchSpec("true", "owner(object)"), lim)
	if !c.HasSubject() {
		t.Fatal("HasSubject false")
	}
	got, err := c.WatchSubject(context.Background(), pod, owners)
	if err != nil || got != (trigger.Ref{APIVersion: "apps/v1", Kind: "Deployment", Namespace: "prod", Name: "web"}) {
		t.Fatalf("owner(object): %+v, %v", got, err)
	}

	c = mustCompile(t, watchSpec("true", "owner(object.involvedObject)"), lim)
	event := map[string]any{"involvedObject": map[string]any{"apiVersion": "v1", "kind": "Pod", "namespace": "prod", "name": "web-1"}}
	if got, err = c.WatchSubject(context.Background(), event, owners); err != nil || got.Name != "web" {
		t.Fatalf("owner(involvedObject): %+v, %v", got, err)
	}

	c = mustCompile(t, watchSpec("true", "object.metadata.name"), lim)
	if _, err = c.WatchSubject(context.Background(), pod, owners); invalidReasonOrEmpty(err) != trigger.InvalidExpression {
		t.Fatalf("a string subject must be InvalidExpression, got %v", err)
	}
	c = mustCompile(t, watchSpec("true", "{'kind': 'Deployment'}"), lim)
	if _, err = c.WatchSubject(context.Background(), pod, owners); invalidReasonOrEmpty(err) != trigger.InvalidExpression {
		t.Fatalf("a partial reference must be InvalidExpression, got %v", err)
	}
}

func invalidReasonOrEmpty(err error) trigger.InvalidReason {
	var inv *trigger.InvalidError
	if errors.As(err, &inv) {
		return inv.Reason
	}
	return ""
}

func TestAnOwnerLookupThatFailsTransientlyIsNotAnInvalidTrigger(t *testing.T) {
	c := mustCompile(t, watchSpec("true", "owner(object)"), lim)
	pod := map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "unknown", "namespace": "prod"}}
	_, err := c.WatchSubject(context.Background(), pod, staticOwners{})
	if !errors.Is(err, trigger.ErrTransient) || invalidReasonOrEmpty(err) != "" {
		t.Fatalf("want ErrTransient and no InvalidError, got %v", err)
	}
}

type slowOwners struct{ d time.Duration }

func (s slowOwners) Owner(ctx context.Context, from trigger.Ref, _ map[string]any) (trigger.Ref, error) {
	select {
	case <-time.After(s.d):
	case <-ctx.Done():
		return trigger.Ref{}, ctx.Err()
	}
	return from, nil
}

func TestOwnerLookupsDoNotCountAgainstTheTimeout(t *testing.T) {
	c := mustCompile(t, watchSpec("true", "owner(object)"), trigger.Limits{CostLimit: 100000, Timeout: 50 * time.Millisecond})
	pod := map[string]any{"apiVersion": "v1", "kind": "Pod", "metadata": map[string]any{"name": "web-1", "namespace": "prod"}}
	if _, err := c.WatchSubject(context.Background(), pod, slowOwners{d: 200 * time.Millisecond}); err != nil {
		t.Fatalf("a 200 ms owner read under a 50 ms timeout: %v", err)
	}
}
