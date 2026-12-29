//go:build e2e

package e2e

import (
	"bufio"
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

const (
	sessionsImageEnv = "KADDIE_SESSIONS_IMAGE"
	storeFSImageEnv  = "KADDIE_STORE_FS_IMAGE"
	sessionsService  = "kaddie-sessions"
	sessionsAPIPort  = 8443
	sessionsDNS      = "kaddie-sessions.kaddie-system.svc"
)

func TestSessions_agent_api(t *testing.T) {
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

	api := portForward(t, "svc/"+sessionsService, sessionsAPIPort)
	probes := portForward(t, "deploy/"+sessionsService, 9090)
	httpc := &http.Client{Timeout: 45 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: pool, ServerName: sessionsDNS}}}

	agent := audienceToken(t, "kaddie-agent", "kaddie-sessions")
	ui := audienceToken(t, "kaddie-ui", "kaddie-sessions")
	defaultAudience := saToken(t, systemNamespace, "kaddie-agent")
	wrongAudience := audienceToken(t, "kaddie-agent", "kaddie-tools")

	call := func(method, path, token string, body any, headers ...string) (int, string) {
		t.Helper()
		var r io.Reader
		if body != nil {
			b, _ := json.Marshal(body)
			r = bytes.NewReader(b)
		}
		req, err := http.NewRequest(method, "https://"+api+path, r)
		if err != nil {
			t.Fatal(err)
		}
		if token != "" {
			req.Header.Set("Authorization", "Bearer "+token)
		}
		for i := 0; i+1 < len(headers); i += 2 {
			req.Header.Set(headers[i], headers[i+1])
		}
		res, err := httpc.Do(req)
		if err != nil {
			t.Fatalf("%s %s: %v", method, path, err)
		}
		defer res.Body.Close()
		b, _ := io.ReadAll(res.Body)
		return res.StatusCode, string(b)
	}
	claim := map[string]any{"agentThreadId": "e2e-poll", "waitSeconds": 0}

	t.Run("probes and metrics", func(t *testing.T) {
		waitHTTP(t, "http://"+probes+"/readyz", http.StatusOK)
		waitHTTP(t, "http://"+probes+"/livez", http.StatusOK)
		m := get(t, "http://"+probes+"/metrics")
		for _, want := range []string{"kaddie_sessions_leader 1", "kaddie_sessions_rebuild_seconds_count 1", "kaddie_control_mode{mode=", "kaddie_sessions_leader_transitions_total"} {
			if !strings.Contains(m, want) {
				t.Errorf("/metrics lacks %q", want)
			}
		}
	})

	t.Run("authentication and caller class", func(t *testing.T) {
		for name, token := range map[string]string{"no credential": "", "default audience": defaultAudience, "wrong audience": wrongAudience, "garbage": "not-a-token"} {
			if code, body := call("POST", "/v1/agent/claim", token, claim); code != http.StatusUnauthorized {
				t.Errorf("%s: %d %s", name, code, body)
			}
		}
		if code, body := call("POST", "/v1/agent/claim", ui, claim); code != http.StatusForbidden {
			t.Errorf("kaddie-ui on an agent route: %d %s", code, body)
		}
	})

	t.Run("claim with nothing queued", func(t *testing.T) {
		if code, body := call("POST", "/v1/agent/claim", agent, claim); code != http.StatusNoContent {
			t.Fatalf("claim: %d %s", code, body)
		}
		start := time.Now()
		if code, _ := call("POST", "/v1/agent/claim", agent, map[string]any{"agentThreadId": "e2e-wait", "waitSeconds": 2}); code != http.StatusNoContent || time.Since(start) < 1500*time.Millisecond {
			t.Fatalf("a 2 s wait ended with %d after %v", code, time.Since(start))
		}
	})

	t.Run("lease fence", func(t *testing.T) {
		if code, body := call("POST", "/v1/agent/runs/run_none/heartbeat", agent, nil, "Kaddie-Lease-Token", "nope"); code != http.StatusConflict || !strings.Contains(body, "StaleLease") {
			t.Errorf("heartbeat for an unknown run: %d %s", code, body)
		}
		if code, body := call("GET", "/v1/agent/runs/run_none/records?fromSeq=0", agent, nil, "Kaddie-Lease-Token", "nope"); code != http.StatusConflict {
			t.Errorf("ReadRun for an unknown run: %d %s", code, body)
		}
		if code, body := call("POST", "/v1/agent/runs/run_none/heartbeat", agent, nil); code != http.StatusBadRequest {
			t.Errorf("heartbeat without a lease token: %d %s", code, body)
		}
	})

	t.Run("trigger routes are not routed", func(t *testing.T) {
		for _, p := range []string{"/v1/triggers/anything", "/v1/internal/anything"} {
			if code, body := call("POST", p, agent, map[string]any{}); code != http.StatusNotFound {
				t.Errorf("%s: %d %s", p, code, body)
			}
		}
		if m := get(t, "http://"+probes+"/metrics"); !regexp.MustCompile(`kaddie_sessions_auth_total\{method="trigger",outcome="Rejected"\} [1-9]`).MatchString(m) {
			t.Error("auth_total{method=trigger} did not count the trigger requests")
		}
	})

	t.Run("audit events carry no credentials", func(t *testing.T) {
		logs := podLogs(t)
		for _, event := range []string{"leader.acquired", "auth.rejected"} {
			if !strings.Contains(logs, `"event":"`+event+`"`) {
				t.Errorf("no %s audit event in the pod log", event)
			}
		}
		for name, secret := range map[string]string{"agent token": agent, "ui token": ui} {
			if strings.Contains(logs, secret) {
				t.Errorf("the pod log contains the %s", name)
			}
		}
	})
}

func splitImage(t *testing.T, env string) (repo, digest string) {
	t.Helper()
	ref := os.Getenv(env)
	repo, digest, ok := strings.Cut(ref, "@")
	if !ok || !strings.HasPrefix(digest, "sha256:") {
		t.Skipf("%s is not set to repository@sha256:digest (got %q): build and kind-load the image first", env, ref)
	}
	return repo, digest
}

func installSessions(t *testing.T, extra ...string) *x509.CertPool {
	t.Helper()
	if err := waitNamespaceGone(); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"upgrade", "--install", releaseName, chartPath(), "--namespace", releaseNamespace}, defaultValues...)
	args = append(args, "--set", "sessions.enabled=true")
	if _, err := helmE(append(args, extra...)...); err != nil {
		t.Fatal(err)
	}
	pool := createTLSSecret(t)
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 4*time.Minute, true, func(ctx context.Context) (bool, error) {
		d := &appsv1.Deployment{}
		if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: sessionsService}, d); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		return d.Status.AvailableReplicas >= 1, nil
	})
	if err != nil {
		t.Fatalf("kaddie-sessions did not become available: %v\n%s", err, podLogsBestEffort())
	}
	return pool
}

func createTLSSecret(t *testing.T) *x509.CertPool {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: sessionsDNS},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{sessionsDNS, sessionsService}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
		BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	crt := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	secret := &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kaddie-sessions-tls", Namespace: systemNamespace}, Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{corev1.TLSCertKey: crt, corev1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), "ca.crt": crt},
	}
	err = wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		err := admin.Create(ctx, secret)
		if apierrors.IsAlreadyExists(err) {
			return true, admin.Update(ctx, secret)
		}
		return err == nil, nil
	})
	if err != nil {
		t.Fatalf("creating the TLS Secret: %v", err)
	}
	pool := x509.NewCertPool()
	pool.AppendCertsFromPEM(crt)
	return pool
}

func ensureEnabledSREConfig(t *testing.T) {
	t.Helper()
	cfg := &v1.SREConfig{}
	err := admin.Get(ctx, client.ObjectKey{Name: "default"}, cfg)
	switch {
	case apierrors.IsNotFound(err):
		cfg = &v1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: "default"}, Spec: v1.SREConfigSpec{Mode: v1.ModeEnabled}}
		if err := admin.Create(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	case err != nil:
		t.Fatal(err)
	case cfg.Spec.Mode != v1.ModeEnabled:
		cfg.Spec.Mode = v1.ModeEnabled
		if err := admin.Update(ctx, cfg); err != nil {
			t.Fatal(err)
		}
	}
}

func audienceToken(t *testing.T, sa, audience string) string {
	t.Helper()
	exp := int64(600)
	tr, err := clientset.CoreV1().ServiceAccounts(systemNamespace).CreateToken(ctx, sa, &authenticationv1.TokenRequest{
		Spec: authenticationv1.TokenRequestSpec{Audiences: []string{audience}, ExpirationSeconds: &exp},
	}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("token for %s with audience %s: %v", sa, audience, err)
	}
	return tr.Status.Token
}

var forwarding = regexp.MustCompile(`Forwarding from 127\.0\.0\.1:(\d+)`)

func portForward(t *testing.T, target string, port int) string {
	t.Helper()
	return portForwardIn(t, systemNamespace, target, port)
}

func portForwardIn(t *testing.T, namespace, target string, port int) string {
	t.Helper()
	cmdCtx, cancel := context.WithCancel(ctx)
	cmd := exec.CommandContext(cmdCtx, "kubectl", "--kubeconfig", kubeconfig, "-n", namespace, "port-forward", target, fmt.Sprintf(":%d", port))
	out, err := cmd.StdoutPipe()
	if err != nil {
		cancel()
		t.Fatal(err)
	}
	if err := cmd.Start(); err != nil {
		cancel()
		t.Fatal(err)
	}
	t.Cleanup(func() { cancel(); _ = cmd.Wait() })
	found := make(chan string, 1)
	go func() {
		sc := bufio.NewScanner(out)
		for sc.Scan() {
			if m := forwarding.FindStringSubmatch(sc.Text()); m != nil {
				found <- "127.0.0.1:" + m[1]
				break
			}
		}
		_, _ = io.Copy(io.Discard, out)
	}()
	select {
	case addr := <-found:
		return addr
	case <-time.After(30 * time.Second):
		t.Fatalf("kubectl port-forward %s did not report a local port", target)
		return ""
	}
}

func waitHTTP(t *testing.T, url string, want int) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(context.Context) (bool, error) {
		res, err := http.Get(url)
		if err != nil {
			return false, nil
		}
		res.Body.Close()
		return res.StatusCode == want, nil
	})
	if err != nil {
		t.Fatalf("%s never answered %d", url, want)
	}
}

func get(t *testing.T, url string) string {
	t.Helper()
	res, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

func podLogs(t *testing.T) string {
	t.Helper()
	out, err := kubectlE("-n", systemNamespace, "logs", "deploy/"+sessionsService, "-c", "kaddie-sessions")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func podLogsBestEffort() string {
	out, _ := kubectlE("-n", systemNamespace, "logs", "deploy/"+sessionsService, "-c", "kaddie-sessions", "--tail=50")
	return out
}
