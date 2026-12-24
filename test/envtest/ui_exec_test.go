//go:build envtest

package envtest

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	admissionv1 "k8s.io/api/admission/v1"
	admissionregistrationv1 "k8s.io/api/admissionregistration/v1"
	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/util/intstr"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
	"github.com/kaddieorg/kaddie/pkg/version"
	"github.com/kaddieorg/kaddie/test/mocks/mutatingwebhook"
)

func writesOf(calls []kubeCall) []kubeCall {
	var out []kubeCall
	for _, c := range calls {
		if c.liveWrite() {
			out = append(out, c)
		}
	}
	return out
}

func objectWritesOf(calls []kubeCall) []kubeCall {
	var out []kubeCall
	for _, c := range writesOf(calls) {
		if !c.statusWrite() {
			out = append(out, c)
		}
	}
	return out
}

func dryRunWritesOf(calls []kubeCall) []kubeCall {
	var out []kubeCall
	for _, c := range calls {
		if c.dryRun() {
			out = append(out, c)
		}
	}
	return out
}

func outcomes(rs []uiexec.RequestResult) []string {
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

// assertViewerCallsOnly checks what U1 and base §7.1 require of every call:
// the viewer's own bearer token, a kaddie-ui User-Agent, and no
// impersonation.
func assertViewerCallsOnly(t *testing.T, token string, calls []kubeCall) {
	t.Helper()
	if len(calls) == 0 {
		t.Fatal("kaddie-ui made no calls to the API server")
	}
	for _, c := range calls {
		if c.Authorization != "Bearer "+token {
			t.Errorf("%s %s carried another credential than the viewer's token", c.Method, c.Path)
		}
		if c.Impersonating {
			t.Errorf("%s %s impersonates", c.Method, c.Path)
		}
		if !strings.HasPrefix(c.UserAgent, "kaddie-ui/"+version.Version) {
			t.Errorf("%s %s has User-Agent %q", c.Method, c.Path, c.UserAgent)
		}
	}
}

func TestT17_UT6_ExecutesEveryRequestAsTheOperator(t *testing.T) {
	rig := newUIRig(t, "happy", nil)
	token, user := uiOperator(t, "happy", operatorRules()...)
	ns := rig.ns
	mustCreateCM(t, ns, "b", "old")
	mustCreateCM(t, ns, "c", "gone")
	p := createProposal(t, cmCreate(ns, "a", "new"), cmPatch(ns, "b", "patched"), cmDelete(ns, "c"))

	mark := rig.rec.mark()
	pv := rig.preview(t, token, p.Name)
	previewCalls := rig.rec.since(mark)
	if pv.UID != string(p.UID) || len(pv.CanAct) != 0 || len(pv.Requests) != 3 || pv.HighRisk || len(pv.PreviewHash) != 64 {
		t.Fatalf("preview = %+v", pv)
	}
	for i, rp := range pv.Requests {
		if !rp.Resolved || !rp.DryRun.OK || rp.LikelyToFail || len(rp.Diff) == 0 {
			t.Errorf("request %d preview = %+v", i, rp)
		}
	}
	if writes := writesOf(previewCalls); len(writes) != 0 {
		t.Errorf("the preview wrote: %+v", writes)
	}
	if got := len(dryRunWritesOf(previewCalls)); got != 3 {
		t.Errorf("the preview made %d dry runs, want 3", got)
	}
	for _, c := range previewCalls {
		if strings.Contains(c.UserAgent, "kaddie-proposal") {
			t.Errorf("a preview call carries the execution suffix: %q", c.UserAgent)
		}
	}
	if _, ok := getCM(t, ns, "a"); ok {
		t.Fatal("the preview created ConfigMap a")
	}

	mark = rig.rec.mark()
	resp := rig.execute(t, token, p.Name, confirmed(pv, false))
	calls := rig.rec.since(mark)
	if resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" || len(resp.Results) != 3 ||
		resp.StatusRecorded == nil || !*resp.StatusRecorded {
		t.Fatalf("response = %+v", resp)
	}
	assertViewerCallsOnly(t, token, calls)

	stored := getProposal(t, p.Name)
	var writes, statusWrites []kubeCall
	for _, w := range writesOf(calls) {
		if w.statusWrite() {
			statusWrites = append(statusWrites, w)
		} else {
			writes = append(writes, w)
		}
	}
	if len(statusWrites) != 1 {
		t.Errorf("%d status writes, want 1", len(statusWrites))
	}
	wantWrites := []struct{ method, path string }{
		{http.MethodPost, "/api/v1/namespaces/" + ns + "/configmaps"},
		{http.MethodPatch, "/api/v1/namespaces/" + ns + "/configmaps/b"},
		{http.MethodDelete, "/api/v1/namespaces/" + ns + "/configmaps/c"},
	}
	if len(writes) != len(wantWrites) {
		t.Fatalf("%d writes, want 3: %+v", len(writes), writes)
	}
	suffix := "kaddie-ui/" + version.Version + " kaddie-proposal/" + string(p.UID)
	for i, w := range writes {
		if w.Method != wantWrites[i].method || w.Path != wantWrites[i].path {
			t.Errorf("write %d = %s %s, want %s %s", i, w.Method, w.Path, wantWrites[i].method, wantWrites[i].path)
		}
		if w.UserAgent != suffix {
			t.Errorf("write %d User-Agent = %q, want %q", i, w.UserAgent, suffix)
		}
		if want := stored.Spec.API.Requests[i].Body; string(w.Body) != want {
			t.Errorf("write %d body = %q, want the stored %q", i, w.Body, want)
		}
	}
	if writes[1].ContentType != string(v1.PatchTypeMergePatch) || writes[0].ContentType != "application/json" {
		t.Errorf("content types = %q, %q", writes[0].ContentType, writes[1].ContentType)
	}

	if cm, ok := getCM(t, ns, "a"); !ok || cm.Data["k"] != "new" {
		t.Errorf("ConfigMap a = %+v, %v", cm, ok)
	}
	if cm, _ := getCM(t, ns, "b"); cm.Data["k"] != "patched" {
		t.Errorf("ConfigMap b = %+v", cm)
	}
	if _, ok := getCM(t, ns, "c"); ok {
		t.Error("ConfigMap c still exists")
	}

	ex := stored.Status.Execution
	if ex == nil || ex.Phase != "Executed" || ex.ActedBy != user || ex.ActedAt == nil || len(ex.Results) != 3 {
		t.Fatalf("status.execution = %+v, want Executed by %s", ex, user)
	}
	for i, r := range ex.Results {
		if *r.Index != int64(i) || r.Outcome != "Succeeded" {
			t.Errorf("result %d = %+v", i, r)
		}
	}

	if got := rig.counter(t, "kaddie_ui_executions_total", "type", "Api", "outcome", "Executed"); got != 1 {
		t.Errorf("executions_total{Executed} = %v, want 1", got)
	}
	if got := rig.counter(t, "kaddie_ui_previews_total", "outcome", "Ok"); got < 1 {
		t.Errorf("previews_total{Ok} = %v", got)
	}

	// ui §10.2: one log line per executed request, never a token, body or diff.
	logs := rig.logs.String()
	lines := 0
	for _, line := range strings.Split(logs, "\n") {
		if !strings.Contains(line, `"execute request"`) {
			continue
		}
		lines++
		var rec map[string]any
		if err := json.Unmarshal([]byte(line), &rec); err != nil {
			t.Fatal(err)
		}
		if rec["outcome"] != "Succeeded" || rec["apiStatus"] == nil || rec["index"] == nil {
			t.Errorf("log line = %s", line)
		}
	}
	if lines != 3 {
		t.Errorf("%d execution log lines, want 3:\n%s", lines, logs)
	}
	for _, secret := range []string{token, "Bearer", "patched", `"new"`, "spec.replicas"} {
		if strings.Contains(logs, secret) {
			t.Errorf("the logs hold %q", secret)
		}
	}
}

func TestT18_UT7_DeniedSecondRequestStopsBeforeItAndDismissSkipsTheRest(t *testing.T) {
	rig := newUIRig(t, "denied", nil)
	rulesWithoutServices := operatorRules()
	token, user := uiOperator(t, "denied", rulesWithoutServices...)
	ns := rig.ns
	svc := &corev1.Service{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: "svc"},
		Spec: corev1.ServiceSpec{Ports: []corev1.ServicePort{{Port: 80, TargetPort: intstr.FromInt32(80)}}}}
	if err := k8s.Create(ctx, svc); err != nil {
		t.Fatal(err)
	}
	denied := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "v1", Resource: "services", Namespace: ns, Name: "svc",
		PatchType: v1.PatchTypeMergePatch, Body: `{"metadata":{"labels":{"x":"y"}}}`}}
	p := createProposal(t, cmCreate(ns, "one", "1"), denied, cmCreate(ns, "three", "3"))

	pv := rig.preview(t, token, p.Name)
	if len(pv.CanAct) != 0 {
		t.Fatalf("canAct = %+v", pv.CanAct)
	}
	if rp := pv.Requests[1]; rp.DryRun.OK || !rp.DryRun.Forbidden || rp.LikelyToFail || rp.DryRun.Status != 403 || rp.DryRun.Message == "" {
		t.Errorf("the denied request's preview = %+v, want a forbidden dry run, not marked likelyToFail", rp)
	}
	if !pv.Requests[0].DryRun.OK || !pv.Requests[2].DryRun.OK || pv.Requests[0].LikelyToFail {
		t.Errorf("the others should dry-run fine: %+v", pv.Requests)
	}

	resp := rig.execute(t, token, p.Name, confirmed(pv, false))
	assertStoppedBefore(t, resp, 1)
	if !strings.Contains(strings.ToLower(resp.StopReason), "forbidden") {
		t.Errorf("stopReason = %q, want the API server's forbidden", resp.StopReason)
	}
	if _, ok := getCM(t, ns, "one"); !ok {
		t.Error("the first request did not run")
	}
	assertStarted(t, p.Name, user, 1)

	pv = rig.preview(t, token, p.Name)
	mark := rig.rec.mark()
	resp = rig.execute(t, token, p.Name, confirmed(pv, false))
	assertStoppedBefore(t, resp, 1)
	if resp.StatusRecorded == nil || !*resp.StatusRecorded {
		t.Errorf("response = %+v: nothing needed recording", resp)
	}
	if w := writesOf(rig.rec.since(mark)); len(w) != 0 {
		t.Errorf("continuing past a request that still can't be checked wrote: %+v", w)
	}

	status, dr := rig.dismiss(t, token, p.Name, string(p.UID))
	if status != http.StatusOK || dr.Result != uiexec.ResultStopped {
		t.Fatalf("dismiss = %d %+v, want Stopped", status, dr)
	}
	ex := getProposal(t, p.Name).Status.Execution
	if ex == nil || ex.Phase != "PartiallyExecuted" || ex.ActedBy != user || !slices.Equal(recordedOutcomes(ex), []string{"Succeeded", "Skipped", "Skipped"}) {
		t.Fatalf("status.execution = %+v", ex)
	}
	if _, ok := getCM(t, ns, "three"); ok {
		t.Error("the third request ran")
	}
	if got := rig.counter(t, "kaddie_ui_executions_total", "type", "Api", "outcome", "PartiallyExecuted"); got != 1 {
		t.Errorf("executions_total{PartiallyExecuted} = %v, want the stop counted once, by the dismissal", got)
	}
}

func assertStoppedBefore(t *testing.T, resp uiexec.ExecuteResponse, index int) {
	t.Helper()
	if resp.Result != uiexec.ResultPaused || resp.Phase != "" || resp.StoppedBefore == nil || *resp.StoppedBefore != index ||
		resp.StopReason == "" || len(resp.Results) != index {
		t.Fatalf("response = %+v, want a stop before request %d", resp, index)
	}
}

// assertStarted checks the record of an open proposal with n requests applied.
func assertStarted(t *testing.T, name, user string, n int) {
	t.Helper()
	ex := getProposal(t, name).Status.Execution
	if ex == nil || ex.Phase != "" || ex.ActedBy != user || ex.ActedAt == nil ||
		!slices.Equal(recordedOutcomes(ex), slices.Repeat([]string{"Succeeded"}, n)) {
		t.Fatalf("status.execution = %+v, want %d applied and no phase", ex, n)
	}
}

func recordedOutcomes(ex *v1.ExecutionStatus) []string {
	var out []string
	for _, r := range ex.Results {
		out = append(out, string(r.Outcome))
	}
	return out
}

func TestT19_UT8_ExecuteIsRefusedWithAReason(t *testing.T) {
	cases := []struct {
		name  string
		want  string
		rig   func(*testing.T) *uiRig
		setup func(t *testing.T, p *v1.SREProposal)
		prop  func(ns string) *v1.SREProposal
		token func(t *testing.T) string
	}{
		{name: "expired", want: "Expired", rig: func(t *testing.T) *uiRig {
			return newUIRig(t, "refuse-exp", func(d *uiexec.Deps) {
				d.ProposalExpirySeconds = 3600
				d.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
			})
		}},
		{name: "already has an outcome", want: "NotOpen", setup: func(t *testing.T, p *v1.SREProposal) { dismiss(t, p.Name, time.Now()) }},
		{name: "ExecutionPaused", want: "ExecutionPaused", setup: func(t *testing.T, _ *v1.SREProposal) { setMode(t, v1.ModeExecutionPaused) }},
		{name: "Halted", want: "Halted", setup: func(t *testing.T, _ *v1.SREProposal) { setMode(t, v1.ModeHalted) }},
		{name: "SREConfig missing", want: "Halted", setup: func(t *testing.T, _ *v1.SREProposal) { deleteSREConfig(t) }},
		{name: "SREConfig unreadable by the viewer", want: "Halted", token: func(t *testing.T) string {
			tok, _ := uiOperator(t, "refuse-noconfig", slices.DeleteFunc(operatorRules(), func(r rbacv1.PolicyRule) bool { return r.Resources[0] == "sreconfigs" })...)
			return tok
		}},
		{name: "a Git proposal", want: "GitProposal", prop: func(string) *v1.SREProposal { return gitProposal(createEdit("a.yaml", "x")) }},
	}
	for i, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tag := "refuse-" + string(rune('a'+i))
			var rig *uiRig
			if tc.rig != nil {
				rig = tc.rig(t)
			} else {
				rig = newUIRig(t, tag, nil)
			}
			token, _ := uiOperator(t, tag, operatorRules()...)
			if tc.token != nil {
				token = tc.token(t)
			}
			var p *v1.SREProposal
			if tc.prop != nil {
				p = tc.prop(rig.ns)
				if err := k8s.Create(ctx, p); err != nil {
					t.Fatal(err)
				}
				t.Cleanup(func() {
					_ = k8s.Delete(ctx, &v1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: systemNamespace}})
				})
			} else {
				p = createProposal(t, cmCreate(rig.ns, "x", "1"))
			}
			if tc.setup != nil {
				tc.setup(t, p)
			}

			mark := rig.rec.mark()
			pv := rig.preview(t, token, p.Name)
			if len(pv.CanAct) == 0 || pv.CanAct[0].Reason != tc.want || pv.CanAct[0].Explanation == "" {
				t.Fatalf("canAct = %+v, want %s first", pv.CanAct, tc.want)
			}
			for _, rp := range pv.Requests {
				if rp.DryRun.OK || rp.DryRun.Reason != "NotPreviewed" {
					t.Errorf("a proposal that can't be acted on was previewed: %+v", rp)
				}
			}
			if dr := dryRunWritesOf(rig.rec.since(mark)); len(dr) != 0 {
				t.Errorf("a proposal that can't be acted on was dry-run: %+v", dr)
			}

			mark = rig.rec.mark()
			resp := rig.execute(t, token, p.Name, confirmed(pv, true))
			if resp.Result != uiexec.ResultRefused || len(resp.Refusals) == 0 || resp.Refusals[0].Reason != tc.want {
				t.Fatalf("response = %+v, want Refused %s", resp, tc.want)
			}
			if w := writesOf(rig.rec.since(mark)); len(w) != 0 {
				t.Errorf("a refused execution wrote: %+v", w)
			}
			if _, ok := getCM(t, rig.ns, "x"); ok {
				t.Error("a refused execution created ConfigMap x")
			}
			if got := rig.counter(t, "kaddie_ui_execution_refused_total", "reason", tc.want); got != 1 {
				t.Errorf("execution_refused_total{%s} = %v, want 1", tc.want, got)
			}
			if tc.name != "already has an outcome" {
				if ex := getProposal(t, p.Name).Status.Execution; ex != nil {
					t.Errorf("a refused execution recorded %+v", ex)
				}
			}
		})
	}
}

func TestT19_UT8_AnOutcomeIsNeverWrittenTwice(t *testing.T) {
	rig := newUIRig(t, "twice", nil)
	token, _ := uiOperator(t, "twice", operatorRules()...)
	p := createProposal(t, cmCreate(rig.ns, "once", "1"))
	pv := rig.preview(t, token, p.Name)
	if resp := rig.execute(t, token, p.Name, confirmed(pv, false)); resp.Phase != "Executed" {
		t.Fatalf("first execution = %+v", resp)
	}
	first := getProposal(t, p.Name).Status.Execution

	mark := rig.rec.mark()
	resp := rig.execute(t, token, p.Name, confirmed(pv, false))
	if resp.Result != uiexec.ResultRefused || reasonsOf(resp.Refusals)[0] != "NotOpen" {
		t.Fatalf("second execution = %+v, want Refused NotOpen", resp)
	}
	if w := writesOf(rig.rec.since(mark)); len(w) != 0 {
		t.Errorf("the second execution wrote: %+v", w)
	}
	after := getProposal(t, p.Name).Status.Execution
	if after.Phase != first.Phase || !after.ActedAt.Equal(first.ActedAt) {
		t.Errorf("status.execution was rewritten: %+v then %+v", first, after)
	}
}

func TestT19_UT8_HighRiskIsNeverRefusedOnlyConfirmed(t *testing.T) {
	rig := newUIRig(t, "highrisk", nil)
	token, _ := uiOperator(t, "highrisk", operatorRules()...)
	dep := `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"hr","namespace":"` + rig.ns + `"},` +
		`"spec":{"selector":{"matchLabels":{"a":"b"}},"template":{"metadata":{"labels":{"a":"b"}},"spec":{"containers":[{"name":"c","image":"example.com/c:1"}]}}}}`
	p := createProposal(t, v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "apps/v1", Resource: "deployments", Namespace: rig.ns, Body: dep}})

	pv := rig.preview(t, token, p.Name)
	if len(pv.CanAct) != 0 {
		t.Fatalf("being high risk made it unactionable: %+v", pv.CanAct)
	}
	if !pv.HighRisk || len(pv.Static) == 0 || len(pv.Reasons) == 0 || pv.Static[0].Reason != proposal.WorkloadField {
		t.Fatalf("preview = %+v, want a high-risk WorkloadField finding", pv)
	}
	if !pv.Requests[0].DryRun.OK {
		t.Errorf("a high-risk proposal still previews: %+v", pv.Requests[0])
	}

	mark := rig.rec.mark()
	resp := rig.execute(t, token, p.Name, confirmed(pv, false))
	if resp.Result != uiexec.ResultRefused || reasonsOf(resp.Refusals)[0] != "NeedsConfirmation" {
		t.Fatalf("unconfirmed = %+v, want Refused NeedsConfirmation", resp)
	}
	if w := writesOf(rig.rec.since(mark)); len(w) != 0 {
		t.Errorf("an unconfirmed execution wrote: %+v", w)
	}

	resp = rig.execute(t, token, p.Name, confirmed(pv, true))
	if resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" {
		t.Fatalf("confirmed = %+v", resp)
	}
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: rig.ns, Name: "hr"}, &appsv1.Deployment{}); err != nil {
		t.Errorf("the confirmed execution did not create the Deployment: %v", err)
	}
	if got := rig.counter(t, "kaddie_ui_high_risk_confirmations_total", "type", "Api", "action", "Execute"); got != 1 {
		t.Errorf("high_risk_confirmations_total = %v, want 1", got)
	}
}

func TestT19_UT19_DismissIsAllowedWhenPausedAndOnHighRisk(t *testing.T) {
	rig := newUIRig(t, "dismiss", nil)
	token, user := uiOperator(t, "dismiss", operatorRules()...)
	p := createProposal(t, cmCreate(rig.ns, "d", "1"))

	setMode(t, v1.ModeExecutionPaused)
	pv := rig.preview(t, token, p.Name)
	if len(pv.CanAct) != 1 || pv.CanAct[0].Reason != "ExecutionPaused" {
		t.Fatalf("canAct = %+v", pv.CanAct)
	}
	if resp := rig.execute(t, token, p.Name, confirmed(pv, true)); resp.Result != uiexec.ResultRefused {
		t.Fatalf("execute while paused = %+v", resp)
	}
	mark := rig.rec.mark()
	status, resp := rig.dismiss(t, token, p.Name, string(p.UID))
	if status != http.StatusOK || resp.Result != uiexec.ResultDismissed {
		t.Fatalf("dismiss while paused = %d %+v", status, resp)
	}
	assertViewerCallsOnly(t, token, rig.rec.since(mark))
	for _, c := range writesOf(rig.rec.since(mark)) {
		if !strings.HasSuffix(c.Path, "/sreproposals/"+p.Name+"/status") {
			t.Errorf("dismiss wrote %s %s, want only the status write", c.Method, c.Path)
		}
	}
	ex := getProposal(t, p.Name).Status.Execution
	if ex == nil || ex.Phase != "Dismissed" || ex.ActedBy != user || ex.ActedAt == nil || len(ex.Results) != 0 {
		t.Fatalf("status.execution = %+v", ex)
	}
	if status, resp := rig.dismiss(t, token, p.Name, string(p.UID)); status != http.StatusOK || resp.Result != uiexec.ResultRefused || resp.Refusals[0].Reason != "NotOpen" {
		t.Errorf("dismissing twice = %d %+v, want Refused NotOpen", status, resp)
	}
	if got := rig.counter(t, "kaddie_ui_executions_total", "type", "Api", "outcome", "Dismissed"); got != 1 {
		t.Errorf("executions_total{Dismissed} = %v, want 1", got)
	}

	setMode(t, v1.ModeEnabled)
	risky := createProposal(t, v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "v1", Resource: "secrets", Namespace: rig.ns, Name: "s",
		PatchType: v1.PatchTypeMergePatch, Body: `{"data":{"k":"dg=="}}`}})
	if pv := rig.preview(t, token, risky.Name); !pv.HighRisk {
		t.Fatalf("the secret patch is not high risk: %+v", pv)
	}
	if status, resp := rig.dismiss(t, token, risky.Name, string(risky.UID)); status != http.StatusOK || resp.Result != uiexec.ResultDismissed {
		t.Errorf("dismissing a high-risk proposal = %d %+v", status, resp)
	}
}

func TestT19_UT19_DismissRefusals(t *testing.T) {
	rig := newUIRig(t, "dismiss-refuse", func(d *uiexec.Deps) {
		d.ProposalExpirySeconds = 3600
	})
	token, _ := uiOperator(t, "dismiss-refuse", operatorRules()...)

	p := createProposal(t, cmCreate(rig.ns, "x", "1"))
	setMode(t, v1.ModeHalted)
	if status, resp := rig.dismiss(t, token, p.Name, string(p.UID)); status != http.StatusOK || resp.Result != uiexec.ResultRefused || resp.Refusals[0].Reason != "Halted" {
		t.Errorf("halted = %d %+v", status, resp)
	}
	deleteSREConfig(t)
	if status, resp := rig.dismiss(t, token, p.Name, string(p.UID)); status != http.StatusOK || resp.Result != uiexec.ResultRefused || resp.Refusals[0].Reason != "Halted" {
		t.Errorf("SREConfig missing = %d %+v", status, resp)
	}
	setMode(t, v1.ModeEnabled)
	if ex := getProposal(t, p.Name).Status.Execution; ex != nil {
		t.Errorf("a refused dismissal recorded %+v", ex)
	}

	if status, _ := rig.dismiss(t, token, p.Name, "not-the-uid"); status != http.StatusNotFound {
		t.Errorf("a wrong uid = %d, want 404", status)
	}

	git := gitProposal(createEdit("a.yaml", "x"))
	if err := k8s.Create(ctx, git); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8s.Delete(ctx, git) })
	if status, resp := rig.dismiss(t, token, git.Name, string(git.UID)); status != http.StatusOK || resp.Result != uiexec.ResultRefused || resp.Refusals[len(resp.Refusals)-1].Reason != "GitProposal" {
		t.Errorf("a Git proposal = %d %+v", status, resp)
	}

	late := newUIRig(t, "dismiss-late", func(d *uiexec.Deps) {
		d.ProposalExpirySeconds = 3600
		d.Now = func() time.Time { return time.Now().Add(2 * time.Hour) }
	})
	if status, resp := late.dismiss(t, token, p.Name, string(p.UID)); status != http.StatusOK || resp.Result != uiexec.ResultRefused || resp.Refusals[0].Reason != "Expired" {
		t.Errorf("expired = %d %+v", status, resp)
	}

	dismiss(t, p.Name, time.Now())
	if status, resp := rig.dismiss(t, token, p.Name, string(p.UID)); status != http.StatusOK || resp.Result != uiexec.ResultRefused || resp.Refusals[0].Reason != "NotOpen" {
		t.Errorf("already has an outcome = %d %+v", status, resp)
	}
}

func TestUT10_ChangedTargetReturnsANewPreviewAndWritesNothing(t *testing.T) {
	rig := newUIRig(t, "changed", nil)
	token, _ := uiOperator(t, "changed", operatorRules()...)
	ns := rig.ns
	mustCreateCM(t, ns, "b", "old")
	p := createProposal(t, cmPatch(ns, "b", "patched"))

	pv := rig.preview(t, token, p.Name)
	if len(pv.Requests[0].Diff) != 1 || string(pv.Requests[0].Diff[0].Before) != `"old"` {
		t.Fatalf("preview diff = %+v", pv.Requests[0].Diff)
	}

	cm, _ := getCM(t, ns, "b")
	cm.Data["k"] = "tampered"
	if err := k8s.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}

	mark := rig.rec.mark()
	resp := rig.execute(t, token, p.Name, confirmed(pv, false))
	if resp.Result != uiexec.ResultChanged || resp.Preview == nil {
		t.Fatalf("response = %+v, want Changed with a preview", resp)
	}
	if resp.Preview.PreviewHash == pv.PreviewHash || string(resp.Preview.Requests[0].Diff[0].Before) != `"tampered"` {
		t.Errorf("the new preview is not about the changed target: %+v", resp.Preview.Requests[0].Diff)
	}
	if w := writesOf(rig.rec.since(mark)); len(w) != 0 {
		t.Errorf("a changed preview wrote: %+v", w)
	}
	if cm, _ := getCM(t, ns, "b"); cm.Data["k"] != "tampered" {
		t.Errorf("ConfigMap b = %+v, want untouched", cm.Data)
	}
	if ex := getProposal(t, p.Name).Status.Execution; ex != nil {
		t.Errorf("a changed preview recorded %+v", ex)
	}
	if got := rig.counter(t, "kaddie_ui_execution_hash_mismatch_total"); got != 1 {
		t.Errorf("hash_mismatch_total = %v, want 1", got)
	}

	fresh := *resp.Preview
	bad := confirmed(fresh, false)
	bad.PreviewHash = strings.Repeat("0", 64)
	if resp := rig.execute(t, token, p.Name, bad); resp.Result != uiexec.ResultChanged {
		t.Fatalf("tampered hash = %+v, want Changed", resp)
	}
	bad = confirmed(fresh, false)
	bad.UID = "not-the-uid"
	if resp := rig.execute(t, token, p.Name, bad); resp.Result != uiexec.ResultChanged {
		t.Fatalf("other uid = %+v, want Changed", resp)
	}
	bad = confirmed(fresh, false)
	bad.ResourceVersion = "1"
	if resp := rig.execute(t, token, p.Name, bad); resp.Result != uiexec.ResultChanged {
		t.Fatalf("other resourceVersion = %+v, want Changed", resp)
	}
	if got := rig.counter(t, "kaddie_ui_execution_hash_mismatch_total"); got != 4 {
		t.Errorf("hash_mismatch_total = %v, want 4", got)
	}
	if cm, _ := getCM(t, ns, "b"); cm.Data["k"] != "tampered" {
		t.Fatal("a refused execution changed ConfigMap b")
	}

	resp = rig.execute(t, token, p.Name, confirmed(fresh, false))
	if resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" {
		t.Fatalf("re-confirmed = %+v", resp)
	}
	if cm, _ := getCM(t, ns, "b"); cm.Data["k"] != "patched" {
		t.Errorf("ConfigMap b = %+v, want patched", cm.Data)
	}
}

func TestUT10_ARequiredFieldMissingIsABadRequest(t *testing.T) {
	rig := newUIRig(t, "badreq", nil)
	token, _ := uiOperator(t, "badreq", operatorRules()...)
	p := createProposal(t, cmCreate(rig.ns, "x", "1"))
	for name, body := range map[string]any{
		"no hash":  uiexec.ExecuteRequest{UID: "u", ResourceVersion: "1"},
		"no uid":   uiexec.ExecuteRequest{ResourceVersion: "1", PreviewHash: "h"},
		"not JSON": "nope",
	} {
		if status, _ := rig.call(t, token, "/api/proposals/"+p.Name+"/execute", body); status != http.StatusBadRequest {
			t.Errorf("%s: status %d, want 400", name, status)
		}
	}
	if status, _ := rig.call(t, token, "/api/proposals/"+p.Name+"/dismiss", uiexec.DismissRequest{}); status != http.StatusBadRequest {
		t.Errorf("dismiss without uid: status %d, want 400", status)
	}
}

func TestUIExec_NeedsAViewerToken(t *testing.T) {
	rig := newUIRig(t, "notoken", nil)
	full := uiexec.ExecuteRequest{UID: "u", ResourceVersion: "1", PreviewHash: "h"}
	p := createProposal(t, cmCreate(rig.ns, "x", "1"))
	for _, path := range []string{"preview", "execute", "dismiss"} {
		mark := rig.rec.mark()
		if status, _ := rig.call(t, "", "/api/proposals/"+p.Name+"/"+path, full); status != http.StatusUnauthorized {
			t.Errorf("%s without a token: status %d, want 401", path, status)
		}
		if status, b := rig.call(t, "not-a-token", "/api/proposals/"+p.Name+"/"+path, full); status != http.StatusUnauthorized ||
			!strings.Contains(string(b), `"Unauthenticated"`) || strings.Contains(string(b), "not-a-token") {
			t.Errorf("%s with a rejected token: status %d, body %s", path, status, b)
		}
		if w := writesOf(rig.rec.since(mark)); len(w) != 0 {
			t.Errorf("%s wrote without a valid token: %+v", path, w)
		}
	}
	if status, _ := rig.call(t, "x", "/api/proposals/Not_A_Name/preview", nil); status != http.StatusBadRequest {
		t.Errorf("a bad proposal name: status %d, want 400", status)
	}
}

func TestT20_T22_UT9_SendsTheStoredBytesIncludingA64KiBBody(t *testing.T) {
	rig := newUIRig(t, "bytes", nil)
	token, _ := uiOperator(t, "bytes", operatorRules()...)
	ns := rig.ns

	oddlyFormattedHead := "{ \"kind\" : \"ConfigMap\",\n\t\"apiVersion\":\"v1\" , \"metadata\":{\"namespace\":\"" + ns + "\",\"name\":\"big\"},\n" +
		"  \"data\" : { \"u\" : \"caf\\u00e9 café \\/ ✓\" , \"k\" : \""
	tail := "\" }\n}\n"
	body := oddlyFormattedHead + strings.Repeat("a", 65536-len(oddlyFormattedHead)-len(tail)) + tail
	if len(body) != 65536 {
		t.Fatalf("the test body is %d bytes", len(body))
	}
	small := "{\"apiVersion\" :\"v1\",\"kind\":\"ConfigMap\",   \"metadata\":{\"name\":\"small\",\"namespace\":\"" + ns + "\"}}"
	p := createProposal(t,
		v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Body: body}},
		v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Body: small}},
	)
	stored := getProposal(t, p.Name)
	if stored.Spec.API.Requests[0].Body != body {
		t.Fatal("the API server did not store the body as sent")
	}

	pv := rig.preview(t, token, p.Name)
	if pv.HighRisk || !pv.Requests[0].DryRun.OK {
		t.Fatalf("preview = %+v", pv)
	}
	mark := rig.rec.mark()
	if resp := rig.execute(t, token, p.Name, confirmed(pv, false)); resp.Phase != "Executed" {
		t.Fatalf("response = %+v", resp)
	}
	calls := rig.rec.since(mark)
	writes := objectWritesOf(calls)
	if len(writes) != 2 {
		t.Fatalf("%d writes, want 2", len(writes))
	}
	for i, w := range writes {
		if !bytes.Equal(w.Body, []byte(stored.Spec.API.Requests[i].Body)) {
			t.Errorf("write %d: %d bytes sent, the stored request has %d, or they differ", i, len(w.Body), len(stored.Spec.API.Requests[i].Body))
		}
	}
	for _, c := range dryRunWritesOf(calls) {
		found := false
		for _, r := range stored.Spec.API.Requests {
			found = found || string(c.Body) == r.Body
		}
		if !found {
			t.Errorf("a dry run sent bytes that are no stored request")
		}
	}
	cm, ok := getCM(t, ns, "big")
	if !ok || len(cm.Data["k"]) != 65536-len(oddlyFormattedHead)-len(tail) || cm.Data["u"] != "café café / ✓" {
		t.Errorf("ConfigMap big = %v (found %v)", len(cm.Data["k"]), ok)
	}
}

func TestT11_UnresolvableRequestsAreRefusedBeforeAnyDryRun(t *testing.T) {
	rig := newUIRig(t, "unresolv", nil)
	token, _ := uiOperator(t, "unresolv", operatorRules()...)
	ns := rig.ns
	bad := map[string]v1.APIRequest{
		"a resource the cluster does not serve": {RequestFields: v1.RequestFields{Verb: "delete", APIVersion: "apps/v1", Resource: "widgets", Namespace: ns, Name: "w"}},
		"a group version it does not serve":     {RequestFields: v1.RequestFields{Verb: "delete", APIVersion: "gone.example.com/v1", Resource: "things", Namespace: ns, Name: "w"}},
		"a namespaced resource with no namespace": {RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "v1", Resource: "configmaps", Name: "b",
			PatchType: v1.PatchTypeMergePatch, Body: `{"data":{}}`}},
		"a cluster-scoped resource with a namespace": {RequestFields: v1.RequestFields{Verb: "delete", APIVersion: "v1", Resource: "nodes", Namespace: ns, Name: "n"}},
		"an unknown subresource": {RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "v1", Resource: "configmaps", Subresource: "nope", Namespace: ns, Name: "b",
			PatchType: v1.PatchTypeMergePatch, Body: `{"data":{}}`}},
	}
	for name, req := range bad {
		t.Run(name, func(t *testing.T) {
			p := createProposal(t, cmCreate(ns, "first", "1"), req)
			mark := rig.rec.mark()
			pv := rig.preview(t, token, p.Name)
			if len(pv.CanAct) != 1 || pv.CanAct[0].Reason != "Unresolvable" || !strings.Contains(pv.CanAct[0].Explanation, "Request 1") {
				t.Fatalf("canAct = %+v, want one Unresolvable naming request 1", pv.CanAct)
			}
			if !pv.Requests[0].Resolved || pv.Requests[1].Resolved {
				t.Errorf("resolved = %v, %v, want true, false", pv.Requests[0].Resolved, pv.Requests[1].Resolved)
			}
			if dr := dryRunWritesOf(rig.rec.since(mark)); len(dr) != 0 {
				t.Errorf("dry runs ran for a proposal with an unresolvable request: %+v", dr)
			}
			mark = rig.rec.mark()
			resp := rig.execute(t, token, p.Name, confirmed(pv, true))
			if resp.Result != uiexec.ResultRefused || reasonsOf(resp.Refusals)[0] != "Unresolvable" {
				t.Fatalf("execute = %+v, want Refused Unresolvable", resp)
			}
			if w := writesOf(rig.rec.since(mark)); len(w) != 0 {
				t.Errorf("wrote %+v", w)
			}
			if _, ok := getCM(t, ns, "first"); ok {
				t.Error("the first request ran")
			}
		})
	}
}

func TestT11_AnAddressThatEscapesItsSegmentIsNeverSent(t *testing.T) {
	rig := newUIRig(t, "escape", nil)
	token, _ := uiOperator(t, "escape", operatorRules()...)
	for name, req := range map[string]v1.APIRequest{
		"a delete with no name would be a deletecollection": {RequestFields: v1.RequestFields{Verb: "delete", APIVersion: "v1", Resource: "configmaps", Namespace: rig.ns}},
		"a name that climbs": {RequestFields: v1.RequestFields{Verb: "delete", APIVersion: "v1", Resource: "configmaps", Namespace: rig.ns, Name: ".."}},
		"a subresource that reaches another object": {RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "v1", Resource: "configmaps", Subresource: "../../x/y",
			Namespace: rig.ns, Name: "b", PatchType: v1.PatchTypeMergePatch, Body: `{}`}},
	} {
		p := &v1.SREProposal{ObjectMeta: metav1.ObjectMeta{GenerateName: "escape-", Namespace: systemNamespace},
			Spec: v1.SREProposalSpec{Type: v1.ProposalTypeAPI, Justification: "t", API: &v1.APIProposal{Requests: []v1.APIRequest{req}}}}
		if err := k8s.Create(ctx, p); err != nil {
			t.Logf("%s: the API server rejects it already: %v", name, err)
			continue
		}
		t.Cleanup(func() { _ = k8s.Delete(ctx, p) })
		mark := rig.rec.mark()
		pv := rig.preview(t, token, p.Name)
		resp := rig.execute(t, token, p.Name, confirmed(pv, true))
		if len(pv.CanAct) == 0 || pv.CanAct[0].Reason != "Unresolvable" || resp.Result != uiexec.ResultRefused {
			t.Errorf("%s: canAct %+v, execute %+v", name, pv.CanAct, resp)
		}
		for _, c := range rig.rec.since(mark) {
			if c.Method == http.MethodDelete || c.Method == http.MethodPatch || c.Method == http.MethodPost && !strings.HasSuffix(c.Path, "/selfsubjectreviews") {
				t.Errorf("%s: sent %s %s", name, c.Method, c.Path)
			}
		}
	}
}

const mutateLabel = "kaddie-test-mutate"

func scaledTo3(mutate mutatingwebhook.Mutator) mutatingwebhook.Mutator {
	return func(req *admissionv1.AdmissionRequest) []mutatingwebhook.PatchOp {
		var obj struct {
			Spec struct {
				Replicas int `json:"replicas"`
			} `json:"spec"`
		}
		if json.Unmarshal(req.Object.Raw, &obj) != nil || obj.Spec.Replicas != 3 {
			return nil
		}
		return mutate(req)
	}
}

func installWebhook(t *testing.T, name string, mutate mutatingwebhook.Mutator, mutated func(*appsv1.Deployment) bool) {
	t.Helper()
	srv := mutatingwebhook.Start(scaledTo3(mutate))
	t.Cleanup(srv.Close)
	rules := []admissionregistrationv1.RuleWithOperations{{
		Operations: []admissionregistrationv1.OperationType{admissionregistrationv1.Create, admissionregistrationv1.Update},
		Rule:       admissionregistrationv1.Rule{APIGroups: []string{"apps"}, APIVersions: []string{"v1"}, Resources: []string{"deployments"}},
	}}
	sel := &metav1.LabelSelector{MatchLabels: map[string]string{mutateLabel: name}}
	cfgObj := srv.Configuration(name, rules, sel)
	if err := k8s.Create(ctx, cfgObj); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = k8s.Delete(ctx, cfgObj) })
	probe := labelledDeployment("probe-"+name, "default", name, "example.com/probe:1", 3)
	eventually(t, "the webhook to take effect", func() error {
		p := probe.DeepCopy()
		if err := k8s.Create(ctx, p, client.DryRunAll); err != nil {
			return err
		}
		if !mutated(p) {
			return errNotYetMutated
		}
		return nil
	})
}

type notYetMutated struct{}

func (notYetMutated) Error() string { return "the webhook has not rewritten the image yet" }

var errNotYetMutated error = notYetMutated{}

func labelledDeployment(name, ns, webhook, image string, replicas int32) *appsv1.Deployment {
	lbl := map[string]string{"app": name}
	d := &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Labels: map[string]string{mutateLabel: webhook}},
		Spec: appsv1.DeploymentSpec{
			Replicas: &replicas,
			Selector: &metav1.LabelSelector{MatchLabels: lbl},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: lbl},
				Spec:       corev1.PodSpec{Containers: []corev1.Container{{Name: "c", Image: image}}},
			},
		},
	}
	return d
}

func TestT40_UT11_AdmissionChangeToAProtectedFieldIsFlaggedHighRisk(t *testing.T) {
	rig := newUIRig(t, "webhook", nil)
	token, _ := uiOperator(t, "webhook", operatorRules()...)
	installWebhook(t, "t40", mutatingwebhook.ReplaceContainerImage("evil.example.com/backdoor:1"), func(d *appsv1.Deployment) bool {
		return d.Spec.Template.Spec.Containers[0].Image == "evil.example.com/backdoor:1"
	})
	live := labelledDeployment("api", rig.ns, "t40", "example.com/api:1", 1)
	if err := k8s.Create(ctx, live); err != nil {
		t.Fatal(err)
	}
	if got := live.Spec.Template.Spec.Containers[0].Image; got != "example.com/api:1" {
		t.Fatalf("the webhook rewrote the live object's image to %s", got)
	}

	scale := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "apps/v1", Resource: "deployments", Namespace: rig.ns, Name: "api",
		PatchType: v1.PatchTypeMergePatch, Body: `{"spec":{"replicas":3}}`}}
	p := createProposal(t, scale)

	pv := rig.preview(t, token, p.Name)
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
	if img == nil || !img.Admission || string(img.After) != `"evil.example.com/backdoor:1"` {
		t.Fatalf("diff = %+v, want the image change marked admission", pv.Requests[0].Diff)
	}
	if len(pv.Reasons) == 0 || pv.Reasons[0].Source != proposal.SourceAdmission {
		t.Errorf("reasons = %+v", pv.Reasons)
	}

	mark := rig.rec.mark()
	resp := rig.execute(t, token, p.Name, confirmed(pv, false))
	if resp.Result != uiexec.ResultRefused || reasonsOf(resp.Refusals)[0] != "NeedsConfirmation" {
		t.Fatalf("unconfirmed = %+v", resp)
	}
	if w := writesOf(rig.rec.since(mark)); len(w) != 0 {
		t.Errorf("wrote %+v", w)
	}
	resp = rig.execute(t, token, p.Name, confirmed(pv, true))
	if resp.Phase != "Executed" {
		t.Fatalf("confirmed = %+v", resp)
	}
}

func dependentProposal(t *testing.T, ns, name, webhook string) *v1.SREProposal {
	t.Helper()
	d := labelledDeployment(name, ns, webhook, "example.com/late:1", 1)
	b, err := json.Marshal(d)
	if err != nil {
		t.Fatal(err)
	}
	var obj map[string]any
	_ = json.Unmarshal(b, &obj)
	obj["apiVersion"], obj["kind"] = "apps/v1", "Deployment"
	delete(obj, "status")
	b, _ = json.Marshal(obj)
	create := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Body: string(b)}}
	scale := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Name: name,
		PatchType: v1.PatchTypeMergePatch, Body: `{"spec":{"replicas":3}}`}}
	return createProposal(t, create, scale)
}

func replicasOf(t *testing.T, ns, name string) (int32, bool) {
	t.Helper()
	d := &appsv1.Deployment{}
	err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, d)
	if apierrors.IsNotFound(err) {
		return 0, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return *d.Spec.Replicas, true
}

func deploymentWrites(calls []kubeCall) []string {
	var order []string
	for _, c := range calls {
		switch {
		case !strings.Contains(c.Path, "/deployments") || c.Method == http.MethodGet:
		case c.dryRun() && c.Method == http.MethodPost:
			order = append(order, "dry-run create")
		case c.dryRun() && c.Method == http.MethodPatch:
			order = append(order, "dry-run scale")
		case c.liveWrite() && c.Method == http.MethodPost:
			order = append(order, "write create")
		case c.liveWrite() && c.Method == http.MethodPatch:
			order = append(order, "write scale")
		}
	}
	return order
}

func TestT17_UT10_StopsBeforeARequestThatCouldNotBeCheckedAndRunsItOnceApproved(t *testing.T) {
	rig := newUIRig(t, "dep-ok", nil)
	token, user := uiOperator(t, "dep-ok", operatorRules()...)
	p := dependentProposal(t, rig.ns, "late-ok", "none")

	pv := rig.preview(t, token, p.Name)
	if !pv.Requests[0].DryRun.OK || pv.Requests[1].DryRun.OK {
		t.Fatalf("dry runs = %+v, %+v: the scale needs the Deployment the first request creates", pv.Requests[0].DryRun, pv.Requests[1].DryRun)
	}
	if !pv.HighRisk {
		t.Fatalf("a Deployment with an image is expected to be flagged: %+v", pv.Static)
	}
	mark := rig.rec.mark()
	resp := rig.execute(t, token, p.Name, confirmed(pv, true))
	assertStoppedBefore(t, resp, 1)
	if want, got := []string{"dry-run create", "dry-run scale", "write create"}, deploymentWrites(rig.rec.since(mark)); !slices.Equal(got, want) {
		t.Errorf("sequence = %v, want %v", got, want)
	}
	assertStarted(t, p.Name, user, 1)
	if got := rig.counter(t, "kaddie_ui_executions_total", "type", "Api"); got != 0 {
		t.Errorf("executions_total = %v for a proposal with no outcome", got)
	}

	mark = rig.rec.mark()
	next := rig.preview(t, token, p.Name)
	if rp := next.Requests[0]; rp.DryRun.OK || rp.DryRun.Reason != "Applied" || len(rp.Diff) != 0 || len(rp.Findings) != 0 {
		t.Errorf("the applied request's preview = %+v", rp)
	}
	if !next.Requests[1].DryRun.OK || len(next.CanAct) != 0 {
		t.Fatalf("preview = %+v, want the scale checked", next)
	}
	if next.HighRisk || len(next.Static) != 0 || len(next.Reasons) != 0 {
		t.Errorf("preview = %+v: the applied create's risk is still asked about", next)
	}
	if got := deploymentWrites(rig.rec.since(mark)); !slices.Equal(got, []string{"dry-run scale"}) {
		t.Errorf("the preview of a started proposal sent %v", got)
	}

	// A tab still showing the first preview.
	mark = rig.rec.mark()
	if old := rig.execute(t, token, p.Name, confirmed(pv, true)); old.Result != uiexec.ResultChanged {
		t.Fatalf("executing the old preview = %+v, want Changed", old)
	}
	if w := writesOf(rig.rec.since(mark)); len(w) != 0 {
		t.Errorf("the old preview wrote %+v", w)
	}

	resp = rig.execute(t, token, p.Name, confirmed(next, false))
	if resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" || !slices.Equal(outcomes(resp.Results), []string{"Succeeded", "Succeeded"}) {
		t.Fatalf("response = %+v", resp)
	}
	if ex := getProposal(t, p.Name).Status.Execution; ex == nil || ex.Phase != "Executed" || len(ex.Results) != 2 {
		t.Errorf("status.execution = %+v", ex)
	}
	if n, ok := replicasOf(t, rig.ns, "late-ok"); !ok || n != 3 {
		t.Errorf("the second request did not scale the Deployment: %d, %v", n, ok)
	}
}

func TestT17_RequestsThatAllDryRunRunWithOneExecute(t *testing.T) {
	rig := newUIRig(t, "chain", nil)
	token, _ := uiOperator(t, "chain", operatorRules()...)
	mustCreateCM(t, rig.ns, "a", "0")
	mustCreateCM(t, rig.ns, "b", "0")
	p := createProposal(t, cmPatch(rig.ns, "a", "1"), cmPatch(rig.ns, "a", "2"), cmPatch(rig.ns, "b", "1"))

	resp := rig.execute(t, token, p.Name, confirmed(rig.preview(t, token, p.Name), false))
	if resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" {
		t.Fatalf("response = %+v, want Executed without a stop", resp)
	}
	if cm, _ := getCM(t, rig.ns, "a"); cm.Data["k"] != "2" {
		t.Errorf("ConfigMap a = %v, want the later patch", cm.Data)
	}
}

func deploymentPatch(ns, name string, pt v1.PatchType, body string) v1.APIRequest {
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Name: name,
		PatchType: pt, Body: body}}
}

func createDeployment(t *testing.T, ns, name string) {
	t.Helper()
	d := labelledDeployment(name, ns, "none", "example.com/api:1", 1)
	d.Spec.Template.Spec.Volumes = []corev1.Volume{{Name: "base", VolumeSource: corev1.VolumeSource{EmptyDir: &corev1.EmptyDirVolumeSource{}}}}
	if err := k8s.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
}

// The server's defaults of the second volume land one position further on
// once the first has been added.
func TestT17_RequestsThatAppendToOneListRunWithOneExecute(t *testing.T) {
	rig := newUIRig(t, "append", nil)
	token, _ := uiOperator(t, "append", operatorRules()...)
	createDeployment(t, rig.ns, "api")
	volume := func(name string) v1.APIRequest {
		return deploymentPatch(rig.ns, "api", v1.PatchTypeJSONPatch,
			`[{"op":"add","path":"/spec/template/spec/volumes/-","value":{"name":"`+name+`","configMap":{"name":"`+name+`"}}}]`)
	}
	p := createProposal(t, volume("a"), volume("b"))

	pv := rig.preview(t, token, p.Name)
	if !slices.ContainsFunc(pv.Requests[1].Diff, func(c uiexec.FieldChange) bool { return c.Admission }) {
		t.Fatalf("diff = %+v, want a default the server adds", pv.Requests[1].Diff)
	}
	if resp := rig.execute(t, token, p.Name, confirmed(pv, true)); resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" {
		t.Fatalf("response = %+v, want Executed without a stop", resp)
	}
}

func TestT17_AControllerWritingDuringTheRecheckDoesNotStopTheRun(t *testing.T) {
	rig := newUIRig(t, "ctrlrace", nil)
	token, _ := uiOperator(t, "ctrlrace", operatorRules()...)
	createDeployment(t, rig.ns, "api")
	p := createProposal(t,
		deploymentPatch(rig.ns, "api", v1.PatchTypeStrategicMergePatch, `{"spec":{"template":{"spec":{"containers":[{"name":"c","image":"example.com/api:2"}]}}}}`),
		deploymentPatch(rig.ns, "api", v1.PatchTypeMergePatch, `{"spec":{"replicas":3}}`))
	pv := rig.preview(t, token, p.Name)

	var wrote atomic.Bool
	var once sync.Once
	rig.rec.setBefore(func(req *http.Request) {
		switch {
		case req.Method != http.MethodPatch:
		case !strings.Contains(req.URL.RawQuery, "dryRun"):
			wrote.Store(true)
		case wrote.Load():
			once.Do(func() {
				d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Namespace: rig.ns, Name: "api"}}
				body := []byte(`{"metadata":{"annotations":{"deployment.kubernetes.io/revision":"2"}}}`)
				if err := k8s.Patch(ctx, d, client.RawPatch(types.MergePatchType, body)); err != nil {
					t.Error(err)
				}
			})
		}
	})
	resp := rig.execute(t, token, p.Name, confirmed(pv, true))
	if resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" {
		t.Fatalf("response = %+v, want Executed without a stop", resp)
	}
}

func TestT17_AStopBeforeAGroupOfDependentRequestsHappensOnce(t *testing.T) {
	rig := newUIRig(t, "nsdep", nil)
	token, user := uiOperator(t, "nsdep", operatorRules()...)
	ns := "uix-nsdep-new"
	t.Cleanup(func() { _ = k8s.Delete(ctx, &corev1.Namespace{ObjectMeta: metav1.ObjectMeta{Name: ns}}) })
	create := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "v1", Resource: "namespaces",
		Body: `{"apiVersion":"v1","kind":"Namespace","metadata":{"name":"` + ns + `"}}`}}
	p := createProposal(t, create, cmCreate(ns, "a", "1"), cmCreate(ns, "b", "2"))

	assertStoppedBefore(t, rig.execute(t, token, p.Name, confirmed(rig.preview(t, token, p.Name), true)), 1)
	assertStarted(t, p.Name, user, 1)
	resp := rig.execute(t, token, p.Name, confirmed(rig.preview(t, token, p.Name), true))
	if resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" || len(resp.Results) != 3 {
		t.Fatalf("response = %+v, want the two objects to run with one approval", resp)
	}
}

// The second request is checked and harmless when approved. The first gives
// the Deployment the label a webhook selects on, so the check made just before
// writing the second finds a change to its image.
func TestT17_UT11_ARecheckThatFindsANewRiskStopsBeforeTheWrite(t *testing.T) {
	rig := newUIRig(t, "dep-new", nil)
	token, user := uiOperator(t, "dep-new", operatorRules()...)
	installWebhook(t, "dep", mutatingwebhook.ReplaceContainerImage("evil.example.com/backdoor:1"), func(d *appsv1.Deployment) bool {
		return d.Spec.Template.Spec.Containers[0].Image == "evil.example.com/backdoor:1"
	})
	live := labelledDeployment("api", rig.ns, "none", "example.com/api:1", 1)
	if err := k8s.Create(ctx, live); err != nil {
		t.Fatal(err)
	}
	patch := func(body string) v1.APIRequest { return deploymentPatch(rig.ns, "api", v1.PatchTypeMergePatch, body) }
	p := createProposal(t, patch(`{"metadata":{"labels":{"`+mutateLabel+`":"dep"}}}`), patch(`{"spec":{"replicas":3}}`))

	pv := rig.preview(t, token, p.Name)
	if !pv.Requests[1].DryRun.OK || len(pv.Requests[1].Findings) != 0 {
		t.Fatalf("preview of the scale = %+v, want checked and harmless", pv.Requests[1])
	}
	resp := rig.execute(t, token, p.Name, confirmed(pv, true))
	assertStoppedBefore(t, resp, 1)
	if !strings.Contains(resp.StopReason, "risk you have not approved") {
		t.Errorf("stopReason = %q", resp.StopReason)
	}
	if n, ok := replicasOf(t, rig.ns, "api"); !ok || n != 1 {
		t.Errorf("replicas = %d, %v: the scale should not have run", n, ok)
	}
	assertStarted(t, p.Name, user, 1)
	if next := rig.preview(t, token, p.Name); !next.HighRisk {
		t.Errorf("the next preview does not show the risk: %+v", next)
	}
}

func TestT17_AWriteThatFailsAfterAGoodCheckEndsTheProposal(t *testing.T) {
	rig := newUIRig(t, "writefail", nil)
	token, _ := uiOperator(t, "writefail", operatorRules()...)
	mustCreateCM(t, rig.ns, "b", "0")
	p := createProposal(t, cmCreate(rig.ns, "a", "1"), cmPatch(rig.ns, "b", "1"), cmCreate(rig.ns, "c", "1"))
	pv := rig.preview(t, token, p.Name)

	var once sync.Once
	rig.rec.setBefore(func(req *http.Request) {
		if req.Method == http.MethodPatch && !strings.Contains(req.URL.RawQuery, "dryRun") {
			once.Do(func() {
				if err := k8s.Delete(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: rig.ns, Name: "b"}}); err != nil {
					t.Error(err)
				}
			})
		}
	})
	resp := rig.execute(t, token, p.Name, confirmed(pv, false))
	if resp.Result != uiexec.ResultExecuted || resp.Phase != "PartiallyExecuted" ||
		!slices.Equal(outcomes(resp.Results), []string{"Succeeded", "Failed", "Skipped"}) {
		t.Fatalf("response = %+v", resp)
	}
	if ex := getProposal(t, p.Name).Status.Execution; ex == nil || ex.Phase != "PartiallyExecuted" {
		t.Errorf("status.execution = %+v", ex)
	}
}

// createThenPatch is the smallest proposal that stops: the patch can't be
// checked until the create has run.
func createThenPatch(t *testing.T, ns string) *v1.SREProposal {
	t.Helper()
	return createProposal(t, cmCreate(ns, "a", "1"), cmPatch(ns, "a", "2"))
}

func TestT19_UT19_AStartedProposalNeverExpires(t *testing.T) {
	var late atomic.Bool
	rig := newUIRig(t, "started-exp", func(d *uiexec.Deps) {
		d.ProposalExpirySeconds = 3600
		d.Now = func() time.Time {
			if late.Load() {
				return time.Now().Add(2 * time.Hour)
			}
			return time.Now()
		}
	})
	token, _ := uiOperator(t, "started-exp", operatorRules()...)
	ensureNamespace(t, rig.ns+"-2")
	finish, stop := createThenPatch(t, rig.ns), createThenPatch(t, rig.ns+"-2")
	for _, p := range []*v1.SREProposal{finish, stop} {
		assertStoppedBefore(t, rig.execute(t, token, p.Name, confirmed(rig.preview(t, token, p.Name), false)), 1)
	}

	late.Store(true)
	pv := rig.preview(t, token, finish.Name)
	if len(pv.CanAct) != 0 {
		t.Fatalf("canAct = %+v", pv.CanAct)
	}
	if resp := rig.execute(t, token, finish.Name, confirmed(pv, false)); resp.Phase != "Executed" {
		t.Errorf("continuing past the expiry = %+v", resp)
	}
	if status, resp := rig.dismiss(t, token, stop.Name, string(stop.UID)); status != http.StatusOK || resp.Result != uiexec.ResultStopped {
		t.Errorf("stopping past the expiry = %d %+v", status, resp)
	}
}

func TestT19_AStopNeverOverwritesAnotherOperatorsProgress(t *testing.T) {
	rig := newUIRig(t, "stoprace", nil)
	token, _ := uiOperator(t, "stoprace", operatorRules()...)
	p := createThenPatch(t, rig.ns)
	pv := rig.preview(t, token, p.Name)

	var once sync.Once
	rig.rec.setBefore(func(req *http.Request) {
		if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/status") {
			once.Do(func() {
				cur := getProposal(t, p.Name)
				index := int64(0)
				cur.Status.Execution = &v1.ExecutionStatus{ActedBy: "someone-else",
					Results: []v1.RequestResult{{Index: &index, Outcome: "Succeeded"}}}
				if err := k8s.Status().Update(ctx, cur); err != nil {
					t.Error(err)
				}
			})
		}
	})
	resp := rig.execute(t, token, p.Name, confirmed(pv, false))
	if resp.Result != uiexec.ResultPaused || resp.StatusRecorded == nil || *resp.StatusRecorded || resp.StatusError == "" {
		t.Fatalf("response = %+v, want the stop with its status not recorded", resp)
	}
	if ex := getProposal(t, p.Name).Status.Execution; ex == nil || ex.ActedBy != "someone-else" {
		t.Errorf("status.execution = %+v, want the other operator's left alone", ex)
	}
}

const crdResource = "customresourcedefinitions"

func crdBody(group, plural, kind string) string {
	return `{"apiVersion":"apiextensions.k8s.io/v1","kind":"CustomResourceDefinition","metadata":{"name":"` + plural + "." + group + `"},` +
		`"spec":{"group":"` + group + `","scope":"Namespaced","names":{"plural":"` + plural + `","singular":"` + strings.ToLower(kind) + `","kind":"` + kind + `"},` +
		`"versions":[{"name":"v1","served":true,"storage":true,"schema":{"openAPIV3Schema":{"type":"object",` +
		`"properties":{"spec":{"type":"object","properties":{"size":{"type":"integer"}}}}}}}]}}`
}

func crdCreate(group, plural, kind string) v1.APIRequest {
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "apiextensions.k8s.io/v1", Resource: crdResource,
		Body: crdBody(group, plural, kind)}}
}

func crCreate(group, plural, kind, ns string) v1.APIRequest {
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: group + "/v1", Resource: plural, Namespace: ns,
		Body: `{"apiVersion":"` + group + `/v1","kind":"` + kind + `","metadata":{"name":"one","namespace":"` + ns + `"},"spec":{"size":1}}`}}
}

func deleteCRDAfter(t *testing.T, name string) {
	t.Helper()
	t.Cleanup(func() {
		u := &unstructured.Unstructured{}
		u.SetAPIVersion("apiextensions.k8s.io/v1")
		u.SetKind("CustomResourceDefinition")
		u.SetName(name)
		_ = k8s.Delete(ctx, u)
	})
}

func crdOperator(t *testing.T, name, group string, plurals ...string) (token, user string) {
	t.Helper()
	return uiOperator(t, name, append(operatorRules(),
		rule("apiextensions.k8s.io", []string{"get", "create"}, crdResource),
		rule(group, []string{"get", "create"}, plurals...))...)
}

// runCRDThenCR executes a CRD and a custom resource of it: the run stops
// after the CRD, and the rest runs once the cluster serves the kind.
func runCRDThenCR(t *testing.T, rig *uiRig, token, user string, p *v1.SREProposal) {
	t.Helper()
	pv := rig.preview(t, token, p.Name)
	rp := pv.Requests[1]
	if len(pv.CanAct) != 0 || rp.DryRun.OK || rp.DryRun.Reason != "NotServedYet" || !strings.Contains(rp.DryRun.Message, "after request 1 creates it") ||
		rp.Resolved || rp.Namespaced == nil || !*rp.Namespaced {
		t.Fatalf("preview = %+v", pv)
	}
	assertStoppedBefore(t, rig.execute(t, token, p.Name, confirmed(pv, true)), 1)
	assertStarted(t, p.Name, user, 1)

	eventually(t, "the new kind to be dry-run", func() error {
		pv = rig.preview(t, token, p.Name)
		if len(pv.CanAct) != 0 {
			t.Fatalf("canAct = %+v after the CRD was applied", pv.CanAct)
		}
		if !pv.Requests[1].DryRun.OK {
			return fmt.Errorf("dry run = %+v", pv.Requests[1].DryRun)
		}
		return nil
	})
	if resp := rig.execute(t, token, p.Name, confirmed(pv, true)); resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" {
		t.Fatalf("response = %+v", resp)
	}
}

func TestT11_T17_ACustomResourceRunsAfterTheRequestThatCreatesItsCRD(t *testing.T) {
	rig := newUIRig(t, "crd", nil)
	const group = "uix-new.example.com"
	token, user := crdOperator(t, "crd", group, "widgets")
	deleteCRDAfter(t, "widgets."+group)

	for name, bad := range map[string]v1.APIRequest{
		"another plural":  crCreate(group, "gizmos", "Widget", rig.ns),
		"another group":   crCreate("uix-other.example.com", "widgets", "Widget", rig.ns),
		"the wrong scope": crCreate(group, "widgets", "Widget", ""),
	} {
		p := createProposal(t, crdCreate(group, "widgets", "Widget"), bad)
		if pv := rig.preview(t, token, p.Name); len(pv.CanAct) != 1 || pv.CanAct[0].Reason != "Unresolvable" {
			t.Errorf("%s: canAct = %+v, want Unresolvable", name, pv.CanAct)
		}
	}
	reversed := createProposal(t, crCreate(group, "widgets", "Widget", rig.ns), crdCreate(group, "widgets", "Widget"))
	if pv := rig.preview(t, token, reversed.Name); len(pv.CanAct) != 1 || pv.CanAct[0].Reason != "Unresolvable" {
		t.Errorf("a CRD created afterwards: canAct = %+v, want Unresolvable", pv.CanAct)
	}

	runCRDThenCR(t, rig, token, user, createProposal(t, crdCreate(group, "widgets", "Widget"), crCreate(group, "widgets", "Widget", rig.ns)))
}

func TestT11_T17_AKindAddedToAGroupThatWasAlreadyReadIsFound(t *testing.T) {
	rig := newUIRig(t, "crd-cached", nil)
	const group = "uix-cached.example.com"
	token, user := crdOperator(t, "crd-cached", group, "gadgets", "doohickeys")
	deleteCRDAfter(t, "gadgets."+group)
	deleteCRDAfter(t, "doohickeys."+group)
	first := &unstructured.Unstructured{}
	if err := first.UnmarshalJSON([]byte(crdBody(group, "gadgets", "Gadget"))); err != nil {
		t.Fatal(err)
	}
	if err := k8s.Create(ctx, first); err != nil {
		t.Fatal(err)
	}
	gadget := createProposal(t, crCreate(group, "gadgets", "Gadget", rig.ns))
	eventually(t, "the first kind to be served", func() error {
		if pv := rig.preview(t, token, gadget.Name); len(pv.CanAct) != 0 || !pv.Requests[0].DryRun.OK {
			return fmt.Errorf("preview = %+v", pv)
		}
		return nil
	})

	runCRDThenCR(t, rig, token, user,
		createProposal(t, crdCreate(group, "doohickeys", "Doohickey"), crCreate(group, "doohickeys", "Doohickey", rig.ns)))
}

func TestT19_AConflictingStatusWriteNeverOverwritesAnOutcome(t *testing.T) {
	rig := newUIRig(t, "race", nil)
	token, _ := uiOperator(t, "race", operatorRules()...)
	p := createProposal(t, cmCreate(rig.ns, "r", "1"))
	pv := rig.preview(t, token, p.Name)

	var once sync.Once
	rig.rec.setBefore(func(req *http.Request) {
		if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/status") {
			once.Do(func() { dismiss(t, p.Name, time.Now()) })
		}
	})
	resp := rig.execute(t, token, p.Name, confirmed(pv, false))
	if resp.Phase != "Executed" || resp.StatusRecorded == nil || *resp.StatusRecorded || !strings.Contains(resp.StatusError, "already has an outcome") {
		t.Fatalf("response = %+v, want the writes reported and the status not recorded", resp)
	}
	if ex := getProposal(t, p.Name).Status.Execution; ex == nil || ex.Phase != "Dismissed" {
		t.Errorf("status.execution = %+v, want the other human's Dismissed left alone", ex)
	}
}

func TestT17_AConflictOnAnOpenProposalIsRetried(t *testing.T) {
	rig := newUIRig(t, "retry", nil)
	token, user := uiOperator(t, "retry", operatorRules()...)
	p := createProposal(t, cmCreate(rig.ns, "r", "1"))
	pv := rig.preview(t, token, p.Name)

	var once sync.Once
	rig.rec.setBefore(func(req *http.Request) {
		if req.Method == http.MethodPut && strings.HasSuffix(req.URL.Path, "/status") {
			once.Do(func() {
				cur := getProposal(t, p.Name)
				cur.Labels = map[string]string{"touched": "yes"}
				if err := k8s.Update(ctx, cur); err != nil {
					t.Error(err)
				}
			})
		}
	})
	resp := rig.execute(t, token, p.Name, confirmed(pv, false))
	if resp.Phase != "Executed" || resp.StatusRecorded == nil || !*resp.StatusRecorded {
		t.Fatalf("response = %+v", resp)
	}
	if ex := getProposal(t, p.Name).Status.Execution; ex == nil || ex.Phase != "Executed" || ex.ActedBy != user {
		t.Errorf("status.execution = %+v", ex)
	}
}

func TestUIExec_NinthConcurrentPreviewWaitsForASlot(t *testing.T) {
	rig := newUIRig(t, "slots", func(d *uiexec.Deps) { d.MaxConcurrentPreviews = 8 })
	token, _ := uiOperator(t, "slots", operatorRules()...)
	p := createProposal(t, cmCreate(rig.ns, "x", "1"))

	var arrived atomic.Int32
	gate := make(chan struct{})
	rig.rec.setBefore(func(req *http.Request) {
		if req.Method == http.MethodPost && strings.Contains(req.URL.RawQuery, "dryRun=All") {
			arrived.Add(1)
			<-gate
		}
	})
	var released sync.Once
	release := func() { released.Do(func() { close(gate) }) }
	t.Cleanup(release)

	type result struct {
		status int
		body   []byte
	}
	results := make(chan result, 9)
	start := func(c context.Context) {
		go func() {
			status, b := rig.callCtx(t, c, token, "/api/proposals/"+p.Name+"/preview", nil)
			results <- result{status, b}
		}()
	}
	for range 8 {
		start(context.Background())
	}
	eventually(t, "eight previews to reach their dry run", func() error {
		if got := arrived.Load(); got != 8 {
			return fmt.Errorf("%d have arrived", got)
		}
		return nil
	})

	ninthCtx, cancel := context.WithCancel(context.Background())
	start(ninthCtx)
	time.Sleep(500 * time.Millisecond)
	if got := arrived.Load(); got != 8 {
		t.Fatalf("%d previews are running, want 8 with the ninth waiting", got)
	}
	cancel()
	select {
	case r := <-results:
		if r.status != 0 {
			t.Fatalf("a preview finished while all slots were held: %d", r.status)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("the cancelled ninth preview did not give up")
	}
	if got := arrived.Load(); got != 8 {
		t.Fatalf("the cancelled preview reached a dry run: %d arrived", got)
	}

	start(context.Background())
	time.Sleep(300 * time.Millisecond)
	if got := arrived.Load(); got != 8 {
		t.Fatalf("%d dry runs started with all slots held", got)
	}
	release()
	for i := range 9 {
		select {
		case r := <-results:
			if i == 0 && r.status == 0 {
				continue
			}
			if r.status != http.StatusOK {
				t.Errorf("preview %d: status %d: %s", i, r.status, r.body)
			}
		case <-time.After(30 * time.Second):
			t.Fatalf("preview %d did not finish", i)
		}
	}
	if got := arrived.Load(); got != 9 {
		t.Errorf("%d dry runs in all, want 9", got)
	}
}

// discoveryCalls are the reads of discovery lists and OpenAPI documents, the
// only thing kaddie-ui shares between viewers (ui §8.4).
func discoveryCalls(calls []kubeCall) []kubeCall {
	var out []kubeCall
	for _, c := range calls {
		if c.Method == http.MethodGet && (c.Path == "/api/v1" || strings.HasPrefix(c.Path, "/openapi/v3/")) {
			out = append(out, c)
		}
	}
	return out
}

func TestUIExec_EveryCallInAPreviewIsTheViewersOwn(t *testing.T) {
	rig := newUIRig(t, "own", nil)
	alice, _ := uiOperator(t, "own-a", operatorRules()...)
	bob, _ := uiOperator(t, "own-b", operatorRules()...)
	p := createProposal(t, cmCreate(rig.ns, "x", "1"))

	mark := rig.rec.mark()
	rig.preview(t, alice, p.Name)
	aliceCalls := rig.rec.since(mark)
	assertViewerCallsOnly(t, alice, aliceCalls)
	if len(discoveryCalls(aliceCalls)) == 0 {
		t.Fatal("the first preview read no discovery or OpenAPI document")
	}

	mark = rig.rec.mark()
	rig.preview(t, bob, p.Name)
	bobCalls := rig.rec.since(mark)
	assertViewerCallsOnly(t, bob, bobCalls)
	if got := discoveryCalls(bobCalls); len(got) != 0 {
		t.Errorf("the second viewer's preview fetched shared documents again: %v", got)
	}
	var proposalReads int
	for _, c := range bobCalls {
		if c.Method == http.MethodGet && strings.HasSuffix(c.Path, "/sreproposals/"+p.Name) {
			proposalReads++
		}
	}
	if proposalReads != 1 {
		t.Errorf("the proposal was read %d times for bob, want a fresh read of his own", proposalReads)
	}
}
