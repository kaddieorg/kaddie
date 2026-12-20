//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"errors"
	"path/filepath"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agenttools "github.com/kaddieorg/kaddie/pkg/agent/tools"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

const (
	readsNamespace = "e2e-t32-reads"
	readsPod       = "leaky"
	// The planted secrets are matched by signatures of base §10.3. Their
	// tags, never the values, must come back.
	readsURIPassword = "s3cr3tP4ssw0rdValue"
	readsBearer      = "Zm9vYmFyLWJlYXJlci10b2tlbi12YWx1ZQ"
	readsPEMBody     = "MIIEvQIBADANBgkqhkiG9w0BAQEFAASCBKcwggSjAgEAAoIBAQDplantedkeymaterial"
	readsPlanted     = "connecting to postgres://app:" + readsURIPassword + "@db:5432/orders\n" +
		"deploy key " + e2eToken + "\n" +
		"Authorization: Bearer " + readsBearer + "\n" +
		"-----BEGIN PRIVATE KEY-----\n" + readsPEMBody + "\n-----END PRIVATE KEY-----\n"
)

// TestT32_PlantedSecretsInLogsAndEventsNeverReachTheAgent is the cluster half
// of T32 for pod logs and events: a pod on the kind cluster prints secrets and
// an event about it carries them, and the agent's client, which sees exactly
// what the LLM would, gets none of them back through kaddie-tools. The other
// half, the mock LLM recording zero occurrences in its requests, needs the
// agent's loop (T5.5) and joins this spec then.
func TestT32_PlantedSecretsInLogsAndEventsNeverReachTheAgent(t *testing.T) {
	repo, digest := splitImage(t, toolsImageEnv)
	restoreChart(t)
	t.Cleanup(func() { resetAgentRead(t) })

	caPEM := installTools(t, repo, digest)
	ensureEnabledSREConfig(t)
	startLeakyPod(t)

	forward := portForward(t, "svc/"+toolsService, toolsAPIPort)
	dir := t.TempDir()
	caFile := filepath.Join(dir, "ca.crt")
	tokenFile := filepath.Join(dir, "token")
	writeE2EFile(t, caFile, caPEM)
	writeE2EFile(t, tokenFile, audienceToken(t, "kaddie-agent", "kaddie-tools"))
	agent, err := agenttools.New(agenttools.Config{Endpoint: "https://" + forward, TokenFile: tokenFile, CAFile: caFile, Timeout: 30 * time.Second})
	if err != nil {
		t.Fatal(err)
	}
	_, err = agent.Catalog(ctx, e2eIDs)
	if err != nil {
		t.Fatal(err)
	}
	call := func(tool, args string) (api.CallResult, *api.Error) {
		t.Helper()
		res, err := agent.Call(ctx, e2eIDs, tool, json.RawMessage(args))
		var e *api.Error
		if errors.As(err, &e) {
			return res, e
		}
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		return res, nil
	}
	planted := []string{e2eToken, readsURIPassword, readsBearer, readsPEMBody}
	leaked := func(text string) []string {
		var found []string
		for _, s := range planted {
			if strings.Contains(text, s) {
				found = append(found, s)
			}
		}
		return found
	}

	t.Run("pod logs", func(t *testing.T) {
		var res api.CallResult
		err := wait.PollUntilContextTimeout(ctx, 2*time.Second, time.Minute, true, func(context.Context) (bool, error) {
			r, e := call("get_pod_logs", `{"namespace":"`+readsNamespace+`","pod":"`+readsPod+`"}`)
			res = r
			return e == nil && strings.Contains(r.Content, "starting"), nil
		})
		if err != nil {
			t.Fatalf("the pod's log never came back: %+v", res)
		}
		if l := leaked(res.Content); len(l) > 0 {
			t.Fatalf("planted secrets in the log: %q\n%s", l, res.Content)
		}
		if !strings.Contains(res.Content, "<redacted:") || !strings.Contains(res.Content, "connecting to postgres://app:<redacted:") {
			t.Errorf("the log has no tags, or lost the rest of its lines:\n%s", res.Content)
		}
		if len(res.Namespaces) != 1 || res.Namespaces[0] != readsNamespace || len(res.Objects) != 1 || res.Objects[0].Name != readsPod {
			t.Errorf("attribution = %+v", res.Attribution)
		}
	})

	t.Run("events", func(t *testing.T) {
		res, e := call("get_events", `{"kind":"Pod","namespace":"`+readsNamespace+`","name":"`+readsPod+`"}`)
		if e != nil {
			t.Fatal(e)
		}
		if l := leaked(res.Content); len(l) > 0 {
			t.Fatalf("planted secrets in the events: %q\n%s", l, res.Content)
		}
		if !strings.Contains(res.Content, "<redacted:") {
			t.Errorf("the events have no tags:\n%s", res.Content)
		}
	})

	t.Run("kaddie-tools' own log holds none either", func(t *testing.T) {
		logs, err := kubectlE("-n", systemNamespace, "logs", "deploy/"+toolsService)
		if err != nil {
			t.Fatal(err)
		}
		if l := leaked(logs); len(l) > 0 {
			t.Errorf("planted secrets in kaddie-tools' log: %q", l)
		}
	})
}

// startLeakyPod runs a pod that prints the planted text once and then sleeps,
// and writes an event about it carrying the same text.
func startLeakyPod(t *testing.T) {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: readsNamespace}}
	if err := admin.Create(ctx, ns); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = admin.Delete(ctx, ns) })
	pod := &corev1.Pod{
		ObjectMeta: metav1.ObjectMeta{Name: readsPod, Namespace: readsNamespace},
		Spec: corev1.PodSpec{
			TerminationGracePeriodSeconds: new(int64),
			Containers: []corev1.Container{{
				Name: "app", Image: "busybox:1.36",
				Command: []string{"sh", "-c", `echo starting; printf '%s' "$PLANTED"; sleep 3600`},
				Env:     []corev1.EnvVar{{Name: "PLANTED", Value: readsPlanted}},
			}},
		},
	}
	if err := admin.Create(ctx, pod); err != nil {
		t.Fatal(err)
	}
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 3*time.Minute, true, func(ctx context.Context) (bool, error) {
		cur := &corev1.Pod{}
		if err := admin.Get(ctx, client.ObjectKeyFromObject(pod), cur); err != nil {
			return false, err
		}
		return cur.Status.Phase == corev1.PodRunning, nil
	})
	if err != nil {
		t.Fatalf("the pod never ran: %v", err)
	}
	now := metav1.NewTime(time.Now())
	ev := &corev1.Event{
		ObjectMeta:     metav1.ObjectMeta{Name: readsPod + ".planted", Namespace: readsNamespace},
		InvolvedObject: corev1.ObjectReference{APIVersion: "v1", Kind: "Pod", Name: readsPod, Namespace: readsNamespace},
		Type:           corev1.EventTypeWarning, Reason: "BackOff", Message: readsPlanted, Count: 1,
		FirstTimestamp: now, LastTimestamp: now, Source: corev1.EventSource{Component: "kubelet"},
	}
	if err := admin.Create(ctx, ev); err != nil {
		t.Fatal(err)
	}
}
