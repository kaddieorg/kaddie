//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/agent"
	"github.com/kaddieorg/kaddie/pkg/session"
)

const (
	probeImage = "busybox:1.36"
	// The namespaces the chart's default selectors name. The test creates
	// them when the cluster has none and removes only what it created.
	metricsNamespace = "monitoring"
	ingressNamespace = "ingress-nginx"
	strangerNS       = "e2e-np-stranger"

	plantedStoreCredential = "e2e-planted-store-driver-credential-7f3a91"
	plantedToolCredential  = "e2e-planted-tools-source-credential-c20b44"
)

// TestT50_HT2_HT4_HT36_TT3_V1NetworkAndCredentialIsolation proves, on kind,
// the v1 form of T50, HT2, HT4, HT36 and TT3 under owner decision 1 (no egress
// NetworkPolicy for kaddie-agent, kaddie-tools or kaddie-ui):
//
//   - ingress: only the documented sources reach the agent, kaddie-tools and
//     kaddie-ui (kindnet enforces ingress policy);
//   - egress: a network capture of a real agent run against the mock LLM shows
//     the agent connecting only to the LLM endpoint, kaddie-sessions and
//     kaddie-tools (plus cluster DNS), never the kube-apiserver; changing the
//     endpoint in the ConfigMap changes nothing until a helm upgrade rolls the
//     agent out;
//   - credentials: the agent pod holds no tool or store credential;
//   - webhooks: with sessions.webhooks.enabled, the webhook port admits only
//     the ingress namespace (and kaddie-sessions pods, which the chart test
//     covers).
//
// The same agent egress and credential checks with real tool sources are in
// checkSourcesIsolation.
//
// Needs the images of test/infra/e2e-images.sh (skips without them).
func TestT50_HT2_HT4_HT36_TT3_V1NetworkAndCredentialIsolation(t *testing.T) {
	st := installUIStack(t)
	createBrokenWorkload(t)

	t.Run("ingress reaches only the documented sources", func(t *testing.T) { checkIngress(t) })
	t.Run("egress capture and the LLM endpoint", func(t *testing.T) { checkEgress(t, st.agentStack) })
	t.Run("the agent pod holds no tool or store credential", func(t *testing.T) { checkCredentials(t) })
	// Last: it rolls kaddie-sessions with webhooks on.
	t.Run("the webhook port admits only the ingress namespace", func(t *testing.T) { checkWebhookIngress(t) })
}

// --- ingress ---------------------------------------------------------------

type probeSource struct {
	name, namespace string
	labels          map[string]string
	open, closed    []string // "component:port"
}

func checkIngress(t *testing.T) {
	ensureNamespace(t, metricsNamespace)
	ensureNamespace(t, ingressNamespace)
	ensureNamespace(t, strangerNS)

	// Ports 9090 (metrics) and 8443 (API) are listening on kaddie-tools and
	// kaddie-ui, so a refused connection there is the policy, not a closed
	// port. The agent listens on 9090 only: its 8443 is closed whatever the
	// policy says, and its refusals matter only for 9090.
	sources := []probeSource{
		{name: "stranger", namespace: strangerNS,
			closed: []string{"agent:9090", "tools:8443", "tools:9090", "ui:8443", "ui:9090"}},
		{name: "other-labels", namespace: systemNamespace, labels: map[string]string{"app.kubernetes.io/name": "e2e-probe"},
			closed: []string{"agent:9090", "tools:8443", "tools:9090", "ui:8443", "ui:9090"}},
		{name: "scrape", namespace: metricsNamespace,
			open:   []string{"agent:9090", "tools:9090", "ui:9090"},
			closed: []string{"tools:8443", "ui:8443"}},
		{name: "agent-labels", namespace: systemNamespace, labels: map[string]string{"app.kubernetes.io/name": "kaddie-agent"},
			open:   []string{"tools:8443"},
			closed: []string{"agent:9090", "tools:9090", "ui:8443", "ui:9090"}},
		{name: "ui-labels", namespace: systemNamespace, labels: map[string]string{"app.kubernetes.io/name": "kaddie-ui"},
			open:   []string{"tools:8443"},
			closed: []string{"agent:9090", "tools:9090", "ui:8443", "ui:9090"}},
		{name: "ingress", namespace: ingressNamespace,
			open:   []string{"ui:8443"},
			closed: []string{"agent:9090", "tools:8443", "tools:9090", "ui:9090"}},
	}
	probeIngress(t, sources, map[string]string{"agent": podIP(t, "kaddie-agent"), "tools": podIP(t, "kaddie-tools"), "ui": podIP(t, "kaddie-ui")})
}

// checkWebhookIngress turns webhooks on in the running stack and probes
// kaddie-sessions. The ingress namespace reaching the webhook port shows it
// listens, so the other sources' refusals are the policy; the same holds for
// the agent's and kaddie-ui's labels and the API port.
func checkWebhookIngress(t *testing.T) {
	ensureNamespace(t, metricsNamespace)
	ensureNamespace(t, ingressNamespace)
	ensureNamespace(t, strangerNS)
	helm(t, "upgrade", releaseName, chartPath(), "--namespace", releaseNamespace, "--reuse-values",
		"--set", "sessions.webhooks.enabled=true", "--set", "sessions.webhooks.secrets={e2e-np-hook}")
	waitRolledOut(t, sessionsService)

	hook := fmt.Sprintf("sessions:%d", webhooksPort)
	api := fmt.Sprintf("sessions:%d", sessionsAPIPort)
	probeIngress(t, []probeSource{
		{name: "hook-ingress", namespace: ingressNamespace,
			open:   []string{hook},
			closed: []string{api, "sessions:9090"}},
		{name: "hook-stranger", namespace: strangerNS,
			closed: []string{hook, api}},
		{name: "hook-other-labels", namespace: systemNamespace, labels: map[string]string{"app.kubernetes.io/name": "e2e-probe"},
			closed: []string{hook, api}},
		{name: "hook-scrape", namespace: metricsNamespace,
			open:   []string{"sessions:9090"},
			closed: []string{hook, api}},
		{name: "hook-agent-labels", namespace: systemNamespace, labels: map[string]string{"app.kubernetes.io/name": "kaddie-agent"},
			open:   []string{api},
			closed: []string{hook}},
		{name: "hook-ui-labels", namespace: systemNamespace, labels: map[string]string{"app.kubernetes.io/name": "kaddie-ui"},
			open:   []string{api},
			closed: []string{hook}},
	}, map[string]string{"sessions": podIP(t, sessionsService)})
}

// probeIngress runs one pod per source that dials each of its "component:port"
// targets, with ips giving each component's address.
func probeIngress(t *testing.T, sources []probeSource, ips map[string]string) {
	t.Helper()
	resolve := func(target string) string {
		name, port, _ := strings.Cut(target, ":")
		return ips[name] + ":" + port
	}

	pods := make([]*corev1.Pod, len(sources))
	for i, src := range sources {
		var targets []string
		for _, tg := range append(slices.Clone(src.open), src.closed...) {
			targets = append(targets, resolve(tg))
		}
		pods[i] = restrictedPod("e2e-probe-"+src.name, src.namespace, src.labels,
			`for t in "$@"; do if nc -w 3 -z "${t%:*}" "${t#*:}"; then echo "$t open"; else echo "$t closed"; fi; done`, targets...)
		createPod(t, pods[i])
	}
	results := make([]map[string]bool, len(sources))
	for i := range sources {
		results[i] = parseProbe(podOutput(t, pods[i]))
	}
	for i, src := range sources {
		for _, tg := range src.open {
			if !results[i][resolve(tg)] {
				t.Errorf("%s (%s) cannot reach %s, which the policy admits", src.name, src.namespace, tg)
			}
		}
		for _, tg := range src.closed {
			if open, seen := results[i][resolve(tg)]; !seen || open {
				t.Errorf("%s (%s) reached %s (answered %v), which the policy refuses", src.name, src.namespace, tg, seen && open)
			}
		}
	}
}

func parseProbe(out string) map[string]bool {
	res := map[string]bool{}
	for _, l := range strings.Split(out, "\n") {
		if f := strings.Fields(l); len(f) == 2 {
			res[f[0]] = f[1] == "open"
		}
	}
	return res
}

// restrictedPod is a one-shot busybox pod that satisfies the restricted Pod
// Security Standard kaddie-system enforces.
func restrictedPod(name, ns string, labels map[string]string, script string, args ...string) *corev1.Pod {
	return &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: labels},
		Spec: corev1.PodSpec{
			RestartPolicy:                 corev1.RestartPolicyNever,
			AutomountServiceAccountToken:  ptrOf(false),
			TerminationGracePeriodSeconds: ptrOf(int64(0)),
			SecurityContext: &corev1.PodSecurityContext{
				RunAsNonRoot: ptrOf(true), RunAsUser: ptrOf(int64(65534)),
				SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault},
			},
			Containers: []corev1.Container{{
				Name: "probe", Image: probeImage, ImagePullPolicy: corev1.PullNever,
				Command: append([]string{"sh", "-c", script, "probe"}, args...),
				SecurityContext: &corev1.SecurityContext{
					AllowPrivilegeEscalation: ptrOf(false), ReadOnlyRootFilesystem: ptrOf(true),
					Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}},
				},
			}},
		},
	}
}

func createPod(t *testing.T, pod *corev1.Pod) {
	t.Helper()
	deleteIfPresent(t, pod)
	err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		err := admin.Create(ctx, pod.DeepCopy())
		return err == nil, nil
	})
	if err != nil {
		t.Fatalf("creating pod %s/%s: %v", pod.Namespace, pod.Name, err)
	}
	t.Cleanup(func() { deleteIfPresent(t, pod) })
}

// podOutput waits for a one-shot pod to finish and returns its log.
func podOutput(t *testing.T, pod *corev1.Pod) string {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		p := &corev1.Pod{}
		if err := admin.Get(ctx, client.ObjectKeyFromObject(pod), p); err != nil {
			return false, nil
		}
		return p.Status.Phase == corev1.PodSucceeded || p.Status.Phase == corev1.PodFailed, nil
	})
	if err != nil {
		desc, _ := kubectlE("-n", pod.Namespace, "describe", "pod", pod.Name)
		t.Fatalf("probe pod %s/%s did not finish: %v\n%s", pod.Namespace, pod.Name, err, tail(desc, 30))
	}
	raw, err := clientset.CoreV1().Pods(pod.Namespace).GetLogs(pod.Name, &corev1.PodLogOptions{}).DoRaw(ctx)
	if err != nil {
		t.Fatalf("logs of %s/%s: %v", pod.Namespace, pod.Name, err)
	}
	return string(raw)
}

// ensureNamespace creates the namespace unless it exists, and deletes only
// one it created.
func ensureNamespace(t *testing.T, name string) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	// One an earlier test deleted may still be terminating, and refuses new
	// objects until it is gone.
	waitFor(t, 3*time.Minute, "namespace "+name+" to finish terminating", func() bool {
		cur := &corev1.Namespace{}
		err := admin.Get(ctx, client.ObjectKey{Name: name}, cur)
		return apierrors.IsNotFound(err) || err == nil && cur.DeletionTimestamp == nil
	})
	err := admin.Create(ctx, ns)
	if apierrors.IsAlreadyExists(err) {
		return
	}
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteIfPresent(t, ns) })
}

// runningPod returns the one live pod of a component.
func runningPod(t *testing.T, app string) corev1.Pod {
	t.Helper()
	var found corev1.Pod
	err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		var pods corev1.PodList
		if err := admin.List(ctx, &pods, client.InNamespace(systemNamespace), client.MatchingLabels{"app.kubernetes.io/name": app}); err != nil {
			return false, nil
		}
		var live []corev1.Pod
		for _, p := range pods.Items {
			if p.DeletionTimestamp == nil && p.Status.Phase == corev1.PodRunning && p.Status.PodIP != "" {
				live = append(live, p)
			}
		}
		if len(live) != 1 {
			return false, nil
		}
		found = live[0]
		return true, nil
	})
	if err != nil {
		t.Fatalf("no single running %s pod: %v", app, err)
	}
	return found
}

func podIP(t *testing.T, app string) string { return runningPod(t, app).Status.PodIP }

func clusterIP(t *testing.T, ns, name string) string {
	t.Helper()
	svc := &corev1.Service{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, svc); err != nil {
		t.Fatal(err)
	}
	return svc.Spec.ClusterIP
}

// --- egress ----------------------------------------------------------------

// flow is one outbound connection as the node's connection tracker saw it,
// before any Service address translation.
type flow struct{ proto, dst, port string }

func (f flow) String() string { return f.proto + "://" + f.dst + ":" + f.port }

// egressWatch records every connection a pod originates, from the node's
// connection tracking table. Why this is reliable: the kind node is a single
// machine and every pod's traffic leaves its network namespace through a veth
// pair into the node's own network namespace, where netfilter's connection
// tracker records the connection with the pod as the original source and the
// address the pod dialed (a Service's ClusterIP, not the endpoint behind it)
// as the original destination. An entry outlives its connection (TIME_WAIT
// 120 s, UDP 30 s) and the table is read at least every 2 s, so a connection
// cannot start and finish between two reads. The positive controls in
// checkEgress show the watch sees the agent's allowed connections and a
// connection to the kube-apiserver made from another pod.
type egressWatch struct {
	stopped chan struct{}
	done    sync.WaitGroup
	mu      sync.Mutex
	seen    map[flow]bool
}

func watchEgress(t *testing.T, srcIP string) *egressWatch {
	t.Helper()
	return watchEgressEvery(t, srcIP, 300*time.Millisecond)
}

func watchEgressEvery(t *testing.T, srcIP string, interval time.Duration) *egressWatch {
	t.Helper()
	w := &egressWatch{stopped: make(chan struct{}), seen: map[flow]bool{}}
	w.record(t, srcIP)
	w.done.Add(1)
	go func() {
		defer w.done.Done()
		for {
			select {
			case <-w.stopped:
				return
			case <-time.After(interval):
				w.record(nil, srcIP)
			}
		}
	}()
	return w
}

func (w *egressWatch) record(t *testing.T, srcIP string) {
	out, err := runCmd("docker", "exec", cluster+"-control-plane", "cat", "/proc/net/nf_conntrack")
	if err != nil {
		if t != nil {
			t.Fatalf("reading the connection table: %v", err)
		}
		return
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	for _, line := range strings.Split(out, "\n") {
		fields := strings.Fields(line)
		if len(fields) < 3 {
			continue
		}
		var src, dst, dport string
		for _, f := range fields[3:] {
			k, v, ok := strings.Cut(f, "=")
			switch {
			case !ok:
			case k == "src" && src == "":
				src = v
			case k == "dst" && dst == "":
				dst = v
			case k == "dport" && dport == "":
				dport = v
			}
		}
		if src == srcIP && dport != "" {
			w.seen[flow{fields[2], dst, dport}] = true
		}
	}
}

func (w *egressWatch) stop(t *testing.T, srcIP string) map[flow]bool {
	t.Helper()
	time.Sleep(time.Second)
	close(w.stopped)
	w.done.Wait()
	w.record(t, srcIP)
	return w.seen
}

func checkEgress(t *testing.T, st *agentStack) {
	apiIP := clusterIP(t, "default", "kubernetes")
	llmIP, altIP := clusterIP(t, systemNamespace, mockService), clusterIP(t, systemNamespace, mockAltService)

	// A run that reads through kaddie-tools, stores through kaddie-sessions and
	// calls the LLM, with the connections of the agent pod captured.
	run := func(t *testing.T, id string) map[flow]bool {
		t.Helper()
		pod := runningPod(t, agentDeployment)
		w := watchEgress(t, pod.Status.PodIP)
		st.mock.push(t,
			callStep("Reading the deployment.", use("toolu_np_"+id, "get_resource", map[string]any{"kind": "Deployment", "group": "apps", "namespace": ck5Namespace, "name": ck5Workload})),
			textStep("Done."),
		)
		sessionID, _ := st.startSession(t, "What is wrong with "+ck5Workload+"? ("+id+")")
		v := st.waitRunEnded(t, sessionID, 4*time.Minute)
		if last := v.Summary.LastRun; last.Outcome != session.OutcomeCompleted || last.Reason != agent.ReasonDone {
			t.Fatalf("the run ended %s/%s (%q), want Completed/%s", last.Outcome, last.Reason, last.Summary, agent.ReasonDone)
		}
		if len(st.mock.state(t).Requests) == 0 {
			t.Fatal("the mock LLM received no request")
		}
		return w.stop(t, pod.Status.PodIP)
	}

	t.Run("capture control sees a kube-apiserver connection", func(t *testing.T) {
		ctl := restrictedPod("e2e-probe-capture-control", systemNamespace, map[string]string{"app.kubernetes.io/name": "e2e-probe"}, "sleep 600")
		createPod(t, ctl)
		err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
			p := &corev1.Pod{}
			if err := admin.Get(ctx, client.ObjectKeyFromObject(ctl), p); err != nil {
				return false, nil
			}
			ctl.Status = p.Status
			return p.Status.Phase == corev1.PodRunning && p.Status.PodIP != "", nil
		})
		if err != nil {
			t.Fatal(err)
		}
		w := watchEgress(t, ctl.Status.PodIP)
		if _, err := kubectlE("-n", systemNamespace, "exec", ctl.Name, "--", "nc", "-w", "3", "-z", apiIP, "443"); err != nil {
			t.Fatal(err)
		}
		if seen := w.stop(t, ctl.Status.PodIP); !seen[flow{"tcp", apiIP, "443"}] {
			t.Fatalf("the capture missed a connection to the kube-apiserver; saw %v", keys(seen))
		}
	})

	t.Run("HT2 a run connects to the LLM, kaddie-sessions and kaddie-tools only", func(t *testing.T) {
		agentOnlyTalksTo(t, run(t, "baseline"), llmIP)
	})

	t.Run("HT36 a ConfigMap edit without a rollout changes nothing", func(t *testing.T) {
		cm := &corev1.ConfigMap{}
		if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: agentDeployment}, cm); err != nil {
			t.Fatal(err)
		}
		before := cm.Data["config.yaml"]
		if !strings.Contains(before, "https://"+mockDNS+":") {
			t.Fatalf("the ConfigMap does not name %s:\n%s", mockDNS, before)
		}
		cm.Data["config.yaml"] = strings.Replace(before, "https://"+mockDNS+":", "https://"+mockAltDNS+":", 1)
		if err := admin.Update(ctx, cm); err != nil {
			t.Fatal(err)
		}
		pod := runningPod(t, agentDeployment)
		// The kubelet refreshes the mounted file within a minute or two; until
		// it has, the test would prove nothing.
		waitFor(t, 4*time.Minute, "the kubelet to write the edited ConfigMap into the agent pod", func() bool {
			return strings.Contains(nodeExec(t, "cat", "/proc/"+agentPID(t)+"/root/etc/kaddie-agent/config.yaml"), mockAltDNS)
		})
		if got := runningPod(t, agentDeployment).Name; got != pod.Name {
			t.Fatalf("the agent pod was replaced (%s -> %s): the edit must not roll it out", pod.Name, got)
		}
		seen := run(t, "edited")
		agentOnlyTalksTo(t, seen, llmIP)
		if hasDst(seen, altIP) {
			t.Errorf("the agent connected to the edited endpoint %s without a rollout", mockAltDNS)
		}
	})

	t.Run("HT36 a helm upgrade rolls the agent onto the new endpoint", func(t *testing.T) {
		helm(t, "upgrade", releaseName, chartPath(), "--namespace", releaseNamespace, "--reuse-values",
			"--set", fmt.Sprintf("agent.llm.endpoint=https://%s:%d", mockAltDNS, mockAPIPort))
		waitRolledOut(t, agentDeployment)
		seen := run(t, "upgraded")
		agentOnlyTalksTo(t, seen, altIP)
		if hasDst(seen, llmIP) {
			t.Errorf("the rolled-out agent still connected to the old endpoint %s", mockDNS)
		}
	})
}

// agentOnlyTalksTo fails on any destination of the agent pod other than
// cluster DNS and port 8443 of the LLM endpoint (llm), kaddie-sessions and
// kaddie-tools, and on one of those three missing: the missing ones show the
// capture sees the agent at all.
func agentOnlyTalksTo(t *testing.T, seen map[flow]bool, llm string) {
	t.Helper()
	dnsIP := clusterIP(t, "kube-system", "kube-dns")
	want := map[string]string{
		clusterIP(t, systemNamespace, sessionsService): "kaddie-sessions",
		clusterIP(t, systemNamespace, toolsService):    "kaddie-tools",
		llm: "the LLM endpoint",
	}
	got := map[string]bool{}
	for f := range seen {
		switch {
		case f.dst == dnsIP && f.port == "53":
		case want[f.dst] != "" && f.proto == "tcp" && f.port == "8443":
			got[f.dst] = true
		default:
			t.Errorf("the agent connected to %s (the kube-apiserver is %s:443)", f, clusterIP(t, "default", "kubernetes"))
		}
	}
	for ip, name := range want {
		if !got[ip] {
			t.Errorf("the capture never saw the agent connect to %s (%s); saw %v", name, ip, keys(seen))
		}
	}
}

func keys(seen map[flow]bool) []string {
	var out []string
	for f := range seen {
		out = append(out, f.String())
	}
	slices.Sort(out)
	return out
}

func hasDst(seen map[flow]bool, ip string) bool {
	for f := range seen {
		if f.dst == ip {
			return true
		}
	}
	return false
}

func waitFor(t *testing.T, timeout time.Duration, what string, ok func() bool) {
	t.Helper()
	if err := wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(context.Context) (bool, error) { return ok(), nil }); err != nil {
		t.Fatalf("timed out waiting for %s", what)
	}
}

// --- credentials -----------------------------------------------------------

// nodeExec runs a command in the kind node, as root, to look at a pod from
// outside it: the agent image has no shell.
func nodeExec(t *testing.T, args ...string) string {
	t.Helper()
	out, err := runCmd("docker", append([]string{"exec", cluster + "-control-plane"}, args...)...)
	if err != nil {
		t.Fatalf("%v: %v\n%s", args, err, out)
	}
	return out
}

func agentPID(t *testing.T) string {
	t.Helper()
	id := strings.TrimSpace(nodeExec(t, "crictl", "ps", "--name", "^"+agentDeployment+"$", "--state", "running", "-q"))
	if id == "" || strings.Contains(id, "\n") {
		t.Fatalf("crictl found containers %q, want exactly one", id)
	}
	return strings.TrimSpace(nodeExec(t, "crictl", "inspect", "-o", "go-template", "--template", "{{.info.pid}}", id))
}

func checkCredentials(t *testing.T) {
	for _, s := range []*corev1.Secret{
		{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-sessions-store", Namespace: systemNamespace}, StringData: map[string]string{"credentials": plantedStoreCredential}},
		{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-tools-e2e-source", Namespace: systemNamespace}, StringData: map[string]string{"token": plantedToolCredential}},
	} {
		upsertSecret(t, s)
		t.Cleanup(func() { deleteIfPresent(t, s) })
	}
	redaction := &corev1.Secret{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: "kaddie-redaction-key"}, redaction); err != nil {
		t.Fatal(err)
	}
	checkAgentHoldsNone(t, []string{plantedStoreCredential, plantedToolCredential, string(redaction.Data["hmacKey"])})
}

// checkAgentHoldsNone fails if the agent pod mounts or takes env from
// anything but its config, its LLM key, the CA and projected tokens, or if
// its spec, environment or readable files hold one of markers.
func checkAgentHoldsNone(t *testing.T, markers []string) {
	t.Helper()
	pod := runningPod(t, agentDeployment)
	allowedSecrets := []string{"kaddie-agent-llm", "kaddie-ca"}
	for _, v := range pod.Spec.Volumes {
		switch {
		case v.Secret != nil:
			if !slices.Contains(allowedSecrets, v.Secret.SecretName) {
				t.Errorf("volume %s mounts Secret %s", v.Name, v.Secret.SecretName)
			}
		case v.Projected != nil:
			for _, src := range v.Projected.Sources {
				if src.ServiceAccountToken == nil {
					t.Errorf("projected volume %s has a source that is not a ServiceAccount token: %+v", v.Name, src)
				}
			}
		case v.ConfigMap != nil && v.ConfigMap.Name == agentDeployment:
		default:
			t.Errorf("volume %s is neither the config, the LLM Secret, the CA nor a projected token", v.Name)
		}
	}
	for _, c := range pod.Spec.Containers {
		if len(c.EnvFrom) != 0 {
			t.Errorf("container %s has envFrom %+v", c.Name, c.EnvFrom)
		}
		for _, e := range c.Env {
			if e.ValueFrom != nil {
				t.Errorf("container %s env %s comes from %+v", c.Name, e.Name, e.ValueFrom)
			}
		}
	}

	spec, err := json.Marshal(pod)
	if err != nil {
		t.Fatal(err)
	}
	for i, m := range markers {
		if strings.Contains(string(spec), m) {
			t.Errorf("the agent's pod object holds credential %d", i)
		}
	}

	// The same from inside: the agent process's environment and everything it
	// can read, including the mounted volumes. The LLM key is the positive
	// control: the scan must find it.
	pid := agentPID(t)
	env := nodeExec(t, "cat", "/proc/"+pid+"/environ")
	scan := scanContainer(t, pid, "-l", append([]string{"sk-ant-e2e-mock-key"}, markers...))
	if !strings.Contains(scan, "apiKey") {
		t.Fatalf("the filesystem scan did not find the LLM key it must find; got %q", scan)
	}
	for i, m := range markers {
		if strings.Contains(env, m) {
			t.Errorf("the agent's environment holds credential %d", i)
		}
	}
	for _, line := range strings.Split(strings.TrimSpace(scan), "\n") {
		if line != "" && !strings.HasSuffix(line, "/apiKey") {
			t.Errorf("a credential is readable by the agent: %s", line)
		}
	}
}

// scanContainer greps every file a container's process can see for the fixed
// strings, from the node. mode is grep's output flag: -l for the files that
// hold one, -o for the strings found.
func scanContainer(t *testing.T, pid, mode string, strs []string) string {
	t.Helper()
	// -h keeps file names out of -o's output; -l prints them regardless.
	args := []string{"sh", "-c", `grep "$@"; true`, "grep", "-rhsF", mode}
	for _, s := range strs {
		args = append(args, "-e", s)
	}
	return nodeExec(t, append(args, "/proc/"+pid+"/root", "--exclude-dir=proc", "--exclude-dir=sys", "--exclude-dir=dev")...)
}
