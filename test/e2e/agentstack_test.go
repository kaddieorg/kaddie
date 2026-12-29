//go:build e2e

package e2e

import (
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
	"strconv"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authenticationv1 "k8s.io/api/authentication/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/apiutil"

	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session"
)

// The agent stack: kaddie-sessions, kaddie-tools and kaddie-agent from the
// chart, plus a scripted mock LLM (test/e2e/mockllm) the agent's Anthropic
// adapter talks to over TLS. The production agent binary and chart are
// unchanged: the test points agent.llm.endpoint at the mock's Service and sets
// SSL_CERT_FILE on the agent Deployment, so Go's system roots are the one CA
// that signed sessions, tools and the mock.

const (
	agentImageEnv   = "KADDIE_AGENT_IMAGE"
	mockImageEnv    = "KADDIE_MOCKLLM_IMAGE"
	mockMCPImageEnv = "KADDIE_MOCKMCP_IMAGE"
	agentDeployment = "kaddie-agent"
	mockService     = "kaddie-mockllm"
	mockAPIPort     = 8443
	mockAdminPort   = 8081
	mockDNS         = "kaddie-mockllm.kaddie-system.svc"
	// mockAltService fronts the same pod under a second name and ClusterIP, so
	// a test can tell which of two LLM endpoints the agent connected to.
	mockAltService = "kaddie-mockllm-alt"
	mockAltDNS     = "kaddie-mockllm-alt.kaddie-system.svc"
	mockTLSSecret  = "kaddie-mockllm-tls"
	// agentCAFile is where the chart mounts kaddie-ca in the agent pod.
	agentCAFile = "/var/run/secrets/kaddie/ca/ca.crt"

	operatorEmail = "operator@example.com"
)

type stackOption struct {
	helm             []string
	onceSecretsExist []func(t *testing.T, ca *testCA)
	rollouts         []string
	// caServers are the stack's other TLS servers ensureStackCA checks.
	caServers []caServer
	// certManager installs in the default tls.mode: cert-manager issues every
	// serving certificate from the chart's kaddie-ca, the mock LLM's included,
	// instead of the test's own CA. onceSecretsExist then gets no CA.
	certManager bool
}

type agentStack struct {
	sessionsAPI string // host:port of a port-forward to kaddie-sessions
	sessionsCA  *x509.CertPool
	caPEM       []byte // the CA that signed every serving certificate of the stack
	mock        mockLLM
	httpc       *http.Client
}

// installAgentStack installs the chart with sessions, tools and agent on, the
// mock LLM beside them, and an SREConfig in Enabled mode. It skips the test when an image variable is unset (see
// test/infra/e2e-images.sh) and removes everything it added when the test ends.
func installAgentStack(t *testing.T, opts ...stackOption) *agentStack {
	t.Helper()
	var opt stackOption
	for _, o := range opts {
		opt.helm = append(opt.helm, o.helm...)
		opt.onceSecretsExist = append(opt.onceSecretsExist, o.onceSecretsExist...)
		opt.rollouts = append(opt.rollouts, o.rollouts...)
		opt.caServers = append(opt.caServers, o.caServers...)
		opt.certManager = opt.certManager || o.certManager
	}
	sessionsRepo, sessionsDigest := splitImage(t, sessionsImageEnv)
	storeRepo, storeDigest := splitImage(t, storeFSImageEnv)
	toolsRepo, toolsDigest := splitImage(t, toolsImageEnv)
	agentRepo, agentDigest := splitImage(t, agentImageEnv)
	mockRef := splitMockImage(t)
	if opt.certManager {
		// Registered before restoreChart, so it runs after the default chart,
		// which has no Certificates, is back. cert-manager leaves the Secrets
		// it wrote behind, and the next stack writes its own under the same
		// names and another type.
		t.Cleanup(func() {
			deleteIfPresent(t, certificate(mockTLSSecret))
			for _, s := range []string{"kaddie-ca", "kaddie-sessions-tls", "kaddie-tools-tls", mockTLSSecret} {
				deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: s, Namespace: systemNamespace}})
			}
		})
	}
	restoreChart(t)

	if err := waitNamespaceGone(); err != nil {
		t.Fatal(err)
	}
	args := append([]string{"upgrade", "--install", releaseName, chartPath(), "--namespace", releaseNamespace}, defaultValues...)
	args = append(args,
		"--set", "sessions.enabled=true",
		"--set", "sessions.imagePullPolicy=Never",
		"--set", "sessions.image.repository="+sessionsRepo,
		"--set", "sessions.image.digest="+sessionsDigest,
		"--set", "sessions.store.filesystem.image.repository="+storeRepo,
		"--set", "sessions.store.filesystem.image.digest="+storeDigest,
		"--set", "tools.enabled=true",
		"--set", "tools.replicas=1",
		"--set", "tools.imagePullPolicy=Never",
		"--set", "tools.image.repository="+toolsRepo,
		"--set", "tools.image.digest="+toolsDigest,
		"--set", "agent.enabled=true",
		"--set", "agent.replicas=1",
		"--set", "agent.imagePullPolicy=Never",
		"--set", "agent.image.repository="+agentRepo,
		"--set", "agent.image.digest="+agentDigest,
		"--set", fmt.Sprintf("agent.llm.endpoint=https://%s:%d", mockDNS, mockAPIPort),
	)
	args = append(args, opt.helm...)
	if opt.certManager {
		args = append(args, "--set", "tls.mode=certManager")
	}
	// No --wait: the pods stay in ContainerCreating until the Secrets below exist.
	if _, err := helmE(args...); err != nil {
		t.Fatal(err)
	}

	t.Cleanup(func() {
		deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-agent-llm", Namespace: systemNamespace}})
	})
	upsertSecret(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-agent-llm", Namespace: systemNamespace}, StringData: map[string]string{"apiKey": "sk-ant-e2e-mock-key"}})
	upsertSecret(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: "kaddie-redaction-key", Namespace: systemNamespace},
		StringData: map[string]string{"hmacKey": strings.Repeat("k", 44)},
	})
	var ca *testCA
	var caPEM []byte
	if opt.certManager {
		issueFromKaddieCA(t, mockTLSSecret, mockDNS, mockService, mockAltDNS, mockAltService)
		// A Secret an earlier stack wrote under the same name stays until
		// cert-manager replaces it; Ready means it has.
		waitCertificatesReady(t, "kaddie-ca", "kaddie-sessions-tls", "kaddie-tools-tls", mockTLSSecret)
		caPEM = secretKey(t, "kaddie-ca", "ca.crt")
	} else {
		ca = newTestCA(t)
		caPEM = ca.pem
		t.Cleanup(func() {
			deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-ca", Namespace: systemNamespace}})
		})
		upsertSecret(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-ca", Namespace: systemNamespace}, StringData: map[string]string{"ca.crt": string(ca.pem)}})
		ca.serving(t, "kaddie-sessions-tls", sessionsDNS, sessionsService)
		ca.serving(t, "kaddie-tools-tls", toolsDNS, toolsService)
		ca.serving(t, mockTLSSecret, mockDNS, mockService, mockAltDNS, mockAltService)
	}
	deployMock(t, mockRef)
	for _, f := range opt.onceSecretsExist {
		f(t, ca)
	}
	ensureEnabledSREConfig(t)
	grantOperatorVisibility(t)

	// The agent trusts system roots only for the LLM; SSL_CERT_FILE makes the
	// mounted CA the system roots.
	patchAgentEnv(t)
	for _, d := range append([]string{sessionsService, toolsService, agentDeployment, mockService}, opt.rollouts...) {
		waitRolledOut(t, d)
	}
	if err := waitQuotaReady(); err != nil {
		t.Fatal(err)
	}

	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(caPEM) {
		t.Fatal("kaddie-ca's ca.crt holds no certificate")
	}
	ensureStackCA(t, caPEM, pool, opt.caServers)
	st := &agentStack{
		sessionsAPI: portForward(t, "svc/"+sessionsService, sessionsAPIPort),
		sessionsCA:  pool,
		caPEM:       caPEM,
		mock:        mockLLM{base: "http://" + portForward(t, "svc/"+mockService, mockAdminPort)},
	}
	st.httpc = &http.Client{Timeout: 45 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: st.sessionsCA, ServerName: sessionsDNS}}}
	t.Cleanup(func() {
		if t.Failed() {
			st.dumpDiagnostics(t)
		}
	})
	return st
}

func splitMockImage(t *testing.T) string {
	t.Helper()
	repo, digest := splitImage(t, mockImageEnv)
	return repo + "@" + digest
}

// --- certificates ----------------------------------------------------------

type testCA struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
	pem  []byte
}

func newTestCA(t *testing.T) *testCA {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "kaddie-e2e-ca"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageCertSign | x509.KeyUsageDigitalSignature, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &testCA{cert: cert, key: key, pem: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})}
}

func (ca *testCA) pool() *x509.CertPool {
	p := x509.NewCertPool()
	p.AddCert(ca.cert)
	return p
}

// serving upserts a kubernetes.io/tls Secret in kaddie-system whose
// certificate the CA signed.
func (ca *testCA) serving(t *testing.T, secret string, dns ...string) {
	t.Helper()
	ca.issue(t, systemNamespace, secret, x509.ExtKeyUsageServerAuth, dns...)
}

// client upserts a kubernetes.io/tls Secret holding a client certificate for
// cn, for mTLS.
func (ca *testCA) client(t *testing.T, secret, cn string) {
	t.Helper()
	ca.issue(t, systemNamespace, secret, x509.ExtKeyUsageClientAuth, cn)
}

func (ca *testCA) issue(t *testing.T, namespace, secret string, usage x509.ExtKeyUsage, dns ...string) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 62))
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: serial, Subject: pkix.Name{CommonName: dns[0]},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(24 * time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{usage},
	}
	if usage == x509.ExtKeyUsageServerAuth {
		tmpl.DNSNames, tmpl.IPAddresses = dns, []net.IP{net.ParseIP("127.0.0.1")}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, ca.cert, &key.PublicKey, ca.key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	upsertSecret(t, &corev1.Secret{
		ObjectMeta: metav1.ObjectMeta{Name: secret, Namespace: namespace}, Type: corev1.SecretTypeTLS,
		Data: map[string][]byte{
			corev1.TLSCertKey:       pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
			corev1.TLSPrivateKeyKey: pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER}),
			"ca.crt":                ca.pem,
		},
	})
}

// --- cluster objects -------------------------------------------------------

func ptrOf[T any](v T) *T { return &v }

func apply(t *testing.T, obj client.Object) {
	t.Helper()
	gvk, err := apiutil.GVKForObject(obj, scheme)
	if err != nil {
		t.Fatal(err)
	}
	obj.GetObjectKind().SetGroupVersionKind(gvk)
	u, err := runtime.DefaultUnstructuredConverter.ToUnstructured(obj)
	if err != nil {
		t.Fatal(err)
	}
	cfg := client.ApplyConfigurationFromUnstructured(&unstructured.Unstructured{Object: u})
	err = wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		err := admin.Apply(ctx, cfg, client.ForceOwnership, client.FieldOwner("kaddie-e2e"))
		if err != nil {
			t.Logf("applying %s %s: %v", gvk.Kind, obj.GetName(), err)
		}
		return err == nil, nil
	})
	if err != nil {
		t.Fatalf("applying %s %s: %v", gvk.Kind, obj.GetName(), err)
	}
}

func deleteIfPresent(t *testing.T, obj client.Object) {
	t.Helper()
	if err := admin.Delete(ctx, obj); err != nil && !apierrors.IsNotFound(err) {
		t.Errorf("deleting %T %s: %v", obj, obj.GetName(), err)
	}
}

// deployMock runs the mock LLM: TLS on 8443 for the agent, plain HTTP admin on
// 8081 for the test. Its script starts empty; every scenario pushes its own.
func deployMock(t *testing.T, image string) {
	t.Helper()
	meta := func(name string) metav1.ObjectMeta {
		return metav1.ObjectMeta{Name: name, Namespace: systemNamespace, Labels: map[string]string{"app.kubernetes.io/name": mockService}}
	}
	cm := &corev1.ConfigMap{ObjectMeta: meta("kaddie-mockllm-script"), Data: map[string]string{"script.json": `{"steps":[]}`}}
	svc := &corev1.Service{ObjectMeta: meta(mockService), Spec: corev1.ServiceSpec{
		Selector: map[string]string{"app.kubernetes.io/name": mockService},
		Ports: []corev1.ServicePort{
			{Name: "api", Port: mockAPIPort, TargetPort: intstr.FromString("api")},
			{Name: "admin", Port: mockAdminPort, TargetPort: intstr.FromString("admin")},
		},
	}}
	alt := &corev1.Service{ObjectMeta: meta(mockAltService), Spec: corev1.ServiceSpec{
		Selector: svc.Spec.Selector,
		Ports:    []corev1.ServicePort{{Name: "api", Port: mockAPIPort, TargetPort: intstr.FromString("api")}},
	}}
	dep := &appsv1.Deployment{ObjectMeta: meta(mockService), Spec: appsv1.DeploymentSpec{
		Replicas: ptrOf(int32(1)),
		Selector: &metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": mockService}},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: map[string]string{"app.kubernetes.io/name": mockService}},
			Spec: corev1.PodSpec{
				AutomountServiceAccountToken: ptrOf(false),
				SecurityContext:              &corev1.PodSecurityContext{RunAsNonRoot: ptrOf(true), RunAsUser: ptrOf(int64(65532)), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
				Containers: []corev1.Container{{
					Name: mockService, Image: image, ImagePullPolicy: corev1.PullNever,
					Args:            []string{"--script=/etc/mockllm/script.json", "--tls-dir=/var/run/secrets/mockllm/tls"},
					Ports:           []corev1.ContainerPort{{Name: "api", ContainerPort: mockAPIPort}, {Name: "admin", ContainerPort: mockAdminPort}},
					ReadinessProbe:  &corev1.Probe{ProbeHandler: corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Path: "/healthz", Port: intstr.FromString("admin")}}, PeriodSeconds: 2},
					SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptrOf(false), ReadOnlyRootFilesystem: ptrOf(true), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
					VolumeMounts: []corev1.VolumeMount{
						{Name: "script", MountPath: "/etc/mockllm", ReadOnly: true},
						{Name: "tls", MountPath: "/var/run/secrets/mockllm/tls", ReadOnly: true},
					},
				}},
				Volumes: []corev1.Volume{
					{Name: "script", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: cm.Name}}}},
					{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: mockTLSSecret}}},
				},
			},
		},
	}}
	for _, o := range []client.Object{cm, svc, alt, dep} {
		apply(t, o)
	}
	t.Cleanup(func() {
		deleteIfPresent(t, dep)
		deleteIfPresent(t, alt)
		deleteIfPresent(t, svc)
		deleteIfPresent(t, cm)
		deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: mockTLSSecret, Namespace: systemNamespace}})
	})
}

func patchAgentEnv(t *testing.T) {
	t.Helper()
	patch := fmt.Sprintf(`{"spec":{"template":{"spec":{"containers":[{"name":"kaddie-agent","env":[{"name":"SSL_CERT_FILE","value":%q}]}]}}}}`, agentCAFile)
	err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: agentDeployment, Namespace: systemNamespace}}
		return admin.Patch(ctx, d, client.RawPatch(types.StrategicMergePatchType, []byte(patch))) == nil, nil
	})
	if err != nil {
		t.Fatalf("setting SSL_CERT_FILE on %s: %v", agentDeployment, err)
	}
}

// caServer is a Deployment serving TLS with a certificate from the stack's
// CA. With clientSecret it also requires a client certificate, and must
// accept the one in that Secret (tls.crt, tls.key), which the stack's CA
// signed.
type caServer struct {
	deploy, dns  string
	port         int
	clientSecret string
}

// check is why the server doesn't use this stack's CA, or "".
func (s caServer) check(t *testing.T, pool *x509.CertPool) string {
	t.Helper()
	cfg := &tls.Config{RootCAs: pool, ServerName: s.dns, MinVersion: tls.VersionTLS12}
	addr := portForward(t, "svc/"+s.deploy, s.port)
	if s.clientSecret == "" {
		conn, err := tls.Dial("tcp", addr, cfg)
		if err != nil {
			return "its certificate is not from this stack's CA: " + err.Error()
		}
		_ = conn.Close()
		return ""
	}
	cert, err := tls.X509KeyPair(secretKey(t, s.clientSecret, "tls.crt"), secretKey(t, s.clientSecret, "tls.key"))
	if err != nil {
		t.Fatalf("Secret %s: %v", s.clientSecret, err)
	}
	cfg.Certificates = []tls.Certificate{cert}
	// The server checks a TLS 1.3 client certificate after the client's
	// handshake returns, so only an answer shows it accepted this one.
	hc := &http.Client{Timeout: 10 * time.Second, Transport: &http.Transport{TLSClientConfig: cfg}}
	resp, err := hc.Get("https://" + addr + "/")
	if err != nil {
		return "it does not serve from, or accept a client of, this stack's CA: " + err.Error()
	}
	_ = resp.Body.Close()
	return ""
}

// ensureStackCA restarts each component until it uses this stack's CA. Each
// stack replaces the Secrets of the stack before it under the same names, and
// a pod started soon after can still mount the old content, which kubelet
// serves from its cache and later replaces in place: a process that read its
// certificates at start keeps the old CA. The agent then trusts one CA while
// the mock LLM serves a certificate from the other, and the first model call
// of the next agent pod fails.
func ensureStackCA(t *testing.T, caPEM []byte, pool *x509.CertPool, extra []caServer) {
	t.Helper()
	servers := append([]caServer{
		{deploy: mockService, dns: mockDNS, port: mockAPIPort},
		{deploy: sessionsService, dns: sessionsDNS, port: sessionsAPIPort},
		{deploy: toolsService, dns: toolsDNS, port: toolsAPIPort},
	}, extra...)
	waitFor(t, 4*time.Minute, "every component to use this stack's CA", func() bool {
		fresh := true
		restart := func(deploy, why string) {
			t.Logf("restarting %s: %s", deploy, why)
			kubectl(t, "-n", systemNamespace, "rollout", "restart", "deploy/"+deploy)
			waitRolledOut(t, deploy)
			fresh = false
		}
		for _, s := range servers {
			if why := s.check(t, pool); why != "" {
				restart(s.deploy, why)
			}
		}
		if why := agentCAStale(t, caPEM); why != "" {
			restart(agentDeployment, why)
		}
		return fresh
	})
}

// agentCAStale is why the agent process may hold a CA other than caPEM, or
// "". kubelet's atomic writer changes a Secret volume by pointing its ..data
// symlink at a new directory, so the symlink's mtime is when the content last
// changed. A process that started after that can only have read the content
// mounted now, whenever it read it.
func agentCAStale(t *testing.T, caPEM []byte) string {
	t.Helper()
	pid := containerPID(t, agentDeployment)
	root := "/proc/" + pid + "/root"
	if got := nodeExec(t, "cat", root+agentCAFile); strings.TrimSpace(got) != strings.TrimSpace(string(caPEM)) {
		return "it mounts another stack's CA"
	}
	dataDir := root + agentCAFile[:strings.LastIndex(agentCAFile, "/")] + "/..data"
	out := strings.Fields(nodeExec(t, "sh", "-c", "stat -c %.9Y "+dataDir+"; cut -d' ' -f1 /proc/uptime; date +%s.%N; cut -d')' -f2 /proc/"+pid+"/stat"))
	// out: ..data mtime, uptime, now, then /proc/<pid>/stat from its state
	// field (field 3), so its starttime (field 22) is out[3+19].
	if len(out) < 23 {
		t.Fatalf("reading the agent's CA mount and start time: %v", out)
	}
	num := func(s string) float64 {
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			t.Fatalf("reading the agent's CA mount and start time: %q in %v", s, out)
		}
		return v
	}
	changed, uptime, now := num(out[0]), num(out[1]), num(out[2])
	// starttime is in clock ticks since boot; Linux reports them at 100 Hz.
	started := now - uptime + num(out[22])/100
	if changed >= started {
		return fmt.Sprintf("its CA mount changed %.2fs after the process started", changed-started)
	}
	return ""
}

func waitRolledOut(t *testing.T, name string) {
	t.Helper()
	var last appsv1.DeploymentStatus
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 5*time.Minute, true, func(ctx context.Context) (bool, error) {
		d := &appsv1.Deployment{}
		if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: name}, d); err != nil {
			return false, client.IgnoreNotFound(err)
		}
		last = d.Status
		want := *d.Spec.Replicas
		return d.Status.ObservedGeneration >= d.Generation && d.Status.Replicas == want && d.Status.UpdatedReplicas == want && d.Status.AvailableReplicas == want, nil
	})
	if err != nil {
		logs, _ := kubectlE("-n", systemNamespace, "logs", "deploy/"+name, "--all-containers", "--tail=40")
		desc, _ := kubectlE("-n", systemNamespace, "describe", "pods", "-l", "app.kubernetes.io/name="+name)
		t.Fatalf("%s did not roll out (last status %+v): %v\n%s\n%s", name, last, err, logs, tail(desc, 40))
	}
}

func scaleAgent(t *testing.T, replicas int) {
	t.Helper()
	if _, err := kubectlE("-n", systemNamespace, "scale", "deploy/"+agentDeployment, fmt.Sprintf("--replicas=%d", replicas)); err != nil {
		t.Fatal(err)
	}
	waitRolledOut(t, agentDeployment)
}

// grantOperatorVisibility lets the operator group read pod logs everywhere:
// the transcript visibility check (harness §5.5) lets a human read a session
// only when they could read the pods it read. kaddie-operator grants nothing
// on target resources.
func grantOperatorVisibility(t *testing.T) {
	t.Helper()
	crb := &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: "kaddie-e2e-operators-view"},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: "view"},
		Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "Group", Name: operatorGroup}},
	}
	apply(t, crb)
	t.Cleanup(func() { deleteIfPresent(t, crb) })
}

func tail(s string, lines int) string {
	parts := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(parts) > lines {
		parts = parts[len(parts)-lines:]
	}
	return strings.Join(parts, "\n")
}

func (s *agentStack) dumpDiagnostics(t *testing.T) {
	t.Helper()
	for _, d := range []string{agentDeployment, toolsService, sessionsService, mockService} {
		logs, err := kubectlE("-n", systemNamespace, "logs", "deploy/"+d, "--all-containers", "--tail=40")
		t.Logf("--- %s logs (err %v)\n%s", d, err, logs)
	}
	t.Logf("--- mock LLM: %d requests recorded", len(s.mock.stateE().Requests))
}

// --- the human API ---------------------------------------------------------

// operatorAssertion is the Kaddie-Assertion kaddie-ui would send for a person
// signed in through the mock OIDC issuer: the API server's own
// SelfSubjectReview of their token (HT15).
func operatorAssertion(t *testing.T) string {
	t.Helper()
	return assertionFor(t, operatorEmail, strings.TrimPrefix(operatorGroup, "oidc:"))
}

// assertionFor is the identity assertion kaddie-ui sends for an OIDC user, as
// the API server authenticates them.
func assertionFor(t *testing.T, email string, groups ...string) string {
	t.Helper()
	cs, err := kubernetes.NewForConfig(tokenConfig(oidcToken(t, email, groups...)))
	if err != nil {
		t.Fatal(err)
	}
	review, err := cs.AuthenticationV1().SelfSubjectReviews().Create(ctx, &authenticationv1.SelfSubjectReview{}, metav1.CreateOptions{})
	if err != nil {
		t.Fatalf("SelfSubjectReview: %v", err)
	}
	info := review.Status.UserInfo
	extra := map[string][]string{}
	for k, v := range info.Extra {
		extra[k] = v
	}
	a, err := authn.EncodeAssertion(authn.Identity{Username: info.Username, UID: info.UID, Groups: info.Groups, Extra: extra})
	if err != nil {
		t.Fatal(err)
	}
	return a
}

// do calls a human route as kaddie-ui acting for the operator.
func (s *agentStack) do(t *testing.T, method, path string, body any) (int, []byte) {
	t.Helper()
	return s.doAs(t, operatorAssertion(t), method, path, body)
}

// doAs calls a human route as kaddie-ui sending the given identity assertion.
func (s *agentStack) doAs(t *testing.T, assertion, method, path string, body any) (int, []byte) {
	t.Helper()
	var r io.Reader
	if body != nil {
		b, _ := json.Marshal(body)
		r = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, "https://"+s.sessionsAPI+path, r)
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer "+audienceToken(t, "kaddie-ui", "kaddie-sessions"))
	req.Header.Set(authn.AssertionHeader, assertion)
	res, err := s.httpc.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

// postUntilLeaderElected POSTs, retrying every 2s for up to 90s while sessions
// answers 503 because it has not yet elected a leader.
func (s *agentStack) postUntilLeaderElected(t *testing.T, path string, body any) (int, []byte) {
	t.Helper()
	for deadline := time.Now().Add(90 * time.Second); ; time.Sleep(2 * time.Second) {
		code, resp := s.doAs(t, operatorAssertion(t), "POST", path, body)
		if code != http.StatusServiceUnavailable || time.Now().After(deadline) {
			return code, resp
		}
	}
}

// startSession is what kaddie-ui's "new session" does: StartSession with the
// person's first message. The run it queues is the one the agent claims.
func (s *agentStack) startSession(t *testing.T, message string) (sessionID, runID string) {
	t.Helper()
	clientID := fmt.Sprintf("e2e-%d", time.Now().UnixNano())
	code, body := s.postUntilLeaderElected(t, "/v1/sessions", map[string]string{"message": message, "clientRequestId": clientID})
	if code != http.StatusCreated {
		t.Fatalf("StartSession: %d %s", code, body)
	}
	var out struct{ SessionID, RunID string }
	if err := json.Unmarshal(body, &out); err != nil || out.SessionID == "" || out.RunID == "" {
		t.Fatalf("StartSession response %s: %v", body, err)
	}
	return out.SessionID, out.RunID
}

type sessionView struct {
	Summary session.Summary
	Records []session.Record
	Raw     string // the response bodies, for substring checks
}

func (s *agentStack) fetch(t *testing.T, id string) sessionView {
	t.Helper()
	var v sessionView
	for from := uint64(0); ; {
		code, body := s.do(t, "GET", fmt.Sprintf("/v1/sessions/%s?fromSeq=%d&limit=1000", id, from), nil)
		if code != http.StatusOK {
			t.Fatalf("GetSession %s: %d %s", id, code, body)
		}
		var page struct {
			Summary session.Summary   `json:"summary"`
			Records []json.RawMessage `json:"records"`
			NextSeq uint64            `json:"nextSeq"`
			More    bool              `json:"more"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			t.Fatalf("GetSession %s: %v\n%s", id, err, body)
		}
		v.Summary = page.Summary
		v.Raw += string(body)
		for _, raw := range page.Records {
			var r session.Record
			if err := json.Unmarshal(raw, &r); err != nil {
				t.Fatalf("record %s: %v", raw, err)
			}
			v.Records = append(v.Records, r)
		}
		if !page.More {
			return v
		}
		from = page.NextSeq
	}
}

// waitRunEnded polls until the session has no current run and a last one.
func (s *agentStack) waitRunEnded(t *testing.T, id string, timeout time.Duration) sessionView {
	t.Helper()
	var v sessionView
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, timeout, true, func(context.Context) (bool, error) {
		v = s.fetch(t, id)
		return v.Summary.CurrentRun == nil && v.Summary.LastRun != nil, nil
	})
	if err != nil {
		cur, _ := json.Marshal(v.Summary.CurrentRun)
		t.Fatalf("session %s: the run did not end within %s (currentRun %s, %d records)", id, timeout, cur, len(v.Records))
	}
	// GetSession reads the summary after the records, so the answer that first
	// says the run ended may lack the run's last records.
	return s.fetch(t, id)
}

// of returns the records of one type, in order.
func (v sessionView) of(typ string) []session.Record {
	var out []session.Record
	for _, r := range v.Records {
		if r.Type == typ {
			out = append(out, r)
		}
	}
	return out
}

func dataOf[T any](t *testing.T, r session.Record) T {
	t.Helper()
	var d T
	if err := json.Unmarshal(r.Data, &d); err != nil {
		t.Fatalf("%s record %d: %v\n%s", r.Type, r.Seq, err, r.Data)
	}
	return d
}

// --- the mock LLM ----------------------------------------------------------

type mockToolUse struct {
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

type mockStep struct {
	Text     string        `json:"text,omitempty"`
	ToolUses []mockToolUse `json:"toolUses,omitempty"`
	DelayMs  int           `json:"delayMs,omitempty"`
	Usage    *mockUsage    `json:"usage,omitempty"`
	Echo     *mockEcho     `json:"echo,omitempty"`
}

type mockUsage struct {
	InputTokens  int `json:"inputTokens"`
	OutputTokens int `json:"outputTokens"`
}

// mockEcho is the excerpt of the request that the step repeats where its text
// or a tool input says {{echo}}.
type mockEcho struct {
	From  string `json:"from"`
	After string `json:"after"`
	Runes int    `json:"runes"`
}

type mockState struct {
	Served    int `json:"served"`
	Remaining int `json:"remaining"`
	Requests  []struct {
		N    int             `json:"n"`
		Body json.RawMessage `json:"body"`
	} `json:"requests"`
}

type mockLLM struct{ base string }

func textStep(text string) mockStep { return mockStep{Text: text} }

// callStep is an assistant message that calls tools, each with a fixed ID.
func callStep(text string, uses ...mockToolUse) mockStep { return mockStep{Text: text, ToolUses: uses} }

func use(id, name string, args any) mockToolUse {
	b, err := json.Marshal(args)
	if err != nil {
		panic(err)
	}
	return mockToolUse{ID: id, Name: name, Input: b}
}

// push replaces the script and clears what the mock recorded.
func (m mockLLM) push(t *testing.T, steps ...mockStep) {
	t.Helper()
	m.put(t, "/admin/script", map[string]any{"steps": steps})
}

func (m mockLLM) put(t *testing.T, path string, body any) {
	t.Helper()
	b, err := json.Marshal(body)
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodPut, m.base+path, bytes.NewReader(b))
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("PUT %s to the mock: %v", path, err)
	}
	defer res.Body.Close()
	if res.StatusCode != http.StatusNoContent {
		msg, _ := io.ReadAll(res.Body)
		t.Fatalf("PUT %s to the mock: %d %s", path, res.StatusCode, msg)
	}
}

func (m mockLLM) stateE() mockState {
	var st mockState
	res, err := http.Get(m.base + "/admin/requests")
	if err != nil {
		return st
	}
	defer res.Body.Close()
	_ = json.NewDecoder(res.Body).Decode(&st)
	return st
}

func (m mockLLM) state(t *testing.T) mockState {
	t.Helper()
	res, err := http.Get(m.base + "/admin/requests")
	if err != nil {
		t.Fatalf("reading the mock's requests: %v", err)
	}
	defer res.Body.Close()
	var st mockState
	if err := json.NewDecoder(res.Body).Decode(&st); err != nil {
		t.Fatal(err)
	}
	return st
}

// bodies is every request body the mock received, re-encoded without HTML
// escaping: the SDK writes < as <, so a redaction tag would not match.
func (st mockState) bodies() []string {
	out := make([]string, len(st.Requests))
	for i, r := range st.Requests {
		var v any
		if json.Unmarshal(r.Body, &v) != nil {
			out[i] = string(r.Body)
			continue
		}
		var b bytes.Buffer
		enc := json.NewEncoder(&b)
		enc.SetEscapeHTML(false)
		if enc.Encode(v) != nil {
			out[i] = string(r.Body)
			continue
		}
		out[i] = b.String()
	}
	return out
}
