//go:build e2e

package e2e

import (
	"crypto/tls"
	"net/http"
	"os"
	"slices"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/trigger"
	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

const crashNamespace = "e2e-trig-crash"

// exampleTrigger loads one of the operator-applied examples in docs/triggers.
func exampleTrigger(t *testing.T, name string) *v1.SRETrigger {
	t.Helper()
	raw, err := os.ReadFile(testutil.Path("docs", "triggers", name+".yaml"))
	if err != nil {
		t.Fatal(err)
	}
	tr := &v1.SRETrigger{}
	if err := yaml.UnmarshalStrict(raw, tr); err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	return tr
}

// TestHT16_HT18_ExampleTriggersAndTheChartsProposalOutcome installs the
// chart with its defaults and checks what an operator gets: the one trigger
// kaddie-sessions installs at startup, then the ten examples in docs/triggers applied in
// Shadow, then crashloop and failed-scheduling promoted to Active on a planted
// condition. It does not run the whole of HT16: rollout-stuck, node-not-ready
// and job-failed are not planted here, the evaluator's cooldown, 200-pod and
// restart behavior is TestHT16_* in pkg/sessions/triggers, and the matching of
// each example's `when` is TestHT16_* in pkg/trigger.
func TestHT16_HT18_ExampleTriggersAndTheChartsProposalOutcome(t *testing.T) {
	sessionsRepo, sessionsDigest := splitImage(t, sessionsImageEnv)
	storeRepo, storeDigest := splitImage(t, storeFSImageEnv)
	restoreChart(t)
	pool := installSessions(t,
		"--set", "sessions.imagePullPolicy=Never",
		"--set", "sessions.image.repository="+sessionsRepo,
		"--set", "sessions.image.digest="+sessionsDigest,
		"--set", "sessions.store.filesystem.image.repository="+storeRepo,
		"--set", "sessions.store.filesystem.image.digest="+storeDigest,
	)
	ensureEnabledSREConfig(t)
	grantOperatorVisibility(t)
	s := &triggerStack{
		since: time.Now().Add(-time.Minute),
		api:   portForward(t, "svc/"+sessionsService, sessionsAPIPort),
		http:  &http.Client{Timeout: 45 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: sessionsDNS}}},
	}

	t.Run("HT18 kaddie-sessions creates proposal-outcome Active, labelled as its own, and it is Valid", func(t *testing.T) {
		// The chart renders no SRETrigger: the leader creates this one.
		tr := &v1.SRETrigger{}
		eventually(t, "kaddie-sessions to create proposal-outcome", 2*time.Minute, func() bool {
			return admin.Get(ctx, client.ObjectKey{Name: "proposal-outcome"}, tr) == nil
		})
		if tr.Spec.Mode != v1.TriggerModeActive || tr.Spec.Session.Resume != "ProposalSession" ||
			tr.Labels["app.kubernetes.io/managed-by"] != "kaddie-sessions" {
			t.Errorf("proposal-outcome: mode %q, resume %q, labels %v", tr.Spec.Mode, tr.Spec.Session.Resume, tr.Labels)
		}
		eventually(t, "proposal-outcome to be Valid", 2*time.Minute, func() bool {
			st, _ := validCondition(t, "proposal-outcome")
			return st == "True"
		})
	})

	examples := []string{
		"rollout-stuck", "node-not-ready", "crashloop", "daily-digest", "alertmanager",
		"failed-scheduling", "job-failed", "cert-manager", "argocd", "flux",
	}
	for _, name := range examples {
		tr := exampleTrigger(t, name)
		t.Cleanup(func() { deleteIfPresent(t, tr) })
		if err := admin.Create(ctx, tr); err != nil && !apierrors.IsAlreadyExists(err) {
			t.Fatalf("applying docs/triggers/%s.yaml: %v", name, err)
		}
	}

	t.Run("HT16 each example reads what the shipped role allows and is Valid, the rest say why not", func(t *testing.T) {
		// The kaddie-agent-read role has deployments, nodes, pods, events and
		// jobs. Certificates are served (the chart needs cert-manager) but not in
		// the role; Argo CD and Flux are not installed in the kind cluster.
		// Webhooks are off by default.
		want := map[string][]string{
			"rollout-stuck":     {"True"},
			"node-not-ready":    {"True"},
			"crashloop":         {"True"},
			"daily-digest":      {"True"},
			"failed-scheduling": {"True"},
			"job-failed":        {"True"},
			"alertmanager":      {"False", "WebhooksDisabled", "SecretNotMounted"},
			"cert-manager":      {"False", "Unreadable"},
			"argocd":            {"False", "Unreadable"},
			"flux":              {"False", "Unreadable"},
		}
		for name, w := range want {
			eventually(t, name+" to be "+w[0], 3*time.Minute, func() bool {
				st, reason := validCondition(t, name)
				return st == w[0] && (len(w) == 1 || slices.Contains(w[1:], reason))
			})
		}
	})

	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: crashNamespace}}
	if err := admin.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteIfPresent(t, ns) })
	replicas := int32(2)
	labels := map[string]string{"app": "crasher"}
	dep := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "crasher", Namespace: crashNamespace},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: labels},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: labels},
				Spec: corev1.PodSpec{
					TerminationGracePeriodSeconds: new(int64),
					Containers: []corev1.Container{{
						Name: "app", Image: "busybox:1.36", Command: []string{"sh", "-c", "exit 1"},
					}},
				},
			},
		},
	}
	if err := admin.Create(ctx, dep); err != nil {
		t.Fatal(err)
	}
	// A Deployment whose pod no node can take: failed-scheduling watches the
	// pod's PodScheduled condition.
	stuck := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: "unschedulable", Namespace: crashNamespace},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app": "unschedulable"}},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app": "unschedulable"}},
				Spec: corev1.PodSpec{
					NodeSelector:                  map[string]string{"kaddie.org/e2e-no-such-node": "true"},
					TerminationGracePeriodSeconds: new(int64),
					Containers:                    []corev1.Container{{Name: "app", Image: "busybox:1.36", Command: []string{"sleep", "3600"}}},
				},
			},
		},
	}
	if err := admin.Create(ctx, stuck); err != nil {
		t.Fatal(err)
	}

	// onDeployment finds the trigger's instance in mode keyed on the named
	// Deployment.
	onDeployment := func(t *testing.T, trig string, mode v1.TriggerMode, name string) *trigger.Instance {
		t.Helper()
		for _, in := range s.instances(t, trig) {
			o := in.Subject.Object
			if in.Mode == mode && o != nil && o.Resource == "deployments" && o.Namespace == crashNamespace && o.Name == name {
				return &in
			}
		}
		return nil
	}
	// oneSession holds when the trigger has started exactly one session, and
	// that session is the Active instance's.
	oneSession := func(t *testing.T, trig, name string) bool {
		t.Helper()
		in := onDeployment(t, trig, v1.TriggerModeActive, name)
		ss := s.sessionsOf(t, trig)
		return in != nil && len(ss) == 1 && ss[0].TriggerInstance == in.ID && ss[0].Source == session.SourceTrigger
	}

	t.Run("HT16 failed-scheduling, with its for shortened to 30s and promoted to Active, starts one session for the Deployment after for", func(t *testing.T) {
		// The shipped for is 10 minutes. This applies the example as shipped
		// except for 30s and Active, so the run takes a minute, not ten.
		tr := exampleTrigger(t, "failed-scheduling")
		tr.Spec.Watch.For = "30s"
		tr.Spec.Mode = v1.TriggerModeActive
		apply(t, tr)
		stays(t, "no failed-scheduling session before for has passed", 15*time.Second, func() bool {
			return len(s.sessionsOf(t, "failed-scheduling")) == 0
		})
		eventually(t, "an Active failed-scheduling instance for the Deployment and its session", 3*time.Minute, func() bool {
			return oneSession(t, "failed-scheduling", "unschedulable")
		})
		stays(t, "one Active failed-scheduling instance and one session", 20*time.Second, func() bool {
			active := 0
			for _, in := range s.instances(t, "failed-scheduling") {
				if in.Mode == v1.TriggerModeActive {
					active++
				}
			}
			return active == 1 && oneSession(t, "failed-scheduling", "unschedulable")
		})
	})

	t.Run("HT16 a crashlooping Deployment makes one Shadow crashloop instance and starts no session", func(t *testing.T) {
		// The kubelet backs off 10 s, 20 s, 40 s and on: five restarts take
		// about five and a half minutes.
		const restarts = 5
		eventually(t, "both pods to be in CrashLoopBackOff after 5 restarts", 12*time.Minute, func() bool {
			var pods corev1.PodList
			if err := admin.List(ctx, &pods, client.InNamespace(crashNamespace), client.MatchingLabels(labels)); err != nil {
				return false
			}
			looping := 0
			for _, p := range pods.Items {
				for _, cs := range p.Status.ContainerStatuses {
					if cs.RestartCount >= restarts && cs.State.Waiting != nil && cs.State.Waiting.Reason == "CrashLoopBackOff" {
						looping++
					}
				}
			}
			return looping == int(replicas)
		})
		eventually(t, "the crashloop Shadow instance to fire", 2*time.Minute, func() bool {
			in := s.instances(t, "crashloop")
			return len(in) >= 1 && in[0].CurrentlyFiring
		})

		// Two pods of one Deployment: one instance, keyed on the Deployment.
		stays(t, "one crashloop instance for the Deployment and no session", 30*time.Second, func() bool {
			in := s.instances(t, "crashloop")
			return len(in) == 1 && onDeployment(t, "crashloop", v1.TriggerModeShadow, "crasher") != nil &&
				len(s.sessionsOf(t, "crashloop")) == 0
		})
	})

	t.Run("HT16 crashloop promoted to Active starts one session for the crashlooping Deployment", func(t *testing.T) {
		tr := exampleTrigger(t, "crashloop")
		tr.Spec.Mode = v1.TriggerModeActive
		apply(t, tr)
		eventually(t, "an Active crashloop instance for the Deployment and its session", 3*time.Minute, func() bool {
			return oneSession(t, "crashloop", "crasher")
		})
		// The pods keep restarting; the 1 h cooldown holds any re-fire back.
		stays(t, "one Active crashloop instance and one session", 30*time.Second, func() bool {
			active := 0
			for _, in := range s.instances(t, "crashloop") {
				if in.Mode == v1.TriggerModeActive {
					active++
				}
			}
			return active == 1 && oneSession(t, "crashloop", "crasher")
		})
	})
}
