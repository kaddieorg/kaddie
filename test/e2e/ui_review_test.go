//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

func caseEnv(t *testing.T, m map[string]string) string { return caseJSON(t, m) }

func caseJSON(t *testing.T, m any) string {
	t.Helper()
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return "KADDIE_CASE=" + string(b)
}

func updateSREConfig(t *testing.T, change func(*v1.SREConfig)) {
	t.Helper()
	cfg := sreConfig(t)
	change(cfg)
	if err := admin.Update(ctx, cfg); err != nil {
		t.Fatal(err)
	}
}

func sreConfig(t *testing.T) *v1.SREConfig {
	t.Helper()
	cfg := &v1.SREConfig{}
	if err := admin.Get(ctx, client.ObjectKey{Name: "default"}, cfg); err != nil {
		t.Fatal(err)
	}
	return cfg
}

func highRiskDeployment(ns, name string) v1.APIRequest {
	dep := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"` + name + `","namespace":"` + ns + `"},` +
		`"spec":{"selector":{"matchLabels":{"a":"b"}},"template":{"metadata":{"labels":{"a":"b"}},"spec":{"containers":[{"name":"c","image":"example.com/c:1"}]}}}}`
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Body: dep}}
}

func TestUT6_UT7_UT10_UT19_T17_T18_ReviewAndSystemViewsInTheBrowser(t *testing.T) {
	st := installUIStack(t)
	operatorName := oidcInfo.UsernamePrefix + operatorEmail
	updateSREConfig(t, func(c *v1.SREConfig) {
		c.Spec.Mode, c.Spec.TriggersPaused, c.Spec.API.Enabled = v1.ModeEnabled, false, ptrOf(true)
	})
	t.Cleanup(func() {
		updateSREConfig(t, func(c *v1.SREConfig) {
			c.Spec.Mode, c.Spec.TriggersPaused, c.Spec.API.Enabled = v1.ModeEnabled, false, nil
		})
	})

	t.Run("R1 UT10 UT6 listing starts no preview, opening one does, Execute runs it as the operator", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-r1")
		e2eMustCM(t, ns, "b", "old")
		p := createAPIProposal(t, e2eCMCreate(ns, "a", "new"), e2eCMPatch(ns, "b", "patched"))
		st.playwrightCase(t, "e2e/review.spec.ts", "R1", nil, caseEnv(t, map[string]string{"name": p.Name}))
		if cm, ok := getConfigMap(t, ns, "b"); !ok || cm.Data["k"] != "patched" {
			t.Errorf("configmap b = %+v, %v", cm, ok)
		}
		ex := storedProposal(t, p.Name).Status.Execution
		if ex == nil || ex.Phase != "Executed" || ex.ActedBy != operatorName || len(ex.Results) != 2 {
			t.Fatalf("status.execution = %+v, want Executed by %s", ex, operatorName)
		}
		writes := auditWritesFor(t, string(p.UID), 5)
		for _, w := range writes {
			if w.User.Username != operatorName || w.ImpersonatedUser != nil {
				t.Errorf("%s %s was done by %q (impersonating %v), want the operator", w.Verb, w.RequestURI, w.User.Username, w.ImpersonatedUser)
			}
		}
	})

	t.Run("R2 UT7 the limited user is told the run stops before request 2, and it does", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-r2")
		apply(t, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: ns}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(80)}}}})
		denied := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "v1", Resource: "services", Namespace: ns, Name: "svc",
			PatchType: v1.PatchTypeMergePatch, Body: `{"metadata":{"labels":{"x":"y"}}}`}}
		p := createAPIProposal(t, e2eCMCreate(ns, "one", "1"), denied, e2eCMCreate(ns, "three", "3"))
		st.playwrightCase(t, "e2e/review.spec.ts", "R2", nil, caseEnv(t, map[string]string{"name": p.Name}))
		if _, ok := getConfigMap(t, ns, "three"); ok {
			t.Error("the third request ran after the stop")
		}
		ex := storedProposal(t, p.Name).Status.Execution
		if ex == nil || ex.Phase != "PartiallyExecuted" || ex.ActedBy != oidcInfo.UsernamePrefix+limitedEmail {
			t.Fatalf("status.execution = %+v", ex)
		}
	})

	t.Run("R3 high risk: the list flags it with its reason, a dialog asks first, focus stays inside it", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-r3")
		p := createAPIProposal(t, highRiskDeployment(ns, "hr"))
		if p.Spec.RiskExplanation != "" {
			t.Fatalf("riskExplanation = %q, the case needs none", p.Spec.RiskExplanation)
		}
		st.playwrightCase(t, "e2e/review.spec.ts", "R3", nil, caseEnv(t, map[string]string{"name": p.Name}))
		if err := admin.Get(ctx, client.ObjectKey{Namespace: ns, Name: "hr"}, &appsv1.Deployment{}); err != nil {
			t.Errorf("the confirmed execution did not create the Deployment: %v", err)
		}
	})

	t.Run("R4 UT10 a target that changed after the preview stops the execution, and confirming again runs it", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-r4")
		e2eMustCM(t, ns, "x", "before")
		p := createAPIProposal(t, e2eCMPatch(ns, "x", "after"))
		st.playwrightCase(t, "e2e/review.spec.ts", "R4", func(name string) {
			if name != "change-target" {
				t.Errorf("unexpected signal %s", name)
			}
			cm, _ := getConfigMap(t, ns, "x")
			cm.Data = map[string]string{"k": "moved under the page"}
			if err := admin.Update(ctx, cm); err != nil {
				t.Error(err)
			}
		}, caseEnv(t, map[string]string{"name": p.Name}))
		if cm, _ := getConfigMap(t, ns, "x"); cm.Data["k"] != "after" {
			t.Errorf("configmap x = %v, want the patch applied after the second confirmation", cm.Data)
		}
		if ex := storedProposal(t, p.Name).Status.Execution; ex == nil || ex.Phase != "Executed" {
			t.Errorf("status.execution = %+v", ex)
		}
	})

	t.Run("R5 UT19 the system turning Halted or ExecutionPaused under an open page is honoured", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-r5")
		halted := createAPIProposal(t, e2eCMCreate(ns, "never-h", "1"))
		paused := createAPIProposal(t, e2eCMCreate(ns, "never-p", "1"))
		t.Cleanup(func() { updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode = v1.ModeEnabled }) })
		st.playwrightCase(t, "e2e/review.spec.ts", "R5", func(name string) {
			mode := map[string]v1.Mode{"halt": v1.ModeHalted, "pause": v1.ModeExecutionPaused}[name]
			updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Mode = mode })
		}, caseEnv(t, map[string]string{"halted": halted.Name, "paused": paused.Name}))
		for _, n := range []string{"never-h", "never-p"} {
			if _, ok := getConfigMap(t, ns, n); ok {
				t.Errorf("%s was created while the system was not Enabled", n)
			}
		}
		for _, p := range []*v1.SREProposal{halted, paused} {
			if ex := storedProposal(t, p.Name).Status.Execution; ex != nil {
				t.Errorf("%s has status.execution %+v, want none", p.Name, ex)
			}
		}
	})

	t.Run("R6 UT7 Execute, Dismiss and the system controls are disabled, with the permission named, for who may not use them", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-r6")
		p := createAPIProposal(t, e2eCMCreate(ns, "nope", "1"))
		role := &rbacv1.ClusterRole{}
		if err := admin.Get(ctx, client.ObjectKey{Name: uiLimitedRole}, role); err != nil {
			t.Fatal(err)
		}
		orig := append([]rbacv1.PolicyRule(nil), role.Rules...)
		t.Cleanup(func() {
			r := &rbacv1.ClusterRole{}
			if err := admin.Get(ctx, client.ObjectKey{Name: uiLimitedRole}, r); err == nil {
				r.Rules = orig
				_ = admin.Update(ctx, r)
			}
		})
		var kept []rbacv1.PolicyRule
		for _, r := range role.Rules {
			if len(r.Resources) == 1 && r.Resources[0] == "sreproposals/status" {
				continue
			}
			kept = append(kept, r)
		}
		role.Rules = kept
		if err := admin.Update(ctx, role); err != nil {
			t.Fatal(err)
		}
		st.playwrightCase(t, "e2e/review.spec.ts", "R6", nil, caseEnv(t, map[string]string{"name": p.Name}))
		if _, ok := getConfigMap(t, ns, "nope"); ok {
			t.Error("a disabled Execute ran")
		}
	})

	t.Run("R7 the system view: health, the quota, the kill switch and the settings editor, all as the operator", func(t *testing.T) {
		quota := &corev1.ResourceQuota{
			ObjectMeta: metav1.ObjectMeta{Name: "e2e-proposals", Namespace: systemNamespace},
			Spec:       corev1.ResourceQuotaSpec{Hard: corev1.ResourceList{"count/sreproposals.kaddie.org": resource.MustParse("500")}},
		}
		apply(t, quota)
		t.Cleanup(func() { deleteIfPresent(t, quota) })
		enabled := func() bool {
			e := sreConfig(t).Spec.API.Enabled
			return e == nil || *e
		}
		st.playwrightCase(t, "e2e/review.spec.ts", "R7", func(name string) {
			switch name {
			case "config-unchanged":
				if !enabled() {
					t.Error("the editor's dry run changed SREConfig")
				}
			case "config-applied":
				if enabled() {
					t.Error("Apply settings did not change api.enabled")
				}
			case "mode-paused", "mode-resumed":
				cfg := sreConfig(t)
				want, reason := v1.ModeExecutionPaused, "e2e: pausing execution"
				if name == "mode-resumed" {
					want, reason = v1.ModeEnabled, "e2e: resuming"
				}
				if cfg.Spec.Mode != want || cfg.Spec.ChangedBy != oidcInfo.UsernamePrefix+operatorEmail || cfg.Spec.Reason != reason {
					t.Errorf("SREConfig after %s = mode %s by %s (%q), want %s by the operator (%q)", name, cfg.Spec.Mode, cfg.Spec.ChangedBy, cfg.Spec.Reason, want, reason)
				}
			case "triggers-paused":
				if cfg := sreConfig(t); !cfg.Spec.TriggersPaused || cfg.Spec.Mode != v1.ModeEnabled {
					t.Errorf("SREConfig after pausing triggers = %+v, want triggersPaused with the mode untouched", cfg.Spec)
				}
			}
		}, caseEnv(t, map[string]string{"quota": "500"}))
		dry := auditEvents(t, func(e auditEvent) bool {
			return e.Verb == "patch" && e.ObjectRef != nil && e.ObjectRef.Resource == "sreconfigs" && strings.Contains(e.RequestURI, "dryRun=All") &&
				e.User.Username == oidcInfo.UsernamePrefix+operatorEmail
		}, 1)
		if len(dry) == 0 {
			t.Error("the audit log has no dry-run patch of sreconfigs by the operator")
		}
		writes := auditEvents(t, func(e auditEvent) bool {
			return e.Verb == "patch" && e.ObjectRef != nil && e.ObjectRef.Resource == "sreconfigs" && !strings.Contains(e.RequestURI, "dryRun") &&
				e.User.Username == oidcInfo.UsernamePrefix+operatorEmail && e.ResponseStatus != nil && e.ResponseStatus.Code == http.StatusOK
		}, 2)
		if len(writes) < 2 {
			t.Errorf("the audit log has %d real patches of sreconfigs by the operator, want the settings and the kill switch", len(writes))
		}
	})
}
