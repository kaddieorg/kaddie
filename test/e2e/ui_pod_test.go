//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"k8s.io/client-go/kubernetes"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"
)

const uiSA = "system:serviceaccount:" + systemNamespace + ":kaddie-ui"

func uiPods(t *testing.T) []corev1.Pod {
	t.Helper()
	list := &corev1.PodList{}
	if err := admin.List(ctx, list, client.InNamespace(systemNamespace), client.MatchingLabels{"app.kubernetes.io/name": uiService}); err != nil {
		t.Fatal(err)
	}
	return list.Items
}

func podReady(p corev1.Pod) bool {
	for _, c := range p.Status.Conditions {
		if c.Type == corev1.PodReady {
			return c.Status == corev1.ConditionTrue
		}
	}
	return false
}

func TestUT1_UT31_UIPodMountsAndStartupSelfCheck(t *testing.T) {
	st := installUIStack(t)

	t.Run("UT1 the pod mounts only the projected kaddie-sessions token", func(t *testing.T) {
		pods := uiPods(t)
		if len(pods) != 1 || !podReady(pods[0]) {
			t.Fatalf("kaddie-ui pods = %d, want one Ready pod", len(pods))
		}
		spec := pods[0].Spec
		if spec.AutomountServiceAccountToken == nil || *spec.AutomountServiceAccountToken {
			t.Error("the pod automounts its ServiceAccount token")
		}
		var tokens []string
		for _, v := range spec.Volumes {
			if v.Projected != nil {
				for _, src := range v.Projected.Sources {
					if src.ServiceAccountToken != nil {
						if src.ServiceAccountToken.Audience != "kaddie-sessions" || src.ServiceAccountToken.ExpirationSeconds == nil || *src.ServiceAccountToken.ExpirationSeconds > 3600 {
							t.Errorf("projected token %+v: want audience kaddie-sessions and expiry of an hour at most", src.ServiceAccountToken)
						}
						tokens = append(tokens, v.Name)
					}
				}
			}
			if strings.HasPrefix(v.Name, "kube-api-access") {
				t.Errorf("the pod has the automounted volume %s", v.Name)
			}
		}
		if len(tokens) != 1 {
			t.Errorf("the pod projects %d ServiceAccount tokens (%v), want 1", len(tokens), tokens)
		}
		for _, c := range spec.Containers {
			for _, m := range c.VolumeMounts {
				if m.MountPath == "/var/run/secrets/kubernetes.io/serviceaccount" {
					t.Errorf("container %s mounts the default ServiceAccount token path", c.Name)
				}
			}
		}

		tok := audienceToken(t, "kaddie-ui", "kaddie-sessions")
		cs, err := kubernetes.NewForConfig(tokenConfig(tok))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := cs.CoreV1().Namespaces().List(ctx, metav1.ListOptions{}); !apierrors.IsUnauthorized(err) {
			t.Errorf("the kube-apiserver answered the kaddie-sessions-audience token with %v, want Unauthorized", err)
		}

		// The defaults are what a ServiceAccount with no bindings gets; they
		// grow with the Kubernetes version.
		defaults := canIList(t, "system:serviceaccount:default:kaddie-e2e-unbound")
		for line := range canIList(t, uiSA) {
			if !defaults[line] {
				t.Errorf("can-i --list for kaddie-ui shows more than the Kubernetes defaults: %q", line)
			}
		}
		for _, c := range []struct{ group, resource, sub, verb string }{
			{"", "secrets", "", "get"}, {"", "pods", "", "list"}, {"", "pods", "exec", "create"}, {"", "configmaps", "", "update"},
			{"kaddie.org", "sreproposals", "", "list"}, {"kaddie.org", "sreproposals", "status", "update"}, {"kaddie.org", "sreconfigs", "", "get"},
			{"authentication.k8s.io", "tokenreviews", "", "create"}, {"", "serviceaccounts", "token", "create"},
		} {
			sar := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
				User:               uiSA,
				ResourceAttributes: &authorizationv1.ResourceAttributes{Group: c.group, Resource: c.resource, Subresource: c.sub, Verb: c.verb, Namespace: systemNamespace},
			}}
			if err := admin.Create(ctx, sar); err != nil {
				t.Fatal(err)
			}
			if sar.Status.Allowed {
				t.Errorf("kaddie-ui's ServiceAccount may %s %s/%s in kaddie-system", c.verb, c.resource, c.sub)
			}
		}
	})

	signed := st.signIn(t, operatorEmail)

	t.Run("UT31 a broken install never becomes Ready and the log names the problem", func(t *testing.T) {
		cases := []struct {
			name      string
			wantInLog string
			deploy    func(d *appsv1.Deployment)
			config    func(cfg map[string]any)
		}{
			{name: "unreachable issuer", wantInLog: "oidc-issuer",
				config: func(cfg map[string]any) { cfg["oidc"].(map[string]any)["issuer"] = "https://kaddie-oidc-gone:8443" }},
			{name: "missing client ID", wantInLog: "oidc.clientID",
				config: func(cfg map[string]any) { cfg["oidc"].(map[string]any)["clientID"] = "" }},
			{name: "missing kaddie-sessions token volume", wantInLog: "sessions-token",
				deploy: func(d *appsv1.Deployment) {
					d.Spec.Template.Spec.Volumes = removeVolume(d.Spec.Template.Spec.Volumes, "sessions-token")
					c := &d.Spec.Template.Spec.Containers[0]
					c.VolumeMounts = removeMount(c.VolumeMounts, "sessions-token")
				}},
			{name: "token with another audience", wantInLog: "sessions-token",
				deploy: func(d *appsv1.Deployment) {
					for _, v := range d.Spec.Template.Spec.Volumes {
						if v.Name == "sessions-token" {
							v.Projected.Sources[0].ServiceAccountToken.Audience = "some-other-service"
						}
					}
				}},
		}
		for _, c := range cases {
			t.Run(c.name, func(t *testing.T) {
				withBrokenUI(t, c.deploy, c.config, func() {
					waitLogContains(t, c.wantInLog)
					deadline := time.Now().Add(20 * time.Second)
					for time.Now().Before(deadline) {
						for _, p := range uiPods(t) {
							if podReady(p) {
								t.Fatalf("pod %s became Ready with a broken install", p.Name)
							}
						}
						time.Sleep(2 * time.Second)
					}
				})
			})
		}
	})

	t.Run("UT31 the pod serves while kaddie-sessions refuses its token, and says AssertionRejected", func(t *testing.T) {
		withBrokenUI(t, func(d *appsv1.Deployment) {
			for _, v := range d.Spec.Template.Spec.Volumes {
				if v.Name == "sessions-token" {
					v.Projected.Sources[0].ServiceAccountToken.Audience = "some-other-service"
				}
			}
		}, nil, func() {
			waitLogContains(t, "sessions-token")
			pod := uiPods(t)[0].Name
			addr := portForward(t, "pod/"+pod, uiPort)
			direct := &uiStack{agentStack: st.agentStack, url: "https://" + addr, ca: st.ca, httpc: st.httpc}
			tok := direct.operatorToken(t)

			code, body, _ := direct.call(t, tok, http.MethodGet, "/api/sessions", nil)
			var env struct {
				Error struct{ Code, Message string }
			}
			_ = json.Unmarshal(body, &env)
			if env.Error.Code != "AssertionRejected" || strings.Contains(string(body), tok) {
				t.Errorf("GET /api/sessions with a refused token = %d %s, want AssertionRejected", code, body)
			}
			if code, body, _ := direct.call(t, tok, http.MethodGet, "/api/k8s/apis/kaddie.org/v1alpha1/sreconfigs", nil); code != http.StatusOK {
				t.Errorf("a kube route failed beside the refused sessions token: %d %s", code, body)
			}
			if code, body, _ := direct.call(t, tok, http.MethodGet, "/api/whoami", nil); code != http.StatusOK {
				t.Errorf("whoami failed: %d %s", code, body)
			}
			if m := uiMetricsOfPod(t, pod); !strings.Contains(m, `kaddie_ui_auth_total{outcome="AssertionRejected"}`) {
				t.Errorf("kaddie_ui_auth_total has no AssertionRejected sample:\n%s", grepLines(m, "kaddie_ui_auth_total"))
			}
		})
	})

	t.Run("UT31 an issuer that goes away after startup refuses new sign-ins and keeps a signed-in viewer", func(t *testing.T) {
		st.reforward(t)
		code := st.authorizeCode(t, "operator@example.com")
		// The kube-apiserver has to have used the token while the issuer was up:
		// it keeps the issuer's keys from then on.
		if status, body, _ := st.call(t, signed.IDToken, http.MethodGet, "/api/whoami", nil); status != http.StatusOK {
			t.Fatalf("whoami before the outage = %d %s", status, body)
		}
		suspendIssuer(t)
		resumed := false
		resume := func() {
			if !resumed {
				resumed = true
				resumeIssuer(t)
			}
		}
		t.Cleanup(resume)
		status, body, _ := st.call(t, "", http.MethodPost, "/api/auth/callback", map[string]string{
			"code": code.code, "codeVerifier": code.verifier, "redirectURI": code.redirect, "nonce": code.nonce})
		var env struct {
			Error struct{ Code, Message string }
		}
		_ = json.Unmarshal(body, &env)
		if status != http.StatusServiceUnavailable || env.Error.Code != "SignInUnavailable" {
			t.Errorf("sign-in with the issuer down = %d %s, want 503 SignInUnavailable", status, body)
		}
		if status, body, _ := st.call(t, signed.IDToken, http.MethodGet, "/api/whoami", nil); status != http.StatusOK {
			t.Errorf("a signed-in viewer's whoami with the issuer down = %d %s", status, body)
		}
		if status, body, _ := st.call(t, signed.IDToken, http.MethodGet, "/api/sessions", nil); status != http.StatusOK {
			t.Errorf("a signed-in viewer's sessions with the issuer down = %d %s", status, body)
		}
		if pods := uiPods(t); len(pods) != 1 || !podReady(pods[0]) {
			t.Error("kaddie-ui left the Service when the issuer went away after startup")
		}
		resume()
		if got := st.signIn(t, operatorEmail); got.IDToken == "" {
			t.Error("sign-in did not recover with the issuer")
		}
	})
}

// suspendIssuer freezes the issuer's container, so it stops answering but keeps
// its signing key, unlike restarting it.
func suspendIssuer(t *testing.T) {
	t.Helper()
	if _, err := runCmd("docker", "pause", cluster+"-oidc"); err != nil {
		t.Fatal(err)
	}
}

func resumeIssuer(t *testing.T) {
	t.Helper()
	if _, err := runCmd("docker", "unpause", cluster+"-oidc"); err != nil {
		t.Error(err)
	}
}

func removeVolume(vs []corev1.Volume, name string) []corev1.Volume {
	var out []corev1.Volume
	for _, v := range vs {
		if v.Name != name {
			out = append(out, v)
		}
	}
	return out
}

func removeMount(ms []corev1.VolumeMount, name string) []corev1.VolumeMount {
	var out []corev1.VolumeMount
	for _, m := range ms {
		if m.Name != name {
			out = append(out, m)
		}
	}
	return out
}

func withBrokenUI(t *testing.T, deploy func(*appsv1.Deployment), config func(map[string]any), check func()) {
	t.Helper()
	key := client.ObjectKey{Namespace: systemNamespace, Name: uiService}
	dep, cm := &appsv1.Deployment{}, &corev1.ConfigMap{}
	if err := admin.Get(ctx, key, dep); err != nil {
		t.Fatal(err)
	}
	if err := admin.Get(ctx, key, cm); err != nil {
		t.Fatal(err)
	}
	origSpec, origData := dep.Spec.DeepCopy(), map[string]string{}
	for k, v := range cm.Data {
		origData[k] = v
	}
	setReplicas := func(n int32) {
		d := &appsv1.Deployment{}
		if err := admin.Get(ctx, key, d); err != nil {
			t.Fatal(err)
		}
		d.Spec.Replicas = &n
		if err := admin.Update(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	scaleToZero := func() {
		setReplicas(0)
		waitNoUIPods(t)
	}
	defer func() {
		scaleToZero()
		c := &corev1.ConfigMap{}
		if err := admin.Get(ctx, key, c); err == nil {
			c.Data = origData
			if err := admin.Update(ctx, c); err != nil {
				t.Errorf("restoring the kaddie-ui config: %v", err)
			}
		}
		d := &appsv1.Deployment{}
		if err := admin.Get(ctx, key, d); err != nil {
			t.Errorf("restoring kaddie-ui: %v", err)
			return
		}
		d.Spec = *origSpec
		if err := admin.Update(ctx, d); err != nil {
			t.Errorf("restoring kaddie-ui: %v", err)
			return
		}
		waitRolledOut(t, uiService)
	}()

	scaleToZero()
	if config != nil {
		var cfg map[string]any
		if err := yaml.Unmarshal([]byte(cm.Data["config.yaml"]), &cfg); err != nil {
			t.Fatal(err)
		}
		config(cfg)
		b, err := yaml.Marshal(cfg)
		if err != nil {
			t.Fatal(err)
		}
		cm.Data["config.yaml"] = string(b)
		if err := admin.Update(ctx, cm); err != nil {
			t.Fatal(err)
		}
	}
	d := &appsv1.Deployment{}
	if err := admin.Get(ctx, key, d); err != nil {
		t.Fatal(err)
	}
	if deploy != nil {
		deploy(d)
	}
	one := int32(1)
	d.Spec.Replicas = &one
	if err := admin.Update(ctx, d); err != nil {
		t.Fatal(err)
	}
	check()
}

func waitNoUIPods(t *testing.T) {
	t.Helper()
	err := wait.PollUntilContextTimeout(ctx, time.Second, 2*time.Minute, true, func(context.Context) (bool, error) {
		return len(uiPods(t)) == 0, nil
	})
	if err != nil {
		t.Fatalf("kaddie-ui pods did not go away: %v", err)
	}
}

func waitLogContains(t *testing.T, want string) {
	t.Helper()
	var last string
	err := wait.PollUntilContextTimeout(ctx, 2*time.Second, 2*time.Minute, true, func(context.Context) (bool, error) {
		for _, p := range uiPods(t) {
			for _, extra := range [][]string{{}, {"--previous"}} {
				args := append([]string{"-n", systemNamespace, "logs", p.Name, "--tail=100"}, extra...)
				out, _ := kubectlE(args...)
				last = out
				if strings.Contains(out, want) {
					return true, nil
				}
			}
		}
		return false, nil
	})
	if err != nil {
		t.Fatalf("the kaddie-ui log never named %q; last log:\n%s", want, tail(last, 15))
	}
}

func uiMetricsOfPod(t *testing.T, pod string) string {
	t.Helper()
	addr := portForward(t, "pod/"+pod, uiMetricsPort)
	res, err := http.Get("http://" + addr + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var sb strings.Builder
	buf := make([]byte, 4096)
	for {
		n, err := res.Body.Read(buf)
		sb.Write(buf[:n])
		if err != nil {
			break
		}
	}
	return sb.String()
}

func grepLines(s, sub string) string {
	var out []string
	for _, l := range strings.Split(s, "\n") {
		if strings.Contains(l, sub) {
			out = append(out, l)
		}
	}
	return strings.Join(out, "\n")
}

// followIssuerPort points oidcInfo.HostURL at the issuer container's current
// published port: Docker may assign another when the container restarts, and
// oidc.json only knows the port it had when kind-up or issuer-up ran.
func followIssuerPort(t *testing.T) {
	t.Helper()
	out, err := runCmd("docker", "port", cluster+"-oidc", "8443/tcp")
	if err != nil {
		t.Fatal(err)
	}
	line := strings.Fields(strings.TrimSpace(out))[0]
	oidcInfo.HostURL = "https://127.0.0.1:" + line[strings.LastIndex(line, ":")+1:]
}

// canIList is `kubectl auth can-i --list` for user, one entry per rule with
// the column padding collapsed.
func canIList(t *testing.T, user string) map[string]bool {
	t.Helper()
	out, err := kubectlE("auth", "can-i", "--list", "--as="+user)
	if err != nil {
		t.Fatal(err)
	}
	rules := map[string]bool{}
	for i, line := range strings.Split(strings.TrimSpace(out), "\n") {
		if i > 0 && strings.TrimSpace(line) != "" { // line 0 is the header
			rules[strings.Join(strings.Fields(line), " ")] = true
		}
	}
	return rules
}
