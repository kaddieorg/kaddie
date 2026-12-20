package triggers_test

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	fakeclient "sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/killswitch"
	"github.com/kaddieorg/kaddie/pkg/sessions/triggers"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

const crashing = "object.status.restarts > 3"

func decodeSignal(t *testing.T, raw json.RawMessage) trigger.Signal {
	t.Helper()
	var s trigger.Signal
	if err := json.Unmarshal(raw, &s); err != nil {
		t.Fatalf("signal %s: %v", raw, err)
	}
	return s
}

func TestHT16_ActiveFiresAfterForAndNotOnAConditionThatClears(t *testing.T) {
	e := newEnv(t)
	tr := watchTrigger("rollout-stuck", v1alpha1.TriggerModeActive, "v1", "pods", crashing)
	tr.Spec.Watch.For = "5m"
	e.install(tr)

	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.advance(4 * time.Minute)
	if n := e.sessions.startCount(); n != 0 {
		t.Fatalf("started %d sessions before for elapsed", n)
	}
	e.cluster.apply(podsGVR, pod("web-1", "p1", 0))
	e.advance(2 * time.Minute)
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.advance(4 * time.Minute)
	if n := e.sessions.startCount(); n != 0 {
		t.Fatalf("a flap must reset the hold; started %d sessions", n)
	}

	e.advance(2 * time.Minute)
	if n := e.sessions.startCount(); n != 1 {
		t.Fatalf("want one session after for, got %d", n)
	}
	call := e.sessions.starts[0]
	in := e.onlyInstance()
	sig := decodeSignal(t, call.Signal)
	if call.Fire != 1 || call.Instance != in.ID || sig.TriggerInstance != in.ID || sig.Fire != 1 || sig.Mode != v1alpha1.TriggerModeActive {
		t.Fatalf("start call %+v instance %+v signal %+v", call, in, sig)
	}
	if sig.Object == nil || sig.Object.Name != "web-1" || sig.Object.Resource != "pods" || sig.Object.ResourceVersion != "1" || sig.HeldFor == "" {
		t.Fatalf("watch signal: %+v", sig.Object)
	}
	if strings.Contains(string(call.Signal), "restarts") {
		t.Fatalf("the signal carries the object's body: %s", call.Signal)
	}
	if !in.CurrentlyFiring || in.CountFired != 1 || string(in.Signal) != string(call.Signal) {
		t.Fatalf("instance: %+v", in)
	}
}

func crashloopOwners(e *env, replicas int) {
	e.cluster.apply(deploymentsGVR, obj("apps/v1", "Deployment", "prod", "web", "d1", nil))
	e.cluster.apply(rsGVR, ownedBy(obj("apps/v1", "ReplicaSet", "prod", "web-abc", "r1", nil), "apps/v1", "Deployment", "web", "d1"))
	for i := range replicas {
		e.cluster.apply(podsGVR, ownedBy(pod(podName(i), "p"+podName(i), 9), "apps/v1", "ReplicaSet", "web-abc", "r1"))
	}
}

func crashloopTrigger() *v1alpha1.SRETrigger {
	tr := watchTrigger("crashloop", v1alpha1.TriggerModeActive, "v1", "pods", crashing)
	tr.Spec.Watch.Subject = "owner(object)"
	tr.Spec.Watch.For = "1m"
	tr.Spec.Controls = &v1alpha1.TriggerControls{Cooldown: "1h"}
	return tr
}

func TestHT16_TwoHundredCrashloopingPodsMakeOneInstanceAndOneSession(t *testing.T) {
	e := newEnv(t)
	crashloopOwners(e, 200)
	e.install(crashloopTrigger())
	e.advance(2 * time.Minute)

	if n := e.sessions.startCount(); n != 1 {
		t.Fatalf("200 pods of one Deployment started %d sessions", n)
	}
	in := e.onlyInstance()
	if in.Subject.Object == nil || in.Subject.Object.Name != "web" || in.Subject.Object.Resource != "deployments" || in.Subject.Object.Namespace != "prod" {
		t.Fatalf("the instance is keyed on the Deployment, got %+v", in.Subject)
	}
	sig := decodeSignal(t, e.sessions.starts[0].Signal)
	if sig.Object == nil || sig.Object.Kind != "Pod" || sig.Subject == nil {
		t.Fatalf("the signal keeps the matched pod and names the subject: %s", e.sessions.starts[0].Signal)
	}
	e.advance(5 * time.Minute)
	if e.sessions.startCount() != 1 {
		t.Fatal("further ticks started more sessions")
	}
}

func TestHT16_CooldownHoldsAFireBackUntilItHasPassed(t *testing.T) {
	e := newEnv(t)
	e.install(crashloopTrigger())
	crashloopOwners(e, 1)
	e.advance(2 * time.Minute)
	if e.sessions.startCount() != 1 {
		t.Fatal("first crash did not start a session")
	}

	e.cluster.apply(podsGVR, ownedBy(pod(podName(0), "p"+podName(0), 0), "apps/v1", "ReplicaSet", "web-abc", "r1"))
	e.advance(time.Minute)
	if in := e.onlyInstance(); in.CurrentlyFiring {
		t.Fatalf("recovery must clear the instance: %+v", in)
	}
	putsBefore := e.store.putCount()

	e.cluster.apply(podsGVR, ownedBy(pod(podName(0), "p"+podName(0), 9), "apps/v1", "ReplicaSet", "web-abc", "r1"))
	e.advance(2 * time.Minute)
	e.advance(10 * time.Minute)
	if e.sessions.startCount() != 1 || e.store.putCount() != putsBefore {
		t.Fatalf("inside the cooldown: %d sessions, %d writes (was %d)", e.sessions.startCount(), e.store.putCount(), putsBefore)
	}
	e.advance(time.Hour)
	if e.sessions.startCount() != 2 {
		t.Fatalf("after the cooldown the crash must start a second session, got %d", e.sessions.startCount())
	}
	in := e.onlyInstance()
	if in.CountFired != 2 || e.sessions.starts[1].Fire != 2 {
		t.Fatalf("the same object firing twice is one instance with countFired 2: %+v", in)
	}
	e.advance(time.Minute)
	st, _ := e.status.status("crashloop")
	if st.SuppressedToday["Cooldown"] != 1 {
		t.Fatalf("a held-back fire retried every tick is counted once, got %+v", st.SuppressedToday)
	}
}

func TestHT16_RestartFiresNothingForAStillFiringInstanceAndClearsOneThatCleared(t *testing.T) {
	e := newEnv(t)
	tr := watchTrigger("crashloop", v1alpha1.TriggerModeActive, "v1", "pods", crashing)
	e.install(tr)
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.cluster.apply(podsGVR, pod("web-2", "p2", 9))
	e.tick()
	if e.sessions.startCount() != 2 {
		t.Fatalf("setup: want 2 sessions, got %d", e.sessions.startCount())
	}

	e.cluster.apply(podsGVR, pod("web-2", "p2", 0))
	e.restart()
	e.install(tr)
	e.advance(time.Minute)

	if e.sessions.startCount() != 0 {
		t.Fatalf("failover started %d sessions for instances that were already firing", e.sessions.startCount())
	}
	firing := map[string]bool{}
	for _, in := range e.instances() {
		firing[in.Subject.Object.Name] = in.CurrentlyFiring
	}
	if !firing["web-1"] || firing["web-2"] {
		t.Fatalf("web-1 still holds and stays firing, web-2 cleared meanwhile and is cleared: %v", firing)
	}
}

func TestHT17_ShadowRecordsOnlyAndPromotionStartsSessionsInNewInstances(t *testing.T) {
	e := newEnv(t)
	tr := watchTrigger("crashloop", "", "v1", "pods", crashing)
	tr.Spec.Watch.For = "1m"
	e.install(tr)
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.advance(2 * time.Minute)

	if e.sessions.startCount() != 0 {
		t.Fatal("a Shadow trigger started a session")
	}
	shadow := e.onlyInstance()
	if shadow.Mode != v1alpha1.TriggerModeShadow || !shadow.CurrentlyFiring || shadow.CountFired != 1 || shadow.LastFired == nil {
		t.Fatalf("shadow instance: %+v", shadow)
	}

	active := tr.DeepCopy()
	active.Spec.Mode = v1alpha1.TriggerModeActive
	active.ResourceVersion = "2"
	e.install(active)

	if e.sessions.startCount() != 1 {
		t.Fatalf("promotion must start a session for the condition that still holds, got %d", e.sessions.startCount())
	}
	byMode := map[v1alpha1.TriggerMode]trigger.Instance{}
	for _, in := range e.instances() {
		byMode[in.Mode] = in
	}
	if len(byMode) != 2 || byMode[v1alpha1.TriggerModeActive].ID == shadow.ID || byMode[v1alpha1.TriggerModeShadow].CountFired != 1 {
		t.Fatalf("Shadow and Active instances are separate: %+v", byMode)
	}
	if call := e.sessions.starts[0]; call.Instance != byMode[v1alpha1.TriggerModeActive].ID || call.Fire != 1 {
		t.Fatalf("start call %+v", call)
	}
	e.advance(time.Minute)
	byMode = map[v1alpha1.TriggerMode]trigger.Instance{}
	for _, in := range e.instances() {
		byMode[in.Mode] = in
	}
	if byMode[v1alpha1.TriggerModeShadow].CurrentlyFiring || !byMode[v1alpha1.TriggerModeActive].CurrentlyFiring {
		t.Fatalf("after promotion only the Active instance fires: %+v", byMode)
	}
}

func proposal(name, uid, sessionID string, status map[string]any) map[string]any {
	return obj("kaddie.org/v1alpha1", "SREProposal", "kaddie-system", name, uid, map[string]any{
		"spec": map[string]any{"type": "Api", "sessionId": sessionID}, "status": status,
	})
}

func proposalOutcomeTrigger() *v1alpha1.SRETrigger {
	tr := watchTrigger("proposal-outcome", v1alpha1.TriggerModeActive, "kaddie.org/v1alpha1", "sreproposals",
		"has(object.status.execution) && has(object.status.execution.phase)")
	tr.Spec.Session.Resume = "ProposalSession"
	tr.Spec.Controls = &v1alpha1.TriggerControls{Cooldown: "10m"}
	return tr
}

func TestHT18_ProposalOutcomeResumesAnySessionIgnoresDeletedOnesAndNothingAfterRestart(t *testing.T) {
	e := newEnv(t)
	tr := proposalOutcomeTrigger()
	e.install(tr)
	e.sessions.gone["ses_deleted"] = true

	e.cluster.apply(proposalsGVR, proposal("p-old", "u1", "ses_old", map[string]any{"execution": map[string]any{"phase": "Executed"}}))
	e.cluster.apply(proposalsGVR, proposal("p-gone", "u2", "ses_deleted", map[string]any{"execution": map[string]any{"phase": "Failed"}}))
	e.cluster.apply(proposalsGVR, proposal("p-open", "u3", "ses_open", map[string]any{}))
	e.advance(2 * time.Hour)

	if e.sessions.startCount() != 0 || e.sessions.resumeCount() != 1 {
		t.Fatalf("starts %d resumes %d", e.sessions.startCount(), e.sessions.resumeCount())
	}
	r := e.sessions.resumes[0]
	sig := decodeSignal(t, r.Signal)
	if r.Session != "ses_old" || sig.Proposal == nil || sig.Proposal.Outcome != "Executed" || sig.Proposal.Type != "Api" || sig.Object == nil || sig.Object.Kind != "SREProposal" {
		t.Fatalf("resume %+v signal %s", r, r.Signal)
	}
	if len(e.instances()) != 1 {
		t.Fatalf("a deleted session writes nothing: %+v", e.instances())
	}
	e.advance(time.Minute)
	st, _ := e.status.status("proposal-outcome")
	if st.SuppressedToday["SessionGone"] != 1 {
		t.Fatalf("SessionGone counted once, got %+v", st.SuppressedToday)
	}

	e.restart()
	e.sessions.gone["ses_deleted"] = true
	e.install(tr)
	e.advance(time.Hour)
	if e.sessions.resumeCount() != 0 {
		t.Fatalf("a restart resumed %d sessions for outcomes already handled", e.sessions.resumeCount())
	}
}

func TestHT20_UnreadableWatchIsInvalidUntilTheKindIsReadableWithoutARestart(t *testing.T) {
	e := newEnv(t)
	e.cluster.serve("cert-manager.io/v1", "Certificate", certsGVR, true)
	e.cluster.setDenied(certsGVR, true)
	tr := watchTrigger("cert-manager", v1alpha1.TriggerModeShadow, "cert-manager.io/v1", "certificates", "true")
	e.install(tr)
	e.advance(time.Minute)

	st, ok := e.status.status("cert-manager")
	if !ok || len(st.Conditions) != 1 || st.Conditions[0].Type != "Valid" || st.Conditions[0].Status != "False" || st.Conditions[0].Reason != "Unreadable" {
		t.Fatalf("status %+v", st)
	}
	if n := e.cluster.activeHandlers(certsGVR); n != 0 {
		t.Fatalf("an invalid trigger holds %d informer references", n)
	}
	e.cluster.apply(certsGVR, obj("cert-manager.io/v1", "Certificate", "prod", "c", "c1", nil))
	e.advance(time.Minute)
	if len(e.instances()) != 0 {
		t.Fatal("an invalid trigger wrote an instance")
	}

	e.cluster.setDenied(certsGVR, false)
	e.advance(time.Minute)
	st, _ = e.status.status("cert-manager")
	if st.Conditions[0].Status != "True" {
		t.Fatalf("after the role grows the trigger becomes valid: %+v", st.Conditions)
	}
	e.tick()
	if e.onlyInstance().Mode != v1alpha1.TriggerModeShadow {
		t.Fatal("the now-valid trigger did not evaluate the planted object")
	}
}

func TestHT20_UnservedKindAndOverCostExpressionAreInvalid(t *testing.T) {
	e := newEnv(t)
	e.install(watchTrigger("nope", "", "example.com/v1", "widgets", "true"))
	e.install(watchTrigger("bad-cel", "", "v1", "pods", "object.("))
	e.advance(time.Minute)
	for name, reason := range map[string]string{"nope": "Unreadable", "bad-cel": "InvalidExpression"} {
		st, _ := e.status.status(name)
		if len(st.Conditions) != 1 || st.Conditions[0].Reason != reason {
			t.Fatalf("%s: %+v", name, st.Conditions)
		}
	}

	small := newEnv(t, func(c *triggersConfig) { c.Limits = trigger.Limits{CostLimit: 50, Timeout: time.Second} })
	small.install(watchTrigger("heavy", "", "v1", "pods", "object.items.all(a, object.items.all(b, a >= 0))"))
	items := make([]any, 100)
	for i := range items {
		items[i] = int64(i)
	}
	small.cluster.apply(podsGVR, obj("v1", "Pod", "prod", "p", "p1", map[string]any{"items": items}))
	small.advance(time.Minute)
	st, _ := small.status.status("heavy")
	if len(st.Conditions) != 1 || st.Conditions[0].Reason != "InvalidExpression" {
		t.Fatalf("an over-cost expression makes the trigger invalid: %+v", st.Conditions)
	}
	if n := small.cluster.activeHandlers(podsGVR); n != 0 {
		t.Fatalf("the invalid trigger kept %d informer references", n)
	}
}

func TestHT25_HaltedAndTriggersPausedFireNothingWriteNothingAndResume(t *testing.T) {
	e := newEnv(t)
	e.gate.set(true)
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeActive, "v1", "pods", crashing))
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.advance(time.Hour)
	if e.sessions.startCount() != 0 || e.store.putCount() != 0 {
		t.Fatalf("paused: %d sessions, %d instance writes", e.sessions.startCount(), e.store.putCount())
	}

	e.gate.set(false)
	e.ev.Wake()
	if err := e.ev.Settle(context.Background()); err != nil {
		t.Fatal(err)
	}
	if e.sessions.startCount() != 1 {
		t.Fatalf("clearing the pause resumes evaluation at once, got %d sessions", e.sessions.startCount())
	}

	e.gate.set(true)
	e.cluster.apply(podsGVR, pod("web-1", "p1", 0))
	e.advance(time.Minute)
	if in := e.onlyInstance(); !in.CurrentlyFiring {
		t.Fatal("a clear is an instance write and waits for the pause to end")
	}
	e.gate.set(false)
	e.advance(time.Minute)
	if in := e.onlyInstance(); in.CurrentlyFiring {
		t.Fatalf("the instance whose condition cleared during the pause is cleared on resume: %+v", in)
	}
}

func TestHS11_InstancesSurviveATakeoverAndTheCapCountsInstanceLimit(t *testing.T) {
	e := newEnv(t, func(c *triggersConfig) { c.MaxInstancesPerTrigger = 2 })
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeActive, "v1", "pods", crashing))
	for i := range 3 {
		e.cluster.apply(podsGVR, pod(podName(i), "p"+podName(i), 9))
	}
	e.advance(time.Minute)
	if e.sessions.startCount() != 2 || len(e.instances()) != 2 {
		t.Fatalf("cap of 2: %d sessions, %d instances", e.sessions.startCount(), len(e.instances()))
	}
	st, _ := e.status.status("crashloop")
	if st.SuppressedToday["InstanceLimit"] != 1 || *st.Instances != 2 || *st.FiringInstances != 2 || *st.FiredToday != 2 {
		t.Fatalf("status %+v", st)
	}

	e.restart()
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeActive, "v1", "pods", crashing))
	e.advance(time.Minute)
	if e.sessions.startCount() != 0 {
		t.Fatalf("after takeover the loaded instances fire nothing; got %d sessions", e.sessions.startCount())
	}
}

func TestHT16_StatusCountsAndCoalesces(t *testing.T) {
	e := newEnv(t)
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeActive, "v1", "pods", crashing))
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.advance(11 * time.Second)
	st, _ := e.status.status("crashloop")
	if st.FiredToday == nil || *st.FiredToday != 1 || st.LastFired == nil || st.Conditions[0].Status != "True" {
		t.Fatalf("status %+v", st)
	}
	writes := e.status.writeCount()
	e.cluster.apply(podsGVR, pod("web-1", "p1", 10))
	e.advance(11 * time.Second)
	if e.status.writeCount() != writes {
		t.Fatalf("an unchanged status was written %d more times", e.status.writeCount()-writes)
	}
}

func TestHS11_TodaysCountersAreRebuiltOnlyFromAStatusWrittenToday(t *testing.T) {
	fired := int64(7)
	mk := func(at time.Time) *v1alpha1.SRETrigger {
		tr := watchTrigger("crashloop", v1alpha1.TriggerModeActive, "v1", "pods", "false")
		tr.Status.FiredToday = &fired
		tr.Status.SuppressedToday = map[string]int64{"Budget": 3}
		mt := metav1.NewTime(at)
		tr.ManagedFields = []metav1.ManagedFieldsEntry{{Manager: "kaddie-sessions", Subresource: "status", Time: &mt}}
		return tr
	}
	today := newEnv(t)
	today.install(mk(today.clock.Now().Add(-time.Hour)))
	today.advance(time.Minute)
	st, _ := today.status.status("crashloop")
	if st.FiredToday == nil || *st.FiredToday != 7 || st.SuppressedToday["Budget"] != 3 {
		t.Fatalf("a status written today is carried over: %+v", st)
	}

	yesterday := newEnv(t)
	yesterday.install(mk(yesterday.clock.Now().Add(-48 * time.Hour)))
	yesterday.advance(time.Minute)
	st, _ = yesterday.status.status("crashloop")
	if *st.FiredToday != 0 || len(st.SuppressedToday) != 0 {
		t.Fatalf("a status written on another day starts from zero: %+v", st)
	}
}

func TestSuppressedBudgetWritesNothingAndIsCounted(t *testing.T) {
	e := newEnv(t)
	e.sessions.budget = true
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeActive, "v1", "pods", crashing))
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.advance(time.Minute)
	e.advance(time.Minute)
	if len(e.instances()) != 0 {
		t.Fatal("a fire held back by the budget wrote an instance")
	}
	st, _ := e.status.status("crashloop")
	if st.SuppressedToday["Budget"] != 1 {
		t.Fatalf("%+v", st.SuppressedToday)
	}
	e.sessions.budget = false
	e.advance(time.Minute)
	if e.sessions.startCount() != 1 {
		t.Fatal("the held-back fire is retried and starts a session")
	}
}

func TestInstancesOfDeletedTriggersAndColdOnesArePruned(t *testing.T) {
	e := newEnv(t)
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeShadow, "v1", "pods", crashing))
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.tick()
	e.cluster.apply(podsGVR, pod("web-1", "p1", 0))
	e.tick()
	if n, err := e.ev.PruneInstances(context.Background(), e.clock.Now().Add(29*24*time.Hour)); err != nil || n != 0 {
		t.Fatalf("day 29: pruned %d, %v", n, err)
	}
	if n, err := e.ev.PruneInstances(context.Background(), e.clock.Now().Add(31*24*time.Hour)); err != nil || n != 1 {
		t.Fatalf("day 31: pruned %d, %v", n, err)
	}
	if len(e.instances()) != 0 {
		t.Fatal("the instance is still stored")
	}

	e.cluster.apply(podsGVR, pod("web-2", "p2", 9))
	e.tick()
	e.ev.TriggerDeleted("crashloop", "uid-crashloop")
	e.tick()
	if n, _ := e.ev.PruneInstances(context.Background(), e.clock.Now().Add(31*24*time.Hour)); n != 1 {
		t.Fatalf("a firing instance of a deleted trigger goes after 30 days, pruned %d", n)
	}
}

func TestUnreadableConditionCarriesTheErrorItCouldNotCheckThrough(t *testing.T) {
	e := newEnv(t)
	e.cluster.mu.Lock()
	e.cluster.accessErr = errors.New("selfsubjectaccessreviews.authorization.k8s.io is forbidden: " + strings.Repeat("x", 1000))
	e.cluster.mu.Unlock()
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeShadow, "v1", "pods", crashing))
	st, _ := e.status.status("crashloop")
	if len(st.Conditions) != 1 || st.Conditions[0].Reason != "Unreadable" {
		t.Fatalf("status %+v", st)
	}
	msg := st.Conditions[0].Message
	if !strings.Contains(msg, "selfsubjectaccessreviews.authorization.k8s.io is forbidden") || len(msg) > 500 {
		t.Fatalf("the message keeps the underlying error, bounded: %d bytes: %.200s", len(msg), msg)
	}
}

func namespace(name string, labels map[string]any) map[string]any {
	o := obj("v1", "Namespace", "", name, "ns-"+name, nil)
	o["metadata"].(map[string]any)["labels"] = labels
	return o
}

func TestNamespaceSelectorWaitsForTheNamespaceLabelsAndNeverFiresTwice(t *testing.T) {
	e := newEnv(t)
	e.cluster.apply(namespacesGVR, namespace("prod", map[string]any{"team": "web"}))
	e.cluster.apply(namespacesGVR, namespace("dev", map[string]any{"team": "other"}))
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.cluster.apply(podsGVR, obj("v1", "Pod", "dev", "dev-1", "d1", map[string]any{"status": map[string]any{"restarts": int64(9)}}))
	e.cluster.apply(podsGVR, obj("v1", "Pod", "ghost", "ghost-1", "g1", map[string]any{"status": map[string]any{"restarts": int64(9)}}))
	tr := watchTrigger("crashloop", v1alpha1.TriggerModeActive, "v1", "pods", crashing)
	tr.Spec.Watch.NamespaceSelector = &v1alpha1.NamespaceSelector{MatchLabels: map[string]string{"team": "web"}}
	e.install(tr)
	e.advance(time.Minute)
	if in := e.onlyInstance(); e.sessions.startCount() != 1 || in.Subject.Object.Name != "web-1" || !in.CurrentlyFiring {
		t.Fatalf("only the pod in the selected namespace fires, once its labels are known: %d sessions, %+v", e.sessions.startCount(), in)
	}

	// A spec change that is not the mode reinstalls the trigger: the pods
	// arrive again before the namespaces watch has sent any labels.
	edited := tr.DeepCopy()
	edited.Spec.Controls = &v1alpha1.TriggerControls{Cooldown: "1m"}
	edited.ResourceVersion = "2"
	e.install(edited)
	e.advance(time.Minute)
	if in := e.onlyInstance(); !in.CurrentlyFiring {
		t.Fatalf("a pod judged before its namespace's labels arrived cleared an instance that still holds: %+v", in)
	}
	e.cluster.apply(podsGVR, pod("web-1", "p1", 10))
	e.advance(time.Minute)
	if n := e.sessions.startCount(); n != 1 {
		t.Fatalf("a condition that never stopped holding fired again: %d sessions", n)
	}

	e.stop()
	e.cluster.apply(podsGVR, pod("web-1", "p1", 0))
	e.start()
	e.install(edited)
	e.advance(time.Minute)
	if in := e.onlyInstance(); in.CurrentlyFiring {
		t.Fatalf("a pod in a namespace that does not exist must not hold back the sweep after a takeover: %+v", in)
	}
}

func TestPruneKeepsAnInstanceThatFiresWhileThePassRuns(t *testing.T) {
	e := newEnv(t)
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeShadow, "v1", "pods", crashing))
	pods := map[string]string{"web-1": "p1", "web-2": "p2"}
	for name, uid := range pods {
		e.cluster.apply(podsGVR, pod(name, uid, 9))
	}
	e.tick()
	for name, uid := range pods {
		e.cluster.apply(podsGVR, pod(name, uid, 0))
	}
	e.tick()
	podOf := map[string]string{}
	for _, in := range e.instances() {
		podOf[in.ID] = in.Subject.Object.Name
	}

	var refired string
	var once sync.Once
	e.store.mu.Lock()
	e.store.onDelete = func(id string) {
		once.Do(func() {
			for name, uid := range pods {
				if name != podOf[id] {
					refired = name
					e.cluster.apply(podsGVR, pod(name, uid, 9))
				}
			}
			// The fire lands before the next deletion, wherever that
			// deletion runs.
			ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
			defer cancel()
			_ = e.ev.Settle(ctx)
		})
	}
	e.store.mu.Unlock()

	n, err := e.ev.PruneInstances(context.Background(), e.clock.Now().Add(31*24*time.Hour))
	if err != nil || n != 1 {
		t.Fatalf("pruned %d, %v", n, err)
	}
	in := e.onlyInstance()
	if in.Subject.Object.Name != refired || !in.CurrentlyFiring || in.CountFired != 2 {
		t.Fatalf("the instance of %s fired during the pass and must be kept: %+v", refired, in)
	}
	if row, ok, err := e.ev.Lookup(context.Background(), in.ID); err != nil || !ok || !row.Firing {
		t.Fatalf("the leader still knows it: %+v %v %v", row, ok, err)
	}
}

func TestLookupReadsOneInstanceByID(t *testing.T) {
	e := newEnv(t)
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeShadow, "v1", "pods", crashing))
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.tick()
	in := e.onlyInstance()
	row, ok, err := e.ev.Lookup(context.Background(), in.ID)
	if err != nil || !ok || row.ID != in.ID || row.Trigger != "crashloop" || !row.Firing || row.Namespace != "prod" || row.Mode != v1alpha1.TriggerModeShadow {
		t.Fatalf("row %+v %v %v", row, ok, err)
	}
	doc, ok, err := e.ev.Document(context.Background(), row)
	if err != nil || !ok || string(doc.Signal) != string(in.Signal) {
		t.Fatalf("document %+v %v %v", doc, ok, err)
	}
	if _, ok, err := e.ev.Lookup(context.Background(), "tri_nope"); ok || err != nil {
		t.Fatalf("unknown ID: %v %v", ok, err)
	}
}

// UT21, harness §7.5: recreating a trigger starts new instances, so a
// listing by name shows the live trigger's, and a deleted one's until a
// trigger of that name exists again.
func TestUT21_ListingByNameShowsOnlyTheLiveTriggersInstances(t *testing.T) {
	e := newEnv(t)
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeShadow, "v1", "pods", crashing))
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.tick()
	old := e.onlyInstance()

	e.ev.TriggerDeleted("crashloop", "uid-crashloop")
	e.tick()
	rows, err := e.ev.Rows(context.Background(), triggers.Query{Trigger: "crashloop"})
	if err != nil || len(rows) != 1 || rows[0].ID != old.ID {
		t.Fatalf("after the delete, the deleted trigger's instances: %+v %v", rows, err)
	}

	again := watchTrigger("crashloop", v1alpha1.TriggerModeShadow, "v1", "pods", crashing)
	again.UID = "uid-crashloop-2"
	e.install(again)
	e.tick()
	rows, err = e.ev.Rows(context.Background(), triggers.Query{Trigger: "crashloop"})
	if err != nil || len(rows) != 1 || rows[0].ID == old.ID {
		t.Fatalf("after the recreate, only the new trigger's instance: %+v %v", rows, err)
	}
}

// T8.3: with no SREConfig the kill switch reads Halted, so a fresh install
// fires nothing and writes nothing until an operator enables kaddie.
func TestFreshInstallWithNoSREConfigFiresAndWritesNothing(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	control := fakeclient.NewClientBuilder().WithScheme(scheme).Build()
	e := newEnv(t, withWebhooks, func(c *triggersConfig) {
		c.Gate = killswitch.New(killswitch.Config{Client: control, Now: c.Now})
	})
	e.install(watchTrigger("crashloop", v1alpha1.TriggerModeActive, "v1", "pods", crashing))
	e.install(scheduleTrigger("digest", v1alpha1.TriggerModeActive))
	e.install(webhookTrigger("alertmanager", "am"))
	e.cluster.apply(podsGVR, pod("web-1", "p1", 9))
	e.deliver("am", `{"status":"firing","groupKey":"g1"}`)
	e.advance(5 * time.Minute)
	e.advance(5 * time.Minute)
	if e.sessions.startCount() != 0 || e.store.putCount() != 0 {
		t.Fatalf("no SREConfig: %d sessions, %d instance writes", e.sessions.startCount(), e.store.putCount())
	}

	if err := control.Create(context.Background(), &v1alpha1.SREConfig{
		ObjectMeta: metav1.ObjectMeta{Name: "default"}, Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeEnabled},
	}); err != nil {
		t.Fatal(err)
	}
	e.advance(10 * time.Second)
	if e.sessions.startCount() != 1 {
		t.Fatalf("once kaddie is Enabled the condition that holds fires, got %d sessions", e.sessions.startCount())
	}
}
