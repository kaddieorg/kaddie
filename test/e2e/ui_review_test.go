//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"strings"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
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

func TestUT7_PermissionsAndRunStateInTheBrowser(t *testing.T) {
	st := installUIStack(t)
	updateSREConfig(t, func(c *v1.SREConfig) {
		c.Spec.Mode, c.Spec.TriggersPaused, c.Spec.API.Enabled = v1.ModeEnabled, false, ptrOf(true)
	})
	t.Cleanup(func() {
		updateSREConfig(t, func(c *v1.SREConfig) {
			c.Spec.Mode, c.Spec.TriggersPaused, c.Spec.API.Enabled = v1.ModeEnabled, false, nil
		})
	})

	t.Run("R6 UT7 Dismiss and the system controls are disabled, with the permission named, for who may not use them", func(t *testing.T) {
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
			t.Error("the change ran for someone who may not record its outcome")
		}
	})

	t.Run("R7 the system page, and the run state and automatic sessions changed as the operator", func(t *testing.T) {
		st.playwrightCase(t, "e2e/review.spec.ts", "R7", func(name string) {
			switch name {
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
		})
		writes := auditEvents(t, func(e auditEvent) bool {
			return e.Verb == "patch" && e.ObjectRef != nil && e.ObjectRef.Resource == "sreconfigs" && !strings.Contains(e.RequestURI, "dryRun") &&
				e.User.Username == oidcInfo.UsernamePrefix+operatorEmail && e.ResponseStatus != nil && e.ResponseStatus.Code == http.StatusOK
		}, 3)
		if len(writes) < 3 {
			t.Errorf("the audit log has %d patches of sreconfigs by the operator, want the two run states and the switch", len(writes))
		}
	})
}
