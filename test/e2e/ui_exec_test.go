//go:build e2e

package e2e

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
)

func e2eCMCreate(ns, name, data string) v1.APIRequest {
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Body: cmBody(ns, name, data)}}
}

func e2eCMPatch(ns, name, data string) v1.APIRequest {
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Name: name,
		PatchType: v1.PatchTypeMergePatch, Body: `{"data":{"k":"` + data + `"}}`}}
}

func e2eCMDelete(ns, name string) v1.APIRequest {
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "delete", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Name: name}}
}

func e2eMustCM(t *testing.T, ns, name, data string) {
	t.Helper()
	apply(t, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns}, Data: map[string]string{"k": data}})
}

func createAPIProposal(t *testing.T, reqs ...v1.APIRequest) *v1.SREProposal {
	t.Helper()
	p := &v1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{GenerateName: "e2e-ui-", Namespace: systemNamespace},
		Spec:       v1.SREProposalSpec{Type: v1.ProposalTypeAPI, API: &v1.APIProposal{Requests: reqs}, Justification: "e2e: kaddie-ui executes this as the operator."},
	}
	if err := admin.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		deleteIfPresent(t, &v1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: systemNamespace}})
	})
	return p
}

func storedProposal(t *testing.T, name string) *v1.SREProposal {
	t.Helper()
	p := &v1.SREProposal{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: name}, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func outcomesOf(rs []uiexec.RequestResult) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Outcome)
	}
	return out
}

func reasonsOf(rs []uiexec.Refusal) []string {
	var out []string
	for _, r := range rs {
		out = append(out, r.Reason)
	}
	return out
}

func auditWritesFor(t *testing.T, uid string, want int) []auditEvent {
	t.Helper()
	return auditEvents(t, func(e auditEvent) bool {
		return strings.HasSuffix(e.UserAgent, " kaddie-proposal/"+uid) && e.Verb != "get" && e.Verb != "list"
	}, want)
}

func TestT17_T18_T19_T20_T22_UT6_UT7_UT8_UT9_UT10_UT11_ExecutionAsTheOperator(t *testing.T) {
	top := t
	st := installUIStack(t)
	st.installWebhook(t)
	op := st.operatorToken(t)
	operatorName := oidcInfo.UsernamePrefix + operatorEmail

	t.Run("UT6 T17 a multi-request proposal runs as the operator and is audited with the kaddie-proposal suffix", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-ut6")
		e2eMustCM(t, ns, "b", "old")
		e2eMustCM(t, ns, "c", "gone")
		p := createAPIProposal(t, e2eCMCreate(ns, "a", "new"), e2eCMPatch(ns, "b", "patched"), e2eCMDelete(ns, "c"))

		pv := st.preview(t, op, p.Name)
		if pv.UID != string(p.UID) || len(pv.CanAct) != 0 || len(pv.Requests) != 3 || pv.HighRisk || len(pv.PreviewHash) != 64 {
			t.Fatalf("preview = %+v", pv)
		}
		for i, rp := range pv.Requests {
			if !rp.Resolved || !rp.DryRun.OK || rp.LikelyToFail || len(rp.Diff) == 0 {
				t.Errorf("request %d preview = %+v", i, rp)
			}
		}
		if _, ok := getConfigMap(t, ns, "a"); ok {
			t.Fatal("the preview created ConfigMap a")
		}
		resp := st.execute(t, op, p.Name, confirmed(pv, false))
		if resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" || len(resp.Results) != 3 || resp.StatusRecorded == nil || !*resp.StatusRecorded {
			t.Fatalf("response = %+v", resp)
		}
		if cm, ok := getConfigMap(t, ns, "a"); !ok || cm.Data["k"] != "new" {
			t.Errorf("ConfigMap a = %v, %v", cm.Data, ok)
		}
		if cm, _ := getConfigMap(t, ns, "b"); cm.Data["k"] != "patched" {
			t.Errorf("ConfigMap b = %v", cm.Data)
		}
		if _, ok := getConfigMap(t, ns, "c"); ok {
			t.Error("ConfigMap c still exists")
		}

		ex := storedProposal(t, p.Name).Status.Execution
		if ex == nil || ex.Phase != "Executed" || ex.ActedBy != operatorName || ex.ActedAt == nil || len(ex.Results) != 3 {
			t.Fatalf("status.execution = %+v, want Executed by %s", ex, operatorName)
		}
		for i, r := range ex.Results {
			if r.Index == nil || *r.Index != int64(i) || r.Outcome != "Succeeded" {
				t.Errorf("result %d = %+v", i, r)
			}
		}
		// The identity kaddie-ui shows is the one it writes as actedBy (UT3).
		code, body, _ := st.call(t, op, http.MethodGet, "/api/whoami", nil)
		var who struct{ Username string }
		_ = json.Unmarshal(body, &who)
		if code != http.StatusOK || who.Username != ex.ActedBy {
			t.Errorf("whoami = %d %s, actedBy = %s", code, body, ex.ActedBy)
		}

		all := auditWritesFor(t, string(p.UID), 9)
		type want struct{ verb, resource, sub, name string }
		var writes, dryRuns []auditEvent
		for _, w := range all {
			if strings.Contains(w.RequestURI, "dryRun=All") {
				dryRuns = append(dryRuns, w)
			} else {
				writes = append(writes, w)
			}
		}
		// The preview dry-runs all three; Execute repeats the dry run of each
		// request after the first before it writes.
		if len(dryRuns) != 5 {
			t.Errorf("the audit log shows %d dry-run writes with the suffix, want the preview's 3 and 2 repeats", len(dryRuns))
		}
		wants := []want{{"create", "configmaps", "", ""}, {"patch", "configmaps", "", "b"}, {"delete", "configmaps", "", "c"}}
		var object []auditEvent
		var statusWrites []auditEvent
		for _, w := range writes {
			if w.ObjectRef != nil && w.ObjectRef.Resource == "sreproposals" {
				statusWrites = append(statusWrites, w)
			} else {
				object = append(object, w)
			}
		}
		if len(object) != 3 {
			t.Fatalf("the audit log shows %d writes with the suffix, want 3: %+v", len(object), object)
		}
		for i, w := range wants {
			e := object[i]
			if e.Verb != w.verb || e.ObjectRef.Resource != w.resource || e.ObjectRef.Namespace != ns || e.ObjectRef.Name != w.name && w.name != "" {
				t.Errorf("write %d = %s %s %s/%s, want %s %s", i, e.Verb, e.ObjectRef.Resource, e.ObjectRef.Namespace, e.ObjectRef.Name, w.verb, w.resource)
			}
		}
		suffix := " kaddie-proposal/" + string(p.UID)
		for _, e := range append(append(object, statusWrites...), dryRuns...) {
			if e.User.Username != operatorName || e.ImpersonatedUser != nil || !strings.HasPrefix(e.UserAgent, "kaddie-ui/") || !strings.HasSuffix(e.UserAgent, suffix) {
				t.Errorf("%s %s by %q (impersonating %v) [%s], want the operator's own identity and kaddie-ui/<version>%s", e.Verb, e.ObjectRef.Resource, e.User.Username, e.ImpersonatedUser, e.UserAgent, suffix)
			}
		}
		if len(statusWrites) != 1 || statusWrites[0].ObjectRef.Subresource != "status" {
			t.Errorf("%d status writes with the suffix, want one to sreproposals/status", len(statusWrites))
		}
	})

	t.Run("UT7 T18 a request the operator may not make is not sent, and dismissing skips the rest", func(t *testing.T) {
		limited := st.signIn(t, limitedEmail).IDToken
		ns := uiNamespace(t, "e2e-ut7")
		apply(t, &corev1.Service{ObjectMeta: metav1.ObjectMeta{Name: "svc", Namespace: ns}, Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(80)}}}})
		denied := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "v1", Resource: "services", Namespace: ns, Name: "svc",
			PatchType: v1.PatchTypeMergePatch, Body: `{"metadata":{"labels":{"x":"y"}}}`}}
		p := createAPIProposal(t, e2eCMCreate(ns, "one", "1"), denied, e2eCMCreate(ns, "three", "3"))

		pv := st.preview(t, limited, p.Name)
		if len(pv.CanAct) != 0 {
			t.Fatalf("canAct = %+v", pv.CanAct)
		}
		if rp := pv.Requests[1]; rp.DryRun.OK || !rp.DryRun.Forbidden || rp.LikelyToFail || rp.DryRun.Status != http.StatusForbidden {
			t.Errorf("the denied request's preview = %+v, want a forbidden dry run, not marked likelyToFail", rp)
		}
		if !pv.Requests[0].DryRun.OK || !pv.Requests[2].DryRun.OK {
			t.Errorf("the others should dry-run fine: %+v", pv.Requests)
		}
		resp := st.execute(t, limited, p.Name, confirmed(pv, false))
		if resp.Result != uiexec.ResultPaused || resp.StoppedBefore == nil || *resp.StoppedBefore != 1 || len(resp.Results) != 1 {
			t.Fatalf("response = %+v, want a stop before request 1", resp)
		}
		if !strings.Contains(strings.ToLower(resp.StopReason), "forbidden") {
			t.Errorf("stopReason = %q, want the API server's forbidden", resp.StopReason)
		}
		code, body, _ := st.call(t, limited, http.MethodPost, "/api/proposals/"+p.Name+"/dismiss", uiexec.DismissRequest{UID: string(p.UID)})
		var dismissed uiexec.DismissResponse
		_ = json.Unmarshal(body, &dismissed)
		if code != http.StatusOK || dismissed.Result != uiexec.ResultStopped {
			t.Fatalf("dismiss = %d %s, want Stopped", code, body)
		}
		if _, ok := getConfigMap(t, ns, "one"); !ok {
			t.Error("the first request did not run")
		}
		if _, ok := getConfigMap(t, ns, "three"); ok {
			t.Error("the third request ran after the stop")
		}
		ex := storedProposal(t, p.Name).Status.Execution
		if ex == nil || ex.Phase != "PartiallyExecuted" || ex.ActedBy != oidcInfo.UsernamePrefix+limitedEmail || len(ex.Results) != 3 || ex.Results[1].Outcome != "Skipped" || ex.Results[2].Outcome != "Skipped" {
			t.Fatalf("status.execution = %+v", ex)
		}
		denials := auditEvents(t, func(e auditEvent) bool {
			return strings.HasSuffix(e.UserAgent, " kaddie-proposal/"+string(p.UID)) && e.ResponseStatus != nil && e.ResponseStatus.Code == http.StatusForbidden
		}, 1)
		if len(denials) != 1 || denials[0].ObjectRef.Resource != "services" || denials[0].User.Username != oidcInfo.UsernamePrefix+limitedEmail {
			t.Errorf("audit denials = %+v, want one 403 on services, from the dry run, by the limited user", denials)
		}
	})

	t.Run("UT8 T19 execution is refused, with the reason, where the spec says", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-ut8")
		refused := func(t *testing.T, tok, name string, pv uiexec.Preview, want string) {
			t.Helper()
			resp := st.execute(t, tok, name, confirmed(pv, false))
			if resp.Result != uiexec.ResultRefused || len(resp.Refusals) == 0 || resp.Refusals[0].Reason != want || resp.Refusals[0].Explanation == "" {
				t.Fatalf("execute = %+v, want Refused %s with an explanation", resp, want)
			}
		}

		t.Run("already has an outcome", func(t *testing.T) {
			p := createAPIProposal(t, e2eCMCreate(ns, "once", "1"))
			pv := st.preview(t, op, p.Name)
			if resp := st.execute(t, op, p.Name, confirmed(pv, false)); resp.Phase != "Executed" {
				t.Fatalf("first execution = %+v", resp)
			}
			first := storedProposal(t, p.Name).Status.Execution
			if err := admin.Delete(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "once", Namespace: ns}}); err != nil {
				t.Fatal(err)
			}
			refused(t, op, p.Name, pv, "NotOpen")
			if _, ok := getConfigMap(t, ns, "once"); ok {
				t.Error("the second execution wrote")
			}
			if after := storedProposal(t, p.Name).Status.Execution; after.Phase != first.Phase || !after.ActedAt.Equal(first.ActedAt) {
				t.Errorf("status.execution was rewritten: %+v then %+v", first, after)
			}
			if got := st.dismiss(t, op, p.Name, string(p.UID)); got.Result != uiexec.ResultRefused || reasonsOf(got.Refusals)[0] != "NotOpen" {
				t.Errorf("dismissing a proposal with an outcome = %+v", got)
			}
		})

		t.Run("ExecutionPaused", func(t *testing.T) {
			p := createAPIProposal(t, e2eCMCreate(ns, "paused", "1"))
			pv := st.preview(t, op, p.Name)
			t.Cleanup(func() { setE2EMode(t, v1.ModeEnabled) })
			setE2EMode(t, v1.ModeExecutionPaused)
			refused(t, op, p.Name, pv, "ExecutionPaused")
			if _, ok := getConfigMap(t, ns, "paused"); ok {
				t.Error("executed while ExecutionPaused")
			}
			// Dismiss is allowed in ExecutionPaused (UT19).
			if got := st.dismiss(t, op, p.Name, string(p.UID)); got.Result != uiexec.ResultDismissed {
				t.Errorf("dismiss while ExecutionPaused = %+v", got)
			}
			ex := storedProposal(t, p.Name).Status.Execution
			if ex == nil || ex.Phase != "Dismissed" || ex.ActedBy != operatorName {
				t.Errorf("status.execution after dismissal = %+v", ex)
			}
		})

		t.Run("Halted", func(t *testing.T) {
			p := createAPIProposal(t, e2eCMCreate(ns, "halted", "1"))
			pv := st.preview(t, op, p.Name)
			t.Cleanup(func() { setE2EMode(t, v1.ModeEnabled) })
			setE2EMode(t, v1.ModeHalted)
			refused(t, op, p.Name, pv, "Halted")
			if got := st.dismiss(t, op, p.Name, string(p.UID)); got.Result != uiexec.ResultRefused || reasonsOf(got.Refusals)[0] != "Halted" {
				t.Errorf("dismiss while Halted = %+v", got)
			}
			if _, ok := getConfigMap(t, ns, "halted"); ok {
				t.Error("executed while Halted")
			}
		})

		t.Run("SREConfig missing", func(t *testing.T) {
			p := createAPIProposal(t, e2eCMCreate(ns, "noconfig", "1"))
			pv := st.preview(t, op, p.Name)
			t.Cleanup(func() { ensureEnabledSREConfig(t) })
			deleteSREConfig(t)
			refused(t, op, p.Name, pv, "Halted")
			if _, ok := getConfigMap(t, ns, "noconfig"); ok {
				t.Error("executed without an SREConfig")
			}
		})

		t.Run("a Git proposal has nothing to execute here", func(t *testing.T) {
			g := newGitProposal()
			if err := admin.Create(ctx, g); err != nil {
				t.Skipf("this install does not admit a Git proposal (%v): GitOps is v2", err)
			}
			t.Cleanup(func() { deleteIfPresent(t, g) })
			pv := st.preview(t, op, g.Name)
			if len(pv.Requests) != 0 {
				t.Errorf("a Git proposal previewed %d requests", len(pv.Requests))
			}
			refused(t, op, g.Name, pv, "GitProposal")
			if got := st.dismiss(t, op, g.Name, string(g.UID)); got.Result != uiexec.ResultRefused || reasonsOf(got.Refusals)[0] != "GitProposal" {
				t.Errorf("dismissing a Git proposal here = %+v", got)
			}
		})

		t.Run("high risk is never refused, only confirmed first", func(t *testing.T) {
			dep := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"hr","namespace":"` + ns + `"},` +
				`"spec":{"selector":{"matchLabels":{"a":"b"}},"template":{"metadata":{"labels":{"a":"b"}},"spec":{"containers":[{"name":"c","image":"example.com/c:1"}]}}}}`
			p := createAPIProposal(t, v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Body: dep}})
			pv := st.preview(t, op, p.Name)
			if len(pv.CanAct) != 0 || !pv.HighRisk || len(pv.Static) == 0 || len(pv.Reasons) == 0 || pv.Static[0].Reason != proposal.WorkloadField {
				t.Fatalf("preview = %+v, want actionable and high risk with a WorkloadField finding", pv)
			}
			refused(t, op, p.Name, pv, "NeedsConfirmation")
			if err := admin.Get(ctx, client.ObjectKey{Namespace: ns, Name: "hr"}, &appsv1.Deployment{}); !apierrors.IsNotFound(err) {
				t.Fatalf("an unconfirmed execution created the Deployment (%v)", err)
			}
			resp := st.execute(t, op, p.Name, confirmed(pv, true))
			if resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" {
				t.Fatalf("confirmed = %+v", resp)
			}
			if err := admin.Get(ctx, client.ObjectKey{Namespace: ns, Name: "hr"}, &appsv1.Deployment{}); err != nil {
				t.Errorf("the confirmed execution did not create the Deployment: %v", err)
			}
		})

		t.Run("dismissing a high-risk proposal is allowed", func(t *testing.T) {
			dep := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"hr2","namespace":"` + ns + `"},` +
				`"spec":{"selector":{"matchLabels":{"a":"b"}},"template":{"metadata":{"labels":{"a":"b"}},"spec":{"containers":[{"name":"c","image":"example.com/c:1"}]}}}}`
			p := createAPIProposal(t, v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Body: dep}})
			if got := st.dismiss(t, op, p.Name, string(p.UID)); got.Result != uiexec.ResultDismissed {
				t.Errorf("dismiss = %+v", got)
			}
		})

		t.Run("expired", func(t *testing.T) {
			withBrokenUI(t, nil, func(cfg map[string]any) { cfg["proposals"] = map[string]any{"expirySeconds": 6} }, func() {
				waitUIReady(t)
				st.reforward(top)
				tok := st.operatorToken(t)
				p := createAPIProposal(t, e2eCMCreate(ns, "late", "1"))
				time.Sleep(8 * time.Second)
				pv := st.preview(t, tok, p.Name)
				if len(pv.CanAct) == 0 || pv.CanAct[0].Reason != "Expired" {
					t.Fatalf("preview canAct = %+v, want Expired", pv.CanAct)
				}
				for _, rp := range pv.Requests {
					if rp.DryRun.OK {
						t.Errorf("an expired proposal was dry-run: %+v", rp)
					}
				}
				refused(t, tok, p.Name, pv, "Expired")
				if _, ok := getConfigMap(t, ns, "late"); ok {
					t.Error("an expired proposal ran")
				}
			})
			st.reforward(top)
		})
	})

	t.Run("UT9 T20 T22 the stored bytes are what is sent, a 64 KiB body included", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-ut9")
		head := "{ \"kind\" : \"ConfigMap\",\n\t\"apiVersion\":\"v1\" , \"metadata\":{\"namespace\":\"" + ns + "\",\"name\":\"big\"},\n" +
			"  \"data\" : { \"u\" : \"caf\\u00e9 café \\/ ✓\" , \"k\" : \""
		tail := "\" }\n}\n"
		body := head + strings.Repeat("a", 65536-len(head)-len(tail)) + tail
		if len(body) != 65536 {
			t.Fatalf("the test body is %d bytes", len(body))
		}
		small := "{\"apiVersion\" :\"v1\",\"kind\":\"ConfigMap\",   \"metadata\":{\"name\":\"small\",\"namespace\":\"" + ns + "\"}}"
		p := createAPIProposal(t,
			v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Body: body}},
			v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Body: small}},
		)
		if storedProposal(t, p.Name).Spec.API.Requests[0].Body != body {
			t.Fatal("the API server did not store the body as sent")
		}
		pv := st.preview(t, op, p.Name)
		if pv.HighRisk || !pv.Requests[0].DryRun.OK {
			t.Fatalf("preview = %+v", pv)
		}
		if resp := st.execute(t, op, p.Name, confirmed(pv, false)); resp.Phase != "Executed" {
			t.Fatalf("response = %+v", resp)
		}
		cm, ok := getConfigMap(t, ns, "big")
		if !ok || len(cm.Data["k"]) != 65536-len(head)-len(tail) || cm.Data["u"] != "café café / ✓" || !strings.HasPrefix(cm.Data["k"], "aaaa") {
			t.Errorf("ConfigMap big holds %d bytes of k (found %v)", len(cm.Data["k"]), ok)
		}
		if _, ok := getConfigMap(t, ns, "small"); !ok {
			t.Error("the small request did not run")
		}
		raw, _ := json.Marshal(pv)
		if bytes.Contains(raw, []byte("…")) {
			t.Error("the preview elides content")
		}
	})

	t.Run("UT10 U3 a changed target or a tampered hash writes nothing; re-confirming succeeds", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-ut10")
		e2eMustCM(t, ns, "b", "old")
		p := createAPIProposal(t, e2eCMPatch(ns, "b", "patched"))
		pv := st.preview(t, op, p.Name)
		if len(pv.Requests[0].Diff) != 1 || string(pv.Requests[0].Diff[0].Before) != `"old"` {
			t.Fatalf("preview diff = %+v", pv.Requests[0].Diff)
		}

		e2eMustCM(t, ns, "b", "tampered")
		resp := st.execute(t, op, p.Name, confirmed(pv, false))
		if resp.Result != uiexec.ResultChanged || resp.Preview == nil || resp.Preview.PreviewHash == pv.PreviewHash ||
			string(resp.Preview.Requests[0].Diff[0].Before) != `"tampered"` {
			t.Fatalf("response = %+v, want Changed with a preview of the changed target", resp)
		}
		if cm, _ := getConfigMap(t, ns, "b"); cm.Data["k"] != "tampered" {
			t.Errorf("ConfigMap b = %v, want untouched", cm.Data)
		}
		if ex := storedProposal(t, p.Name).Status.Execution; ex != nil {
			t.Errorf("a changed preview recorded %+v", ex)
		}
		fresh := *resp.Preview
		for name, mutate := range map[string]func(*uiexec.ExecuteRequest){
			"tampered hash":   func(r *uiexec.ExecuteRequest) { r.PreviewHash = strings.Repeat("0", 64) },
			"another uid":     func(r *uiexec.ExecuteRequest) { r.UID = "not-the-uid" },
			"another version": func(r *uiexec.ExecuteRequest) { r.ResourceVersion = "1" },
		} {
			req := confirmed(fresh, false)
			mutate(&req)
			if got := st.execute(t, op, p.Name, req); got.Result != uiexec.ResultChanged {
				t.Errorf("%s: %+v, want Changed", name, got)
			}
		}
		if cm, _ := getConfigMap(t, ns, "b"); cm.Data["k"] != "tampered" {
			t.Fatal("a refused execution changed ConfigMap b")
		}
		resp = st.execute(t, op, p.Name, confirmed(fresh, false))
		if resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" {
			t.Fatalf("re-confirmed = %+v", resp)
		}
		if cm, _ := getConfigMap(t, ns, "b"); cm.Data["k"] != "patched" {
			t.Errorf("ConfigMap b = %v, want patched", cm.Data)
		}
		if m := uiMetrics(t); !strings.Contains(m, "kaddie_ui_execution_hash_mismatch_total") {
			t.Error("kaddie_ui_execution_hash_mismatch_total is not exposed")
		}
	})

	t.Run("UT11 T40 an admission webhook's change to a protected field flags the proposal high risk", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-ut11")
		live := labelledDeployment("api", ns, 1, "example.com/api:1")
		if err := admin.Create(ctx, live); err != nil {
			t.Fatal(err)
		}
		if got := live.Spec.Template.Spec.Containers[0].Image; got != "example.com/api:1" {
			t.Fatalf("the webhook rewrote the live object's image to %s", got)
		}
		scale := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Name: "api",
			PatchType: v1.PatchTypeMergePatch, Body: `{"spec":{"replicas":3}}`}}
		p := createAPIProposal(t, scale)

		pv := st.preview(t, op, p.Name)
		if len(pv.Static) != 0 {
			t.Fatalf("static findings = %+v, the request itself is harmless", pv.Static)
		}
		if !pv.HighRisk || len(pv.Requests[0].Findings) == 0 {
			t.Fatalf("preview = %+v, want an exact finding from the webhook", pv)
		}
		f := pv.Requests[0].Findings[0]
		if f.Reason != proposal.WorkloadField || f.Source != proposal.SourceAdmission || f.Request != 0 ||
			!strings.Contains(f.Field, "containers[*].image") || !strings.Contains(f.Changed, "containers[0].image") || f.Explanation == "" {
			t.Errorf("finding = %+v, want an admission-sourced WorkloadField naming the image field", f)
		}
		var img *uiexec.FieldChange
		for i, c := range pv.Requests[0].Diff {
			if c.Path == "spec.template.spec.containers[0].image" {
				img = &pv.Requests[0].Diff[i]
			}
			if c.Path == "spec.replicas" && c.Admission {
				t.Errorf("the patch's own change is marked admission: %+v", c)
			}
		}
		if img == nil || !img.Admission || string(img.After) != fmt.Sprintf("%q", webhookImage) {
			t.Fatalf("diff = %+v, want the image change marked admission", pv.Requests[0].Diff)
		}
		if resp := st.execute(t, op, p.Name, confirmed(pv, false)); resp.Result != uiexec.ResultRefused || reasonsOf(resp.Refusals)[0] != "NeedsConfirmation" {
			t.Fatalf("unconfirmed = %+v", resp)
		}
		got := &appsv1.Deployment{}
		_ = admin.Get(ctx, client.ObjectKey{Namespace: ns, Name: "api"}, got)
		if *got.Spec.Replicas != 1 {
			t.Fatal("an unconfirmed execution scaled the Deployment")
		}
		if resp := st.execute(t, op, p.Name, confirmed(pv, true)); resp.Phase != "Executed" {
			t.Fatalf("confirmed = %+v", resp)
		}
	})

	t.Run("T17 a request that could not be checked stops execution until it is approved", func(t *testing.T) {
		ns := uiNamespace(t, "e2e-dep")
		create := labelledDeployment("late", ns, 1, "example.com/late:1")
		b, _ := json.Marshal(create)
		var obj map[string]any
		_ = json.Unmarshal(b, &obj)
		obj["apiVersion"], obj["kind"] = "apps/v1", "Deployment"
		delete(obj, "status")
		b, _ = json.Marshal(obj)
		createReq := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Body: string(b)}}
		scale := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Name: "late",
			PatchType: v1.PatchTypeMergePatch, Body: `{"spec":{"replicas":3}}`}}
		p := createAPIProposal(t, createReq, scale)
		pv := st.preview(t, op, p.Name)
		if pv.Requests[1].DryRun.OK {
			t.Fatalf("the scale dry-ran before its Deployment exists: %+v", pv.Requests[1].DryRun)
		}
		resp := st.execute(t, op, p.Name, confirmed(pv, true))
		if resp.Result != uiexec.ResultPaused || resp.StoppedBefore == nil || *resp.StoppedBefore != 1 || resp.StopReason == "" {
			t.Fatalf("response = %+v, want a stop before request 1", resp)
		}
		if next := st.preview(t, op, p.Name); !next.Requests[1].DryRun.OK || len(next.Reasons) == 0 || next.Reasons[0].Source != proposal.SourceAdmission {
			t.Errorf("the next preview = %+v, want the webhook's change flagged", next)
		}
		d := &appsv1.Deployment{}
		if err := admin.Get(ctx, client.ObjectKey{Namespace: ns, Name: "late"}, d); err != nil || *d.Spec.Replicas != 1 {
			t.Errorf("the Deployment = %v (%v): the first request should have run and the scale should not", d.Spec.Replicas, err)
		}
	})
}
