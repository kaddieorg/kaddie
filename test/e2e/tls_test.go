//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"errors"
	"fmt"
	"net"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/agent"
	"github.com/kaddieorg/kaddie/pkg/session"
)

// TestTLS_CertManagerIssuesAndRenewsTheServingCertificates installs the agent
// stack in the default tls.mode, so cert-manager issues kaddie-ca and every
// serving certificate (implementation plan T6.13). It checks that each server
// presents its issued certificate, chained to kaddie-ca and naming its
// Service, then renews kaddie-ca and both serving certificates the way
// `cmctl renew` does while a client keeps handshaking with the CA it read
// before the renewal. No handshake fails, the servers present the renewed
// certificates without restarting, and the agent, whose CA pool also predates
// the renewal, completes a run through both of them afterwards.
//
// Needs cert-manager in the cluster (make kind-up) and the images of
// test/infra/e2e-images.sh (skips without them).
func TestTLS_CertManagerIssuesAndRenewsTheServingCertificates(t *testing.T) {
	st := installAgentStack(t, stackOption{certManager: true})
	servers := []tlsServer{
		{"kaddie-sessions-tls", sessionsDNS, st.sessionsAPI},
		{"kaddie-tools-tls", toolsDNS, portForward(t, "svc/"+toolsService, toolsAPIPort)},
	}
	for _, s := range servers {
		waitServes(t, s.addr, s.dns, st.sessionsCA, leaf(t, secretKey(t, s.secret, corev1.TLSCertKey)))
	}
	runThroughTheStack(t, st, "before renewal")

	before := podsOf(t, sessionsService, toolsService, agentDeployment)
	oldCA := leaf(t, secretKey(t, "kaddie-ca", corev1.TLSCertKey))
	stop := keepHandshaking(t, servers, st.sessionsCA)

	renew(t, "kaddie-ca")
	newCA := leaf(t, secretKey(t, "kaddie-ca", corev1.TLSCertKey))
	if !bytes.Equal(newCA.RawSubjectPublicKeyInfo, oldCA.RawSubjectPublicKeyInfo) {
		t.Error("renewing kaddie-ca replaced its key, which breaks every chain issued before (rotationPolicy: Never)")
	}
	for _, s := range servers {
		renew(t, s.secret)
	}
	for _, s := range servers {
		waitServes(t, s.addr, s.dns, st.sessionsCA, leaf(t, secretKey(t, s.secret, corev1.TLSCertKey)))
	}
	if failures := stop(); len(failures) != 0 {
		t.Errorf("handshakes failed during renewal: %v", failures)
	}
	if after := podsOf(t, sessionsService, toolsService, agentDeployment); fmt.Sprint(after) != fmt.Sprint(before) {
		t.Errorf("pods changed during renewal: before %v, after %v", before, after)
	}
	runThroughTheStack(t, st, "after renewal")
}

// runThroughTheStack has the agent claim a run from kaddie-sessions and make
// one tool call through kaddie-tools, and checks the run completed.
func runThroughTheStack(t *testing.T, st *agentStack, when string) {
	t.Helper()
	st.mock.push(t,
		callStep("Listing the namespaces.", use("toolu_tls_1", "list_resources", map[string]any{"kind": "Namespace"})),
		textStep("The namespaces are listed."),
	)
	sessionID, _ := st.startSession(t, "List the namespaces ("+when+").")
	v := st.waitRunEnded(t, sessionID, 3*time.Minute)
	if last := v.Summary.LastRun; last.Outcome != session.OutcomeCompleted || last.Reason != agent.ReasonDone {
		t.Fatalf("%s: the run ended %s/%s (%q), want Completed/%s", when, last.Outcome, last.Reason, last.Summary, agent.ReasonDone)
	}
}

// tlsServer is a server of the stack: its serving Secret, the Service name
// its certificate must carry, and a port-forward to it.
type tlsServer struct{ secret, dns, addr string }

// keepHandshaking handshakes with every server every 250 ms until stop is
// called or the test ends, trusting only roots. stop returns every
// certificate verification failure, and any server that failed three
// handshakes in a row.
func keepHandshaking(t *testing.T, servers []tlsServer, roots *x509.CertPool) (stop func() []string) {
	done := make(chan struct{})
	var once sync.Once
	var wg sync.WaitGroup
	var mu sync.Mutex
	var failures []string
	for _, s := range servers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			streak := 0
			tick := time.NewTicker(250 * time.Millisecond)
			defer tick.Stop()
			for {
				select {
				case <-done:
					return
				case <-tick.C:
				}
				_, err := handshake(s.addr, s.dns, roots)
				if err == nil {
					streak = 0
					continue
				}
				var verify *tls.CertificateVerificationError
				if !errors.As(err, &verify) {
					if streak++; streak < 3 {
						continue
					}
				}
				mu.Lock()
				failures = append(failures, fmt.Sprintf("%s: %v", s.dns, err))
				mu.Unlock()
				streak = 0
			}
		}()
	}
	stop = func() []string {
		once.Do(func() { close(done) })
		wg.Wait()
		mu.Lock()
		defer mu.Unlock()
		return failures
	}
	t.Cleanup(func() { stop() })
	return stop
}

// waitServes waits until the server at addr presents want, which the kubelet
// copies into the pod's volume within about a minute of the Secret changing.
func waitServes(t *testing.T, addr, dns string, roots *x509.CertPool, want *x509.Certificate) {
	t.Helper()
	var last string
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 3*time.Minute, true, func(context.Context) (bool, error) {
		served, err := handshake(addr, dns, roots)
		if err != nil {
			last = err.Error()
			return false, nil
		}
		last = "serial " + served.SerialNumber.String()
		return served.Equal(want), nil
	})
	if err != nil {
		t.Fatalf("%s never served serial %s, the certificate in its Secret; last: %s", dns, want.SerialNumber, last)
	}
}

// handshake connects to addr as a client of the Service dns, trusting only
// roots, and returns the certificate the server presented.
func handshake(addr, dns string, roots *x509.CertPool) (*x509.Certificate, error) {
	d := &tls.Dialer{NetDialer: &net.Dialer{Timeout: 5 * time.Second}, Config: &tls.Config{RootCAs: roots, ServerName: dns, MinVersion: tls.VersionTLS12}}
	conn, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	return conn.(*tls.Conn).ConnectionState().PeerCertificates[0], nil
}

// renew asks cert-manager to issue a Certificate again now, as `cmctl renew`
// does, and waits until the Secret holds the new certificate.
func renew(t *testing.T, name string) {
	t.Helper()
	old := secretKey(t, name, corev1.TLSCertKey)
	c := certificate(name)
	if err := admin.Get(ctx, client.ObjectKeyFromObject(c), c); err != nil {
		t.Fatal(err)
	}
	conds, _, _ := unstructured.NestedSlice(c.Object, "status", "conditions")
	conds = append(conds, map[string]any{
		"type": "Issuing", "status": "True", "reason": "ManuallyTriggered",
		"message": "Certificate re-issuance manually triggered", "lastTransitionTime": time.Now().UTC().Format(time.RFC3339),
	})
	if err := unstructured.SetNestedSlice(c.Object, conds, "status", "conditions"); err != nil {
		t.Fatal(err)
	}
	if err := admin.Status().Update(ctx, c); err != nil {
		t.Fatalf("triggering the renewal of %s: %v", name, err)
	}
	waitFor(t, 2*time.Minute, "cert-manager to renew "+name, func() bool {
		return !bytes.Equal(secretKey(t, name, corev1.TLSCertKey), old)
	})
}

// issueFromKaddieCA asks cert-manager for a serving certificate for a test
// server from the chart's kaddie-ca Issuer.
func issueFromKaddieCA(t *testing.T, name string, dns ...string) {
	t.Helper()
	c := certificate(name)
	c.Object["spec"] = map[string]any{
		"secretName": name,
		"dnsNames":   toAny(dns),
		"privateKey": map[string]any{"algorithm": "ECDSA", "size": int64(256), "rotationPolicy": "Always"},
		"usages":     []any{"digital signature", "key encipherment", "server auth"},
		"issuerRef":  map[string]any{"name": "kaddie-ca", "kind": "Issuer", "group": "cert-manager.io"},
	}
	apply(t, c)
}

// waitCertificatesReady waits until cert-manager reports each Certificate
// Ready for its current spec: its Secret holds what the Certificate asks for.
func waitCertificatesReady(t *testing.T, names ...string) {
	t.Helper()
	for _, name := range names {
		waitFor(t, 2*time.Minute, "Certificate "+name+" to be Ready", func() bool {
			c := certificate(name)
			if err := admin.Get(ctx, client.ObjectKeyFromObject(c), c); err != nil {
				return false
			}
			conds, _, _ := unstructured.NestedSlice(c.Object, "status", "conditions")
			for _, x := range conds {
				m, _ := x.(map[string]any)
				gen, _, _ := unstructured.NestedInt64(m, "observedGeneration")
				if m["type"] == "Ready" && m["status"] == "True" && gen == c.GetGeneration() {
					return true
				}
			}
			return false
		})
	}
}

func certificate(name string) *unstructured.Unstructured {
	c := &unstructured.Unstructured{}
	c.SetAPIVersion("cert-manager.io/v1")
	c.SetKind("Certificate")
	c.SetName(name)
	c.SetNamespace(systemNamespace)
	return c
}

// secretKey waits until the Secret holds key and returns its value.
func secretKey(t *testing.T, name, key string) []byte {
	t.Helper()
	var v []byte
	err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		s := &corev1.Secret{}
		if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: name}, s); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		v = s.Data[key]
		return len(v) > 0, nil
	})
	if err != nil {
		t.Fatalf("waiting for %s in Secret %s: %v", key, name, err)
	}
	return v
}

func leaf(t *testing.T, certPEM []byte) *x509.Certificate {
	t.Helper()
	b, _ := pem.Decode(certPEM)
	if b == nil {
		t.Fatal("no PEM certificate")
	}
	c, err := x509.ParseCertificate(b.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// podsOf lists each Deployment's pods as name and restart count.
func podsOf(t *testing.T, deployments ...string) []string {
	t.Helper()
	var out []string
	for _, d := range deployments {
		pods := &corev1.PodList{}
		if err := admin.List(ctx, pods, client.InNamespace(systemNamespace), client.MatchingLabels{"app.kubernetes.io/name": d}); err != nil {
			t.Fatal(err)
		}
		for _, p := range pods.Items {
			restarts := int32(0)
			for _, c := range p.Status.ContainerStatuses {
				restarts += c.RestartCount
			}
			out = append(out, fmt.Sprintf("%s/%s restarts=%d", d, p.Name, restarts))
		}
	}
	return out
}

func toAny(s []string) []any {
	out := make([]any, len(s))
	for i, v := range s {
		out[i] = v
	}
	return out
}
