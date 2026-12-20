//go:build e2e

package e2e

import (
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	batchv1 "k8s.io/api/batch/v1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

const fakeNodeName = "kaddie-e2e-fake-node"

func inCrashNamespace(resource, name string) trigger.ObjectSubject {
	return trigger.ObjectSubject{Resource: resource, Namespace: crashNamespace, Name: name}
}

// instanceOn finds the trigger's instance in mode keyed on the object.
func (s *triggerStack) instanceOn(t *testing.T, trig string, mode v1.TriggerMode, want trigger.ObjectSubject) *trigger.Instance {
	t.Helper()
	for _, in := range s.instances(t, trig) {
		o := in.Subject.Object
		if in.Mode == mode && o != nil && o.Resource == want.Resource && o.Namespace == want.Namespace && o.Name == want.Name {
			return &in
		}
	}
	return nil
}

// oneSessionOn holds when the trigger has started exactly one session, and
// that session is the Active instance's on the object.
func (s *triggerStack) oneSessionOn(t *testing.T, trig string, want trigger.ObjectSubject) bool {
	t.Helper()
	in := s.instanceOn(t, trig, v1.TriggerModeActive, want)
	ss := s.sessionsOf(t, trig)
	return in != nil && len(ss) == 1 && ss[0].TriggerInstance == in.ID && ss[0].Source == session.SourceTrigger
}

// promoteExample applies the named example as shipped except Active and, when
// shortFor is set, that for, then waits for its one session on want.
func (s *triggerStack) promoteExample(t *testing.T, name, shortFor string, want trigger.ObjectSubject) {
	t.Helper()
	tr := exampleTrigger(t, name)
	tr.Spec.Mode = v1.TriggerModeActive
	if shortFor != "" {
		t.Logf("%s: for shortened from %s to %s", name, tr.Spec.Watch.For, shortFor)
		tr.Spec.Watch.For = shortFor
	}
	apply(t, tr)
	if shortFor != "" {
		stays(t, "no "+name+" session before for has passed", 15*time.Second, func() bool {
			return len(s.sessionsOf(t, name)) == 0
		})
	}
	eventually(t, "an Active "+name+" instance for "+want.Name+" and its session", 3*time.Minute, func() bool {
		return s.oneSessionOn(t, name, want)
	})
	stays(t, "one Active "+name+" instance and one session", 20*time.Second, func() bool {
		active := 0
		for _, in := range s.instances(t, name) {
			if in.Mode == v1.TriggerModeActive {
				active++
			}
		}
		return active == 1 && s.oneSessionOn(t, name, want)
	})
}

// stuckRollout is a Deployment whose pod never becomes ready, so its rollout
// passes its 10 s progress deadline: rollout-stuck watches the Deployment's
// Progressing condition.
func stuckRollout() *appsv1.Deployment {
	labels := map[string]string{"app": "stuck-rollout"}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "stuck-rollout", Namespace: crashNamespace},
		Spec: appsv1.DeploymentSpec{
			ProgressDeadlineSeconds: ptrOf(int32(10)),
			Selector:                &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					TerminationGracePeriodSeconds: new(int64),
					Containers: []corev1.Container{{
						Name: "app", Image: "busybox:1.36", Command: []string{"sleep", "3600"},
						ReadinessProbe: &corev1.Probe{
							ProbeHandler:  corev1.ProbeHandler{Exec: &corev1.ExecAction{Command: []string{"false"}}},
							PeriodSeconds: 1,
						},
					}},
				},
			},
		},
	}
}

// rolloutPastDeadline holds once the Deployment's controller has given up on
// its rollout.
func rolloutPastDeadline(t *testing.T, name string) bool {
	t.Helper()
	dep := &appsv1.Deployment{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: crashNamespace, Name: name}, dep); err != nil {
		t.Fatal(err)
	}
	for _, c := range dep.Status.Conditions {
		if c.Type == appsv1.DeploymentProgressing && c.Status == corev1.ConditionFalse && c.Reason == "ProgressDeadlineExceeded" {
			return true
		}
	}
	return false
}

// failingJob is a Job whose one pod exits 1 and that never retries:
// job-failed watches the Job's Failed condition.
func failingJob() *batchv1.Job {
	return &batchv1.Job{
		ObjectMeta: metav1.ObjectMeta{Name: "failing-job", Namespace: crashNamespace},
		Spec: batchv1.JobSpec{
			BackoffLimit: new(int32),
			Template: corev1.PodTemplateSpec{
				Spec: corev1.PodSpec{
					RestartPolicy:                 corev1.RestartPolicyNever,
					TerminationGracePeriodSeconds: new(int64),
					Containers:                    []corev1.Container{{Name: "app", Image: "busybox:1.36", Command: []string{"sh", "-c", "exit 1"}}},
				},
			},
		},
	}
}

func jobFailed(t *testing.T, name string) bool {
	t.Helper()
	job := &batchv1.Job{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: crashNamespace, Name: name}, job); err != nil {
		t.Fatal(err)
	}
	for _, c := range job.Status.Conditions {
		if c.Type == batchv1.JobFailed && c.Status == corev1.ConditionTrue {
			return true
		}
	}
	return false
}

// plantNotReadyNode registers a Node that no kubelet backs, tainted so
// nothing is scheduled to it, and sets its Ready condition to False. The node
// lifecycle controller may later set it to Unknown; node-not-ready matches
// both.
func plantNotReadyNode(t *testing.T) *corev1.Node {
	t.Helper()
	// A node is created with its status. Capacity lets the DaemonSet pods
	// that tolerate every taint (kindnet) bind to it and stay Pending, rather
	// than be Unschedulable, which failed-scheduling would fire on.
	now := metav1.Now()
	room := corev1.ResourceList{
		corev1.ResourcePods:   resource.MustParse("10"),
		corev1.ResourceCPU:    resource.MustParse("4"),
		corev1.ResourceMemory: resource.MustParse("8Gi"),
	}
	node := &corev1.Node{
		ObjectMeta: metav1.ObjectMeta{Name: fakeNodeName},
		Spec: corev1.NodeSpec{Taints: []corev1.Taint{
			{Key: "kaddie.org/e2e-fake-node", Value: "true", Effect: corev1.TaintEffectNoSchedule},
		}},
		Status: corev1.NodeStatus{
			Capacity: room, Allocatable: room,
			Conditions: []corev1.NodeCondition{{
				Type: corev1.NodeReady, Status: corev1.ConditionFalse, Reason: "KaddieE2E",
				Message: "no kubelet backs this node", LastHeartbeatTime: now, LastTransitionTime: now,
			}},
		},
	}
	if err := admin.Create(ctx, node); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteIfPresent(t, &corev1.Node{ObjectMeta: metav1.ObjectMeta{Name: fakeNodeName}}) })
	return node
}

func nodeNotReady(t *testing.T, name string) bool {
	t.Helper()
	node := &corev1.Node{}
	if err := admin.Get(ctx, client.ObjectKey{Name: name}, node); err != nil {
		t.Fatal(err)
	}
	for _, c := range node.Status.Conditions {
		if c.Type == corev1.NodeReady && c.Status != corev1.ConditionTrue {
			return true
		}
	}
	return false
}
