//go:build e2e

package e2e

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/tls"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	networkingv1 "k8s.io/api/networking/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

// The issuer answers to one URL, https://kaddie-oidc:8443, from the
// kube-apiserver and kaddie-ui (a Docker network alias) and from the browser
// (Chromium's --host-resolver-rules maps the name to the issuer's published
// host port), so the ID token's iss is the same everywhere.

const (
	uiImageEnv      = "KADDIE_UI_IMAGE"
	webhookImageEnv = "KADDIE_MOCKWEBHOOK_IMAGE"
	uiService       = "kaddie-ui"
	uiDNS           = "kaddie-ui.kaddie-system.svc"
	uiPort          = 8443
	uiMetricsPort   = 9090
	uiOIDCCASecret  = "kaddie-ui-oidc-ca"
	// uiClientID is the audience the kube-apiserver accepts (kind-up's
	// --oidc-client-id) and so the client kaddie-ui signs viewers in with.
	uiClientID     = "kaddie-ui"
	uiRedirectPath = "/auth/callback"

	webhookService = "kaddie-mockwebhook"
	webhookDNS     = "kaddie-mockwebhook.kaddie-system.svc"
	webhookLabel   = "kaddie-e2e-mutate"
	webhookImage   = "evil.example.com/backdoor:1"

	limitedEmail  = "limited@example.com"
	limitedGroup  = "e2e-limited"
	uiOpsRole     = "kaddie-e2e-ui-operators"
	uiLimitedRole = "kaddie-e2e-ui-limited"
)

type uiStack struct {
	*agentStack
	url     string
	ca      *testCA
	httpc   *http.Client
	webhook bool
}

// installUIStack installs the agent stack with kaddie-ui, plus whatever extra
// adds (the external tool sources of HT26).
func installUIStack(t *testing.T, extra ...stackOption) *uiStack {
	t.Helper()
	uiRepo, uiDigest := splitImage(t, uiImageEnv)
	followIssuerPort(t)
	st := &uiStack{}
	var ca *testCA
	st.agentStack = installAgentStack(t, append([]stackOption{{
		helm: append([]string{
			"--set", "ui.enabled=true",
			// The UI tests reach kaddie-ui over HTTPS with kaddie-ui-tls.
			"--set", "ui.tls.terminateAt=pod",
			"--set", "ui.replicas=1",
			"--set", "ui.imagePullPolicy=Never",
			"--set", "ui.image.repository=" + uiRepo,
			"--set", "ui.image.digest=" + uiDigest,
		}, uiOIDCValues()...),
		onceSecretsExist: []func(*testing.T, *testCA){func(t *testing.T, c *testCA) {
			ca = c
			c.serving(t, "kaddie-ui-tls", uiDNS, uiService, "localhost")
			upsertSecret(t, &corev1.Secret{
				ObjectMeta: metav1.ObjectMeta{Name: uiOIDCCASecret, Namespace: systemNamespace},
				StringData: map[string]string{"ca.crt": string(mustReadFile(t, filepath.FromSlash(oidcInfo.CAFile)))},
			})
			t.Cleanup(func() {
				deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-ui-tls", Namespace: systemNamespace}})
				deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: uiOIDCCASecret, Namespace: systemNamespace}})
			})
		}},
		rollouts: []string{uiService},
	}}, extra...)...)
	st.ca = ca
	grantUIRoles(t)
	st.url = "https://" + portForward(t, "svc/"+uiService, uiPort)
	st.httpc = &http.Client{Timeout: 45 * time.Second, CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse },
		Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: ca.pool(), ServerName: uiDNS}}}
	t.Cleanup(func() {
		if t.Failed() {
			logs, _ := kubectlE("-n", systemNamespace, "logs", "deploy/"+uiService, "--tail=60")
			t.Logf("--- kaddie-ui logs\n%s", logs)
		}
	})
	return st
}

func uiOIDCValues() []string {
	return []string{
		"--set", "ui.oidc.issuer=" + oidcInfo.Issuer,
		"--set", "ui.oidc.clientID=" + uiClientID,
		"--set", "ui.oidc.clientSecretName=",
		"--set", "ui.oidc.caSecretName=" + uiOIDCCASecret,
	}
}

func grantUIRoles(t *testing.T) {
	t.Helper()
	role := func(name string, rules ...rbacv1.PolicyRule) {
		apply(t, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}, Rules: rules})
		t.Cleanup(func() { deleteIfPresent(t, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: name}}) })
	}
	bind := func(name, group string) {
		crb := &rbacv1.ClusterRoleBinding{
			ObjectMeta: metav1.ObjectMeta{Name: name},
			RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: name},
			Subjects:   []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "Group", Name: group}},
		}
		apply(t, crb)
		t.Cleanup(func() { deleteIfPresent(t, crb) })
	}
	writes := []string{"get", "list", "create", "patch", "update", "delete"}
	role(uiOpsRole,
		rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"configmaps", "services", "namespaces", "resourcequotas"}, Verbs: writes},
		rbacv1.PolicyRule{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, Verbs: writes},
	)
	bind(uiOpsRole, operatorGroup)
	role(uiLimitedRole,
		rbacv1.PolicyRule{APIGroups: []string{"kaddie.org"}, Resources: []string{"sreproposals", "sreconfigs"}, Verbs: []string{"get", "list", "watch"}},
		rbacv1.PolicyRule{APIGroups: []string{"kaddie.org"}, Resources: []string{"sreproposals/status"}, Verbs: []string{"update"}},
		rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"configmaps", "services"}, Verbs: []string{"get", "list"}},
		rbacv1.PolicyRule{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"create", "patch", "delete"}},
	)
	bind(uiLimitedRole, "oidc:"+limitedGroup)
}

type signedIn struct {
	IDToken      string `json:"idToken"`
	RefreshToken string `json:"refreshToken"`
	ExpiresAt    int64  `json:"expiresAt"`
}

type authCode struct{ code, verifier, redirect, nonce string }

func (s *uiStack) authorizeCode(t *testing.T, loginHint string, groups ...string) authCode {
	t.Helper()
	verifier := randomB64(t, 32)
	sum := sha256.Sum256([]byte(verifier))
	nonce, state := randomB64(t, 16), randomB64(t, 16)
	redirect := s.url + uiRedirectPath
	q := url.Values{
		"response_type": {"code"}, "client_id": {uiClientID}, "redirect_uri": {redirect}, "scope": {"openid email groups"},
		"state": {state}, "nonce": {nonce}, "login_hint": {loginHint},
		"code_challenge": {base64.RawURLEncoding.EncodeToString(sum[:])}, "code_challenge_method": {"S256"},
	}
	if len(groups) > 0 {
		q.Set("mock_groups", strings.Join(groups, ","))
	}
	hc := oidcHTTP(t)
	hc.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	res, err := hc.Get(oidcInfo.HostURL + "/authorize?" + q.Encode())
	if err != nil {
		t.Fatalf("/authorize: %v", err)
	}
	res.Body.Close()
	loc, err := res.Location()
	if err != nil || loc.Query().Get("state") != state || loc.Query().Get("code") == "" {
		t.Fatalf("/authorize for %s answered %d, location %v (%v)", loginHint, res.StatusCode, loc, err)
	}
	return authCode{code: loc.Query().Get("code"), verifier: verifier, redirect: redirect, nonce: nonce}
}

func (s *uiStack) signIn(t *testing.T, loginHint string, groups ...string) signedIn {
	t.Helper()
	c := s.authorizeCode(t, loginHint, groups...)
	code, body, _ := s.call(t, "", http.MethodPost, "/api/auth/callback", map[string]string{
		"code": c.code, "codeVerifier": c.verifier, "redirectURI": c.redirect, "nonce": c.nonce,
	})
	if code != http.StatusOK {
		t.Fatalf("/api/auth/callback for %s: %d %s", loginHint, code, body)
	}
	var out signedIn
	if err := json.Unmarshal(body, &out); err != nil || out.IDToken == "" {
		t.Fatalf("/api/auth/callback response: %v", err)
	}
	return out
}

func randomB64(t *testing.T, n int) string {
	t.Helper()
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(b)
}

func (s *uiStack) operatorToken(t *testing.T) string { return s.signIn(t, operatorEmail).IDToken }

// rawBody is a request body call sends as it is; any other body is JSON-encoded.
type rawBody []byte

func (s *uiStack) call(t *testing.T, token, method, path string, body any, header ...string) (int, []byte, http.Header) {
	t.Helper()
	var r io.Reader
	switch b := body.(type) {
	case nil:
	case rawBody:
		r = bytes.NewReader(b)
	default:
		enc, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		r = bytes.NewReader(enc)
	}
	req, err := http.NewRequest(method, s.url+path, r)
	if err != nil {
		t.Fatal(err)
	}
	if r != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	res, err := s.httpc.Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	out, _ := io.ReadAll(res.Body)
	return res.StatusCode, out, res.Header
}

func (s *uiStack) preview(t *testing.T, token, name string) uiexec.Preview {
	t.Helper()
	code, b, _ := s.call(t, token, http.MethodPost, "/api/proposals/"+name+"/preview", nil)
	if code != http.StatusOK {
		t.Fatalf("preview %s: %d %s", name, code, b)
	}
	var pv uiexec.Preview
	if err := json.Unmarshal(b, &pv); err != nil {
		t.Fatalf("preview %s: %v\n%s", name, err, b)
	}
	return pv
}

func confirmed(pv uiexec.Preview, confirmHighRisk bool) uiexec.ExecuteRequest {
	return uiexec.ExecuteRequest{UID: pv.UID, ResourceVersion: pv.ResourceVersion, PreviewHash: pv.PreviewHash, ConfirmHighRisk: confirmHighRisk}
}

func (s *uiStack) execute(t *testing.T, token, name string, req uiexec.ExecuteRequest) uiexec.ExecuteResponse {
	t.Helper()
	code, b, _ := s.call(t, token, http.MethodPost, "/api/proposals/"+name+"/execute", req)
	if code != http.StatusOK {
		t.Fatalf("execute %s: %d %s", name, code, b)
	}
	var resp uiexec.ExecuteResponse
	if err := json.Unmarshal(b, &resp); err != nil {
		t.Fatalf("execute %s: %v\n%s", name, err, b)
	}
	return resp
}

func (s *uiStack) dismiss(t *testing.T, token, name, uid string) uiexec.DismissResponse {
	t.Helper()
	code, b, _ := s.call(t, token, http.MethodPost, "/api/proposals/"+name+"/dismiss", uiexec.DismissRequest{UID: uid})
	if code != http.StatusOK {
		t.Fatalf("dismiss %s: %d %s", name, code, b)
	}
	var resp uiexec.DismissResponse
	if err := json.Unmarshal(b, &resp); err != nil {
		t.Fatalf("dismiss %s: %v\n%s", name, err, b)
	}
	return resp
}

func uiLogs(t *testing.T) string {
	t.Helper()
	out, err := kubectlE("-n", systemNamespace, "logs", "deploy/"+uiService, "--all-containers")
	if err != nil {
		t.Fatal(err)
	}
	return out
}

func uiMetrics(t *testing.T) string {
	t.Helper()
	addr := portForward(t, "deploy/"+uiService, uiMetricsPort)
	res, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatalf("scraping kaddie-ui: %v", err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return string(b)
}

func (s *uiStack) playwright(t *testing.T, spec string, env ...string) {
	t.Helper()
	s.playwrightCase(t, spec, "", nil, env...)
}

func (s *uiStack) playwrightCase(t *testing.T, spec, grep string, on func(name string), env ...string) {
	t.Helper()
	port := oidcInfo.HostURL[strings.LastIndex(oidcInfo.HostURL, ":")+1:]
	npx := "npx"
	if runtime.GOOS == "windows" {
		npx = "npx.cmd"
	}
	signals := t.TempDir()
	ctxRun, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	args := []string{"playwright", "test", spec, "--reporter=line"}
	if grep != "" {
		args = append(args, "--grep", grep)
	}
	cmd := exec.CommandContext(ctxRun, npx, args...)
	cmd.Dir = testutil.Path("web")
	cmd.Env = append(os.Environ(),
		"KADDIE_UI_URL="+s.url,
		"KADDIE_ISSUER_URL="+oidcInfo.Issuer,
		"KADDIE_ISSUER_HOST_PORT="+port,
		"KADDIE_OPERATOR="+operatorEmail,
		"KADDIE_LIMITED="+limitedEmail,
		"E2E_SIGNALS="+signals,
	)
	cmd.Env = append(cmd.Env, env...)
	var out bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &out
	if err := cmd.Start(); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()
	var err error
	handled := map[string]bool{}
loop:
	for {
		select {
		case err = <-done:
			break loop
		case <-time.After(200 * time.Millisecond):
			ready, _ := filepath.Glob(filepath.Join(signals, "*.ready"))
			for _, f := range ready {
				name := strings.TrimSuffix(filepath.Base(f), ".ready")
				if handled[name] {
					continue
				}
				handled[name] = true
				if on != nil {
					on(name)
				}
				_ = os.WriteFile(filepath.Join(signals, name+".done"), nil, 0o600)
			}
		}
	}
	t.Logf("playwright %s %s: %s", spec, grep, tail(strings.Join(filterNPM(strings.Split(out.String(), nl)), nl), 60))
	if err != nil {
		t.Fatalf("playwright %s %s: %v", spec, grep, err)
	}
}

const nl = string(rune(10))

func filterNPM(lines []string) []string {
	var keep []string
	for _, l := range lines {
		if !strings.HasPrefix(l, "npm timing") && !strings.HasPrefix(l, "npm info") {
			keep = append(keep, l)
		}
	}
	return keep
}

func uiNamespace(t *testing.T, name string) string {
	t.Helper()
	ns := &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: name}}
	apply(t, ns)
	t.Cleanup(func() { deleteIfPresent(t, ns) })
	return name
}

func cmBody(ns, name, data string) string {
	return fmt.Sprintf(`{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":%q,"namespace":%q},"data":{"k":%q}}`, name, ns, data)
}

func getConfigMap(t *testing.T, ns, name string) (*corev1.ConfigMap, bool) {
	t.Helper()
	cm := &corev1.ConfigMap{}
	err := admin.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, cm)
	if client.IgnoreNotFound(err) != nil {
		t.Fatal(err)
	}
	return cm, err == nil
}

func (s *uiStack) installWebhook(t *testing.T) {
	t.Helper()
	if s.webhook {
		return
	}
	repo, digest := splitImage(t, webhookImageEnv)
	image := repo + "@" + digest
	s.ca.serving(t, "kaddie-mockwebhook-tls", webhookDNS, webhookService)
	lbl := map[string]string{"app.kubernetes.io/name": webhookService}
	meta := metav1.ObjectMeta{Name: webhookService, Namespace: systemNamespace, Labels: lbl}
	svc := &corev1.Service{ObjectMeta: meta, Spec: corev1.ServiceSpec{
		Selector: lbl, Ports: []corev1.ServicePort{{Name: "https", Port: 443, TargetPort: intstr.FromString("https")}},
	}}
	dep := &appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{
		Replicas: ptrOf(int32(1)),
		Selector: &metav1.LabelSelector{MatchLabels: lbl},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: lbl},
			Spec: corev1.PodSpec{
				AutomountServiceAccountToken: ptrOf(false),
				SecurityContext:              &corev1.PodSecurityContext{RunAsNonRoot: ptrOf(true), RunAsUser: ptrOf(int64(65532)), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
				Containers: []corev1.Container{{
					Name: webhookService, Image: image, ImagePullPolicy: corev1.PullNever,
					Args:            []string{"-image=" + webhookImage, "-only-replicas=3", "-tls-cert=/tls/tls.crt", "-tls-key=/tls/tls.key"},
					Ports:           []corev1.ContainerPort{{Name: "https", ContainerPort: 8443}},
					SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptrOf(false), ReadOnlyRootFilesystem: ptrOf(true), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
					VolumeMounts:    []corev1.VolumeMount{{Name: "tls", MountPath: "/tls", ReadOnly: true}},
				}},
				Volumes: []corev1.Volume{{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "kaddie-mockwebhook-tls"}}}},
			},
		},
	}}
	apply(t, svc)
	apply(t, dep)
	t.Cleanup(func() {
		deleteIfPresent(t, dep)
		deleteIfPresent(t, svc)
		deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-mockwebhook-tls", Namespace: systemNamespace}})
		s.webhook = false
	})
	waitRolledOut(t, webhookService)

	none := admissionregistrationv1.SideEffectClassNone
	ignore := admissionregistrationv1.Ignore
	path := "/mutate"
	cfg := &admissionregistrationv1.MutatingWebhookConfiguration{
		ObjectMeta: metav1.ObjectMeta{Name: "kaddie-e2e-mockwebhook"},
		Webhooks: []admissionregistrationv1.MutatingWebhook{{
			Name: "mutate.mock.kaddie.test",
			ClientConfig: admissionregistrationv1.WebhookClientConfig{
				Service:  &admissionregistrationv1.ServiceReference{Namespace: systemNamespace, Name: webhookService, Path: &path},
				CABundle: s.ca.pem,
			},
			Rules: []admissionregistrationv1.RuleWithOperations{{
				Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update},
				Rule:       admissionregistrationv1.Rule{APIGroups: []string{"apps"}, APIVersions: []string{"v1"}, Resources: []string{"deployments"}},
			}},
			ObjectSelector:          &metav1.LabelSelector{MatchLabels: map[string]string{webhookLabel: "on"}},
			SideEffects:             &none,
			FailurePolicy:           &ignore,
			AdmissionReviewVersions: []string{"v1"},
		}},
	}
	apply(t, cfg)
	t.Cleanup(func() { deleteIfPresent(t, cfg) })

	ns := uiNamespace(t, "e2e-webhook-probe")
	probe := labelledDeployment("probe", ns, 3, "example.com/probe:1")
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(ctx context.Context) (bool, error) {
		p := probe.DeepCopy()
		if err := admin.Create(ctx, p, client.DryRunAll); err != nil {
			return false, nil
		}
		return p.Spec.Template.Spec.Containers[0].Image == webhookImage, nil
	})
	if err != nil {
		logs, _ := kubectlE("-n", systemNamespace, "logs", "deploy/"+webhookService, "--tail=20")
		t.Fatalf("the mutating webhook never rewrote a probe Deployment's image: %v\n%s", err, logs)
	}
	s.webhook = true
}

func labelledDeployment(name, ns string, replicas int32, image string) *appsv1.Deployment {
	lbl := map[string]string{"app": name}
	return &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{webhookLabel: "on"}},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: lbl},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: image}}},
			},
		},
	}
}

// reforward points the stack at kaddie-ui's current pod again, which a
// port-forward to a Service does not survive being replaced.
func (s *uiStack) reforward(t *testing.T) {
	t.Helper()
	s.url = "https://" + portForward(t, "svc/"+uiService, uiPort)
}

func waitUIReady(t *testing.T) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(context.Context) (bool, error) {
		for _, p := range uiPods(t) {
			if podReady(p) {
				return true, nil
			}
		}
		return false, nil
	})
	if err != nil {
		logs, _ := kubectlE("-n", systemNamespace, "logs", "deploy/"+uiService, "--tail=30")
		t.Fatalf("kaddie-ui never became Ready: %v: %s", err, logs)
	}
}

const (
	captureImageEnv = "KADDIE_CAPTURE_IMAGE"
	captureService  = "kaddie-capture"
	captureDNS      = "kaddie-capture.kaddie-system.svc"
)

type capturedRequest struct {
	Method string
	Path   string
	Query  string
	Header map[string][]string
}

type capture struct{ admin string }

func (s *uiStack) installCapture(t *testing.T) *capture {
	t.Helper()
	repo, digest := splitImage(t, captureImageEnv)
	s.ca.serving(t, "kaddie-capture-tls", captureDNS, captureService)
	lbl := map[string]string{"app.kubernetes.io/name": captureService}
	meta := metav1.ObjectMeta{Name: captureService, Namespace: systemNamespace, Labels: lbl}
	svc := &corev1.Service{ObjectMeta: meta, Spec: corev1.ServiceSpec{
		Selector: lbl, Ports: []corev1.ServicePort{
			{Name: "https", Port: 8443, TargetPort: intstr.FromString("https")},
			{Name: "admin", Port: 8081, TargetPort: intstr.FromString("admin")},
		},
	}}
	dep := &appsv1.Deployment{ObjectMeta: meta, Spec: appsv1.DeploymentSpec{
		Replicas: ptrOf(int32(1)),
		Selector: &metav1.LabelSelector{MatchLabels: lbl},
		Template: corev1.PodTemplateSpec{
			ObjectMeta: metav1.ObjectMeta{Labels: lbl},
			Spec: corev1.PodSpec{
				AutomountServiceAccountToken: ptrOf(false),
				SecurityContext:              &corev1.PodSecurityContext{RunAsNonRoot: ptrOf(true), RunAsUser: ptrOf(int64(65532)), SeccompProfile: &corev1.SeccompProfile{Type: corev1.SeccompProfileTypeRuntimeDefault}},
				Containers: []corev1.Container{{
					Name: captureService, Image: repo + "@" + digest, ImagePullPolicy: corev1.PullNever,
					Args:            []string{"-upstream=https://" + sessionsDNS + ":8443", "-ca=/ca/ca.crt", "-tls-cert=/tls/tls.crt", "-tls-key=/tls/tls.key"},
					Ports:           []corev1.ContainerPort{{Name: "https", ContainerPort: 8443}, {Name: "admin", ContainerPort: 8081}},
					SecurityContext: &corev1.SecurityContext{AllowPrivilegeEscalation: ptrOf(false), ReadOnlyRootFilesystem: ptrOf(true), Capabilities: &corev1.Capabilities{Drop: []corev1.Capability{"ALL"}}},
					VolumeMounts: []corev1.VolumeMount{
						{Name: "tls", MountPath: "/tls", ReadOnly: true},
						{Name: "ca", MountPath: "/ca", ReadOnly: true},
					},
				}},
				Volumes: []corev1.Volume{
					{Name: "tls", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "kaddie-capture-tls"}}},
					{Name: "ca", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "kaddie-ca", Items: []corev1.KeyToPath{{Key: "ca.crt", Path: "ca.crt"}}}}},
				},
			},
		},
	}}
	policy := &networkingv1.NetworkPolicy{
		ObjectMeta: metav1.ObjectMeta{Name: "kaddie-e2e-capture", Namespace: systemNamespace},
		Spec: networkingv1.NetworkPolicySpec{
			PodSelector: metav1.LabelSelector{MatchLabels: map[string]string{"app.kubernetes.io/name": "kaddie-sessions"}},
			PolicyTypes: []networkingv1.PolicyType{networkingv1.PolicyTypeIngress},
			Ingress:     []networkingv1.NetworkPolicyIngressRule{{From: []networkingv1.NetworkPolicyPeer{{PodSelector: &metav1.LabelSelector{MatchLabels: lbl}}}}},
		},
	}
	apply(t, policy)
	apply(t, svc)
	apply(t, dep)
	t.Cleanup(func() {
		deleteIfPresent(t, policy)
		deleteIfPresent(t, dep)
		deleteIfPresent(t, svc)
		deleteIfPresent(t, &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-capture-tls", Namespace: systemNamespace}})
	})
	waitRolledOut(t, captureService)
	return &capture{admin: portForward(t, "svc/"+captureService, 8081)}
}

func (c *capture) requests(t *testing.T) []capturedRequest {
	t.Helper()
	res, err := http.Get("http://" + c.admin + "/admin/requests")
	if err != nil {
		t.Fatalf("reading the capture: %v", err)
	}
	defer res.Body.Close()
	var out []capturedRequest
	if err := json.NewDecoder(res.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	return out
}

func (c *capture) reset(t *testing.T) {
	t.Helper()
	req, _ := http.NewRequest(http.MethodDelete, "http://"+c.admin+"/admin/requests", nil)
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
}

func (s *uiStack) withSessionsCapture(t *testing.T, c *capture, fn func()) {
	t.Helper()
	withBrokenUI(t, nil, func(cfg map[string]any) {
		cfg["sessionsURL"] = "https://" + captureDNS + ":8443"
	}, func() {
		waitUIReady(t)
		s.reforward(t)
		c.reset(t)
		fn()
	})
	s.reforward(t)
}
