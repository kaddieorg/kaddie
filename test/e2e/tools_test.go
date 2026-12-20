//go:build e2e

package e2e

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	agenttools "github.com/kaddieorg/kaddie/pkg/agent/tools"
	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

const (
	toolsImageEnv = "KADDIE_TOOLS_IMAGE"
	toolsService  = "kaddie-tools"
	toolsAPIPort  = 8443
	toolsDNS      = "kaddie-tools.kaddie-system.svc"

	e2eCRDGroup  = "e2e.kaddie-test.example"
	e2eCRDPlural = "widgets"
	e2eCRDRef    = e2eCRDPlural + "." + e2eCRDGroup
	// e2eToken has a GitHub token shape. Its tag, never the value, must come back.
	e2eToken = "ghp_0123456789abcdefghijklmnopqrstuvwxyzAB"
)

var e2eIDs = api.IDs{Session: "ses-e2e", Run: "run-e2e"}

// TestT23_T28_T29_AgentReadsThroughKaddieTools runs the chart's kaddie-tools
// Deployment on the kind cluster and drives it with the agent's client and
// token: a new CRD shows as type-only and can't be listed (T23), a rule added
// to and removed from kaddie-agent-read moves the type between readable and
// type-only (T28), and Halted refuses every call while /v1/mode answers (T29,
// the kaddie-tools part).
func TestT23_T28_T29_AgentReadsThroughKaddieTools(t *testing.T) {
	repo, digest := splitImage(t, toolsImageEnv)
	restoreChart(t)
	t.Cleanup(func() { resetAgentRead(t) })

	caPEM := installTools(t, repo, digest)
	ensureEnabledSREConfig(t)
	t.Cleanup(func() { deleteE2ECRD(t) })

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
	cat, err := agent.Catalog(ctx, e2eIDs)
	if err != nil {
		t.Fatal(err)
	}
	call := func(tool, args string) (api.CallResult, *api.Error) {
		t.Helper()
		res, err := agent.Call(ctx, e2eIDs, cat.CatalogHash, tool, json.RawMessage(args))
		var e *api.Error
		if errors.As(err, &e) {
			return res, e
		}
		if err != nil {
			t.Fatalf("%s: %v", tool, err)
		}
		return res, nil
	}
	statusOf := func() (string, error) {
		res, e := call("list_api_resources", `{}`)
		if e != nil {
			return "", e
		}
		var rows []struct{ Group, Resource, Status string }
		if err := json.Unmarshal([]byte(res.Content), &rows); err != nil {
			return "", err
		}
		for _, r := range rows {
			if r.Group == e2eCRDGroup && r.Resource == e2eCRDPlural {
				return r.Status, nil
			}
		}
		return "", errors.New("not in the snapshot")
	}
	waitStatus := func(want string) {
		t.Helper()
		err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(context.Context) (bool, error) {
			got, err := statusOf()
			return err == nil && got == want, nil
		})
		if err != nil {
			got, serr := statusOf()
			t.Fatalf("%s never became %s (last %q, %v)", e2eCRDRef, want, got, serr)
		}
	}

	t.Run("T23 a new CRD is type-only and its instances are forbidden", func(t *testing.T) {
		createE2ECRD(t)
		waitStatus("type-only")
		_, e := call("list_resources", fmt.Sprintf(`{"kind":"Widget","group":%q}`, e2eCRDGroup))
		if e == nil || e.Reason != api.ReasonForbidden {
			t.Fatalf("list_resources on the new type: %v, want Forbidden", e)
		}
		if d, e := call("describe_type", fmt.Sprintf(`{"kind":"widgets","group":%q}`, e2eCRDGroup)); e != nil || !strings.Contains(d.Content, `"type-only"`) {
			t.Errorf("describe_type: %+v, %v", d, e)
		}
	})

	t.Run("T28 a rule added to and removed from kaddie-agent-read moves the type", func(t *testing.T) {
		createE2EWidget(t)
		setAgentReadRule(t, true)
		waitStatus("readable")
		res, e := call("list_resources", fmt.Sprintf(`{"kind":"Widget","group":%q,"namespace":"default"}`, e2eCRDGroup))
		if e != nil || !strings.Contains(res.Content, `"w1"`) {
			t.Fatalf("list_resources after the grant: %+v, %v", res, e)
		}
		if strings.Contains(res.Content, e2eToken) {
			t.Error("the planted token came back")
		}
		g, e := call("get_resource", fmt.Sprintf(`{"kind":"Widget","group":%q,"namespace":"default","name":"w1"}`, e2eCRDGroup))
		if e != nil || strings.Contains(g.Content, e2eToken) || !strings.Contains(g.Content, "<redacted:") {
			t.Errorf("get_resource: %+v, %v", g, e)
		}

		setAgentReadRule(t, false)
		waitStatus("type-only")
		if _, e := call("list_resources", fmt.Sprintf(`{"kind":"Widget","group":%q}`, e2eCRDGroup)); e == nil || e.Reason != api.ReasonForbidden {
			t.Errorf("list_resources after the rule is removed: %v, want Forbidden", e)
		}
	})

	t.Run("T29 Halted refuses calls and /v1/mode still answers", func(t *testing.T) {
		setE2EMode(t, v1.ModeHalted)
		waitMode := func(want string) {
			t.Helper()
			err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(context.Context) (bool, error) {
				m, err := agent.Mode(ctx, e2eIDs)
				return err == nil && m.Mode == want, nil
			})
			if err != nil {
				t.Fatalf("mode never became %s", want)
			}
		}
		waitMode("Halted")
		if _, e := call("list_api_resources", `{}`); e == nil || e.Reason != api.ReasonHalted {
			t.Errorf("call while Halted: %v, want Halted", e)
		}
		if _, err := agent.Catalog(ctx, e2eIDs); err == nil {
			t.Error("the catalog is served while Halted")
		}
		setE2EMode(t, v1.ModeEnabled)
		waitMode("Enabled")
		if _, e := call("list_api_resources", `{}`); e != nil {
			t.Errorf("call after Enabled: %v", e)
		}
	})

	t.Run("the pod log has the audit line and no secret", func(t *testing.T) {
		logs, err := kubectlE("-n", systemNamespace, "logs", "deploy/"+toolsService)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(logs, `"event":"read.forbidden"`) {
			t.Error("no read.forbidden audit line")
		}
		if strings.Contains(logs, e2eToken) {
			t.Error("the planted token is in the log")
		}
	})
}

func installTools(t *testing.T, repo, digest string) string {
	t.Helper()
	if err := waitNamespaceGone(systemNamespace); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"upgrade", "--install", releaseName, chartPath(), "--namespace", releaseNamespace}, defaultValues...)
	args = append(args,
		"--set", "tools.enabled=true",
		"--set", "tools.replicas=1",
		"--set", "tools.imagePullPolicy=Never",
		"--set", "tools.image.repository="+repo,
		"--set", "tools.image.digest="+digest,
	)
	if _, err := helmE(args...); err != nil {
		t.Fatal(err)
	}
	upsertSecret(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kaddie-redaction-key", Namespace: systemNamespace},
		StringData: map[string]string{"hmacKey": strings.Repeat("k", 44)},
	})
	caPEM := createServingSecret(t, "kaddie-tools-tls", toolsDNS, toolsService)
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 4*time.Minute, true, func(ctx context.Context) (bool, error) {
		d := &appsv1.Deployment{}
		if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: toolsService}, d); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		return d.Status.AvailableReplicas >= 1, nil
	})
	if err != nil {
		logs, _ := kubectlE("-n", systemNamespace, "logs", "deploy/"+toolsService, "--tail=50")
		t.Fatalf("kaddie-tools did not become available: %v\n%s", err, logs)
	}
	return caPEM
}

func upsertSecret(t *testing.T, s *corev1.Secret) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		err := admin.Create(ctx, s)
		if apierrors.IsAlreadyExists(err) {
			return true, admin.Update(ctx, s)
		}
		return err == nil, nil
	})
	if err != nil {
		t.Fatalf("creating Secret %s: %v", s.Name, err)
	}
}

// createServingSecret writes a self-signed key pair that also serves as its
// own CA, valid for the Service name and 127.0.0.1 (the port-forward). It
// returns the certificate as PEM.
func createServingSecret(t *testing.T, name, dns, svc string) string {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: dns},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{dns, svc}, IPAddresses: []net.IP{net.ParseIP("127.0.0.1")},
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
	upsertSecret(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: systemNamespace}, Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{corev1.TLSCertKey: crt, corev1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}), "ca.crt": crt},
	})
	return string(crt)
}

func writeE2EFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}

func createE2ECRD(t *testing.T) { createTestCRD(t, e2eCRDPlural, "Widget") }

func deleteE2ECRD(t *testing.T) { deleteTestCRD(t, e2eCRDPlural) }

func createTestCRD(t *testing.T, plural, kind string) {
	t.Helper()
	crd := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition",
		"metadata": map[string]any{"name": plural + "." + e2eCRDGroup},
		"spec": map[string]any{
			"group": e2eCRDGroup, "scope": "Namespaced",
			"names": map[string]any{"plural": plural, "singular": strings.ToLower(kind), "kind": kind, "listKind": kind + "List"},
			"versions": []any{map[string]any{
				"name": "v1", "served": true, "storage": true,
				"schema": map[string]any{"openAPIV3Schema": map[string]any{
					"type": "object", "x-kubernetes-preserve-unknown-fields": true,
				}},
			}},
		},
	}}
	if err := admin.Create(ctx, crd); err != nil && !apierrors.IsAlreadyExists(err) {
		t.Fatal(err)
	}
}

func deleteTestCRD(t *testing.T, plural string) {
	t.Helper()
	crd := &unstructured.Unstructured{Object: map[string]any{"apiVersion": "apiextensions.k8s.io/v1", "kind": "CustomResourceDefinition", "metadata": map[string]any{"name": plural + "." + e2eCRDGroup}}}
	if err := admin.Delete(ctx, crd); err != nil && !apierrors.IsNotFound(err) {
		t.Errorf("deleting the test CRD: %v", err)
	}
}

func createE2EWidget(t *testing.T) {
	t.Helper()
	w := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": e2eCRDGroup + "/v1", "kind": "Widget",
		"metadata": map[string]any{"name": "w1", "namespace": "default"},
		"spec":     map[string]any{"note": "deploy key " + e2eToken, "size": int64(3)},
	}}
	err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		err := admin.Create(ctx, w)
		return err == nil || apierrors.IsAlreadyExists(err), nil
	})
	if err != nil {
		t.Fatalf("creating the Widget: %v", err)
	}
}

// setAgentReadRule adds or removes read access to the test CRD in
// kaddie-agent-read, the way an operator edits the role by hand.
func setAgentReadRule(t *testing.T, present bool) {
	t.Helper()
	role := &rbacv1.ClusterRole{}
	if err := admin.Get(ctx, client.ObjectKey{Name: "kaddie-agent-read"}, role); err != nil {
		t.Fatal(err)
	}
	role.Rules = removeResource(role.Rules, e2eCRDGroup, e2eCRDPlural)
	if present {
		role.Rules = append(role.Rules, rbacv1.PolicyRule{APIGroups: []string{e2eCRDGroup}, Resources: []string{e2eCRDPlural}, Verbs: []string{"get", "list", "watch"}})
	}
	if err := admin.Update(ctx, role); err != nil {
		t.Fatal(err)
	}
}

func setE2EMode(t *testing.T, mode v1.Mode) {
	t.Helper()
	cfg := &v1.SREConfig{}
	if err := admin.Get(ctx, client.ObjectKey{Name: "default"}, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Spec.Mode = mode
	if err := admin.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
}
