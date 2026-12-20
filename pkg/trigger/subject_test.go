package trigger_test

import (
	"encoding/json"
	"regexp"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

func podSubject(name string) trigger.Subject {
	return trigger.Subject{Object: &trigger.ObjectSubject{APIVersion: "v1", Resource: "pods", Namespace: "prod", Name: name}}
}

func TestInstanceIDIsStableAndSeparatesWhatItShould(t *testing.T) {
	base := trigger.InstanceID("crashloop", "uid-1", v1alpha1.TriggerModeActive, podSubject("web-1"))
	if !regexp.MustCompile(`^tri_[0-9a-f]{32}$`).MatchString(base) {
		t.Fatalf("ID %q is not tri_ and 32 hex characters", base)
	}
	if again := trigger.InstanceID("crashloop", "uid-1", v1alpha1.TriggerModeActive, podSubject("web-1")); again != base {
		t.Fatalf("the same object got %s and %s", base, again)
	}
	for name, id := range map[string]string{
		"another object":       trigger.InstanceID("crashloop", "uid-1", v1alpha1.TriggerModeActive, podSubject("web-2")),
		"another mode":         trigger.InstanceID("crashloop", "uid-1", v1alpha1.TriggerModeShadow, podSubject("web-1")),
		"another trigger UID":  trigger.InstanceID("crashloop", "uid-2", v1alpha1.TriggerModeActive, podSubject("web-1")),
		"another trigger name": trigger.InstanceID("other", "uid-1", v1alpha1.TriggerModeActive, podSubject("web-1")),
		"another API version": trigger.InstanceID("crashloop", "uid-1", v1alpha1.TriggerModeActive,
			trigger.Subject{Object: &trigger.ObjectSubject{APIVersion: "v2", Resource: "pods", Namespace: "prod", Name: "web-1"}}),
	} {
		if id == base {
			t.Fatalf("%s kept the instance ID", name)
		}
	}
}

func TestWebhookInstanceIDFollowsTheName(t *testing.T) {
	a := trigger.InstanceID("am", "u", v1alpha1.TriggerModeActive, trigger.Subject{Name: "group-1"})
	if a != trigger.InstanceID("am", "u", v1alpha1.TriggerModeActive, trigger.Subject{Name: "group-1"}) {
		t.Fatal("the same webhook name got two IDs")
	}
	if a == trigger.InstanceID("am", "u", v1alpha1.TriggerModeActive, trigger.Subject{Name: "group-2"}) {
		t.Fatal("two webhook names share an ID")
	}
	if a == trigger.InstanceID("am", "u", v1alpha1.TriggerModeActive, trigger.Subject{}) {
		t.Fatal("a name and no subject share an ID")
	}
}

func TestSubjectJSONShapes(t *testing.T) {
	for _, tc := range []struct {
		in   trigger.Subject
		want string
	}{
		{podSubject("web-1"), `{"apiVersion":"v1","resource":"pods","namespace":"prod","name":"web-1"}`},
		{trigger.Subject{Name: "g"}, `"g"`},
		{trigger.Subject{}, `null`},
	} {
		b, err := json.Marshal(tc.in)
		if err != nil || string(b) != tc.want {
			t.Fatalf("marshal: %s, %v; want %s", b, err, tc.want)
		}
		var back trigger.Subject
		if err := json.Unmarshal(b, &back); err != nil {
			t.Fatal(err)
		}
		if again, _ := json.Marshal(back); string(again) != tc.want {
			t.Fatalf("round trip: %s, want %s", again, tc.want)
		}
	}
}

func fired(t time.Time) *trigger.Instance {
	in := trigger.Instance{Source: trigger.SourceWatch}.Fired(t, nil)
	return &in
}

func TestDecideAppliesFiringAndCooldown(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.UTC)
	cleared := fired(now.Add(-30 * time.Minute)).Cleared()
	for name, tc := range map[string]struct {
		in       *trigger.Instance
		cooldown time.Duration
		want     trigger.Verdict
	}{
		"new instance":              {nil, time.Hour, trigger.Fire},
		"already firing":            {fired(now.Add(-time.Hour)), 0, trigger.AlreadyFiring},
		"inside the cooldown":       {&cleared, time.Hour, trigger.CoolingDown},
		"cooldown passed":           {&cleared, 10 * time.Minute, trigger.Fire},
		"no cooldown":               {&cleared, 0, trigger.Fire},
		"cooldown ends exactly now": {&cleared, 30 * time.Minute, trigger.Fire},
	} {
		if got := trigger.Decide(tc.in, tc.cooldown, now); got != tc.want {
			t.Fatalf("%s: verdict %d, want %d", name, got, tc.want)
		}
	}
}

func TestFiredAndClearedChangeOnlyWhatTheyShould(t *testing.T) {
	now := time.Date(2026, 1, 1, 12, 0, 0, 0, time.FixedZone("x", 3600))
	in := trigger.Instance{ID: "tri_1", Source: trigger.SourceWatch}
	one := in.Fired(now, json.RawMessage(`{"fire":1}`))
	if !one.CurrentlyFiring || one.CountFired != 1 || one.LastFired == nil || one.LastFired.Location() != time.UTC || string(one.Signal) != `{"fire":1}` {
		t.Fatalf("fired: %+v", one)
	}
	if in.CountFired != 0 {
		t.Fatal("Fired changed its receiver")
	}
	clr := one.Cleared()
	want := one
	want.CurrentlyFiring = false
	if clr.CurrentlyFiring || clr.CountFired != 1 || string(clr.Signal) != string(one.Signal) || !clr.LastFired.Equal(*one.LastFired) {
		t.Fatalf("cleared must change currentlyFiring only: %+v", clr)
	}
	two := clr.Fired(now.Add(time.Hour), nil)
	if two.CountFired != 2 {
		t.Fatalf("the same instance firing twice: countFired %d, want 2", two.CountFired)
	}
	sched := trigger.Instance{Source: trigger.SourceSchedule}.Fired(now, nil)
	if sched.CurrentlyFiring || sched.CountFired != 1 {
		t.Fatalf("a schedule instance never stays firing: %+v", sched)
	}
}
