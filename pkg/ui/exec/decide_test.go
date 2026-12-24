package exec

import (
	"encoding/json"
	"errors"
	"net/http"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

func samplePreview() *Preview {
	return &Preview{
		Name: "p1", UID: "uid-1", ResourceVersion: "7",
		Static: []Finding{},
		Requests: []RequestPreview{
			{Index: 0, Resolved: true, DryRun: DryRun{OK: true, Status: 200}, Findings: []Finding{},
				Diff: []FieldChange{{Path: "spec.replicas", Before: json.RawMessage(`1`), After: json.RawMessage(`3`)}}},
			{Index: 1, Resolved: true, DryRun: DryRun{Status: 403, Reason: "Forbidden", Message: "no", Forbidden: true}, LikelyToFail: true,
				Diff: []FieldChange{}, Findings: []Finding{}},
		},
	}
}

func hashOf(t *testing.T, pv *Preview) string {
	t.Helper()
	h, err := previewHash(pv)
	if err != nil {
		t.Fatal(err)
	}
	return h
}

func TestUT10_PreviewHashIsStableAndCoversWhatTheOperatorSaw(t *testing.T) {
	base := hashOf(t, samplePreview())
	if again := hashOf(t, samplePreview()); again != base {
		t.Fatalf("the same preview hashed twice: %s then %s", base, again)
	}
	const golden = "9d727636f57dd9cb15984113dcecce1600b869ab228d90b4c54b0ce596b25279"
	if base != golden {
		t.Errorf("hash = %s, want the pinned %s", base, golden)
	}

	mutations := map[string]func(*Preview){
		"uid":                func(p *Preview) { p.UID = "uid-2" },
		"resourceVersion":    func(p *Preview) { p.ResourceVersion = "8" },
		"a diff value":       func(p *Preview) { p.Requests[0].Diff[0].After = json.RawMessage(`4`) },
		"a diff before":      func(p *Preview) { p.Requests[0].Diff[0].Before = nil },
		"the admission flag": func(p *Preview) { p.Requests[0].Diff[0].Admission = true },
		"a diff path":        func(p *Preview) { p.Requests[0].Diff[0].Path = "spec.paused" },
		"an extra change":    func(p *Preview) { p.Requests[0].Diff = append(p.Requests[0].Diff, FieldChange{Path: "x"}) },
		"a dry run outcome":  func(p *Preview) { p.Requests[0].DryRun = DryRun{Status: 500, Reason: "InternalError"} },
		"a dry run message":  func(p *Preview) { p.Requests[1].DryRun.Message = "different" },
		"an exact finding": func(p *Preview) {
			p.Requests[0].Findings = []Finding{{Reason: proposal.WorkloadField, Request: 0, Field: "f", Source: proposal.SourceAdmission}}
		},
		"a static finding": func(p *Preview) { p.Static = []Finding{{Reason: proposal.Secret, Request: 1}} },
		"request order": func(p *Preview) {
			p.Requests[0], p.Requests[1] = p.Requests[1], p.Requests[0]
		},
	}
	for name, mutate := range mutations {
		pv := samplePreview()
		mutate(pv)
		if hashOf(t, pv) == base {
			t.Errorf("changing %s leaves the hash unchanged", name)
		}
	}

	same := samplePreview()
	same.CanAct = []Refusal{{Reason: "Halted"}}
	same.Reasons = []Finding{{Reason: proposal.Secret}}
	same.HighRisk = true
	same.PreviewHash = "ignored"
	if hashOf(t, same) != base {
		t.Error("canAct, reasons, highRisk and the previous hash must not change the hash")
	}
}

func TestUT10_PreviewHashSeparatesAbsentFromNull(t *testing.T) {
	a, b := samplePreview(), samplePreview()
	a.Requests[0].Diff[0].Before = nil
	b.Requests[0].Diff[0].Before = json.RawMessage(`null`)
	if hashOf(t, a) == hashOf(t, b) {
		t.Error("an added field and a field that was null hash the same")
	}
}

func TestUT10_PreviewHashKeepsLargeIntegersApart(t *testing.T) {
	a, b := samplePreview(), samplePreview()
	a.Requests[0].Diff[0].After = json.RawMessage(`9007199254740992`)
	b.Requests[0].Diff[0].After = json.RawMessage(`9007199254740993`)
	if hashOf(t, a) == hashOf(t, b) {
		t.Error("two integers beyond 2^53 hash the same")
	}
}

func TestUT10_DecideExecute(t *testing.T) {
	fresh := func(mutate func(*Preview)) *Preview {
		pv := samplePreview()
		pv.PreviewHash = hashOf(t, pv)
		if mutate != nil {
			mutate(pv)
		}
		return pv
	}
	confirmed := func(pv *Preview, mutate func(*ExecuteRequest)) ExecuteRequest {
		r := ExecuteRequest{UID: pv.UID, ResourceVersion: pv.ResourceVersion, PreviewHash: pv.PreviewHash}
		if mutate != nil {
			mutate(&r)
		}
		return r
	}
	highRisk := func(p *Preview) { p.HighRisk = true }

	tests := []struct {
		name    string
		fresh   func(*Preview)
		req     func(*ExecuteRequest)
		want    verdict
		refusal string
	}{
		{name: "unchanged goes", want: verdictGo},
		{name: "high risk unconfirmed needs confirmation", fresh: highRisk, want: verdictRefused, refusal: ReasonNeedsConfirmation},
		{name: "high risk confirmed goes", fresh: highRisk, req: func(r *ExecuteRequest) { r.ConfirmHighRisk = true }, want: verdictGo},
		{name: "confirming something that is not high risk is harmless", req: func(r *ExecuteRequest) { r.ConfirmHighRisk = true }, want: verdictGo},
		{name: "tampered hash is changed", req: func(r *ExecuteRequest) { r.PreviewHash = strings.Repeat("0", 64) }, want: verdictChanged},
		{name: "other resourceVersion is changed", req: func(r *ExecuteRequest) { r.ResourceVersion = "6" }, want: verdictChanged},
		{name: "other uid is changed", req: func(r *ExecuteRequest) { r.UID = "uid-0" }, want: verdictChanged},
		{name: "confirmation never rescues a changed preview", fresh: highRisk,
			req: func(r *ExecuteRequest) { r.ConfirmHighRisk = true; r.PreviewHash = "x" }, want: verdictChanged},
		{name: "refusals win over a changed hash",
			fresh: func(p *Preview) { p.CanAct = []Refusal{{Reason: "Expired"}} },
			req:   func(r *ExecuteRequest) { r.PreviewHash = "x" }, want: verdictRefused, refusal: "Expired"},
		{name: "refusals win over confirmation", fresh: func(p *Preview) { p.HighRisk = true; p.CanAct = []Refusal{{Reason: "Halted"}} },
			req: func(r *ExecuteRequest) { r.ConfirmHighRisk = true }, want: verdictRefused, refusal: "Halted"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pv := fresh(nil)
			req := confirmed(pv, tt.req)
			if tt.fresh != nil {
				tt.fresh(pv)
			}
			got, refusals := decideExecute(req, pv)
			if got != tt.want {
				t.Fatalf("verdict = %d, want %d (refusals %v)", got, tt.want, refusals)
			}
			if tt.refusal != "" && (len(refusals) == 0 || refusals[0].Reason != tt.refusal) {
				t.Errorf("refusals = %v, want first %s", refusals, tt.refusal)
			}
		})
	}
}

func TestUT10_FindingsAreIdentifiedByProtectionRequestFieldAndSource(t *testing.T) {
	static := []Finding{{Reason: proposal.WorkloadField, Request: 0, Field: "spec.template", Explanation: "static"}}
	exact := [][]Finding{
		{
			{Reason: proposal.WorkloadField, Request: 0, Field: "spec.template", Source: proposal.SourceRequest, Explanation: "exact"},
			{Reason: proposal.WorkloadField, Request: 0, Field: "spec.template", Source: proposal.SourceAdmission, Explanation: "adm"},
		},
		{{Reason: proposal.Secret, Request: 1, Explanation: "secret"}},
	}
	got := mergeReasons(static, exact)
	if len(got) != 3 || got[0].Explanation != "static" || got[1].Explanation != "adm" || got[2].Explanation != "secret" {
		t.Errorf("reasons = %+v, want static, the admission one, then the secret one", got)
	}
	if got := mergeReasons(nil, nil); got == nil || len(got) != 0 {
		t.Errorf("no findings = %#v, want an empty non-nil list", got)
	}

	confirmed := got
	later := []Finding{
		{Reason: proposal.WorkloadField, Request: 0, Field: "spec.template", Source: proposal.SourceRequest},
		{Reason: proposal.WorkloadField, Request: 2, Field: "spec.template"},
		{Reason: proposal.RBAC, Request: 1},
	}
	nf := newFindings(confirmed, later)
	if len(nf) != 2 || nf[0].Request != 2 || nf[1].Reason != proposal.RBAC {
		t.Errorf("new findings = %+v, want request 2's and the RBAC one", nf)
	}
}

func TestT17_UT11_ARecheckStopsOnlyForWhatTheOperatorDidNotApprove(t *testing.T) {
	change := func(path, before, after string, admission bool) FieldChange {
		return FieldChange{Path: path, Before: json.RawMessage(before), After: json.RawMessage(after), Admission: admission, namedPath: path}
	}
	confirmed := []Finding{{Reason: proposal.Secret, Request: 1, Explanation: "secret"}}
	approved := RequestPreview{Index: 1, DryRun: DryRun{OK: true}, Diff: []FieldChange{
		change("spec.replicas", `1`, `3`, false),
		change("metadata.labels.team", `null`, `"a"`, true),
	}}
	fresh := func(findings []Finding, diff ...FieldChange) RequestPreview {
		return RequestPreview{Index: 1, DryRun: DryRun{OK: true}, Findings: findings, Diff: diff}
	}
	tests := []struct {
		name  string
		fresh RequestPreview
		want  string
	}{
		{"the same answer", fresh(confirmed, approved.Diff...), ""},
		{"an earlier request moved the value before and the request's own change",
			fresh(nil, change("spec.replicas", `2`, `4`, false), change("metadata.labels.team", `"z"`, `"a"`, true)), ""},
		{"an admission change went away", fresh(nil), ""},
		{"admission writes another value", fresh(nil, change("metadata.labels.team", `null`, `"b"`, true)), "metadata.labels.team"},
		{"admission changes another field", fresh(nil, change("spec.paused", `false`, `true`, true)), "spec.paused"},
		{"a new finding", fresh([]Finding{{Reason: proposal.RBAC, Request: 1, Explanation: "grants access"}}), "grants access"},
		{"the dry run fails", RequestPreview{DryRun: DryRun{Status: 403, Message: "no"}}, "no"},
	}
	for _, tt := range tests {
		got := unapprovedReason(confirmed, approved, tt.fresh)
		if (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: reason %q, want containing %q", tt.name, got, tt.want)
		}
	}
}

func TestT17_T18_PhaseFollowsTheFirstFailure(t *testing.T) {
	ok, bad, skip := outcomeSucceeded, outcomeFailed, outcomeSkipped
	tests := []struct {
		outcomes []string
		want     string
	}{
		{[]string{ok, ok, ok}, "Executed"},
		{[]string{ok}, "Executed"},
		{[]string{ok, bad, skip}, "PartiallyExecuted"},
		{[]string{ok, ok, bad}, "PartiallyExecuted"},
		{[]string{bad, skip, skip}, "Failed"},
		{[]string{bad}, "Failed"},
	}
	for _, tt := range tests {
		var rs []RequestResult
		for i, o := range tt.outcomes {
			rs = append(rs, RequestResult{Index: i, Outcome: o})
		}
		if got := phaseOf(rs); got != tt.want {
			t.Errorf("%v: phase = %s, want %s", tt.outcomes, got, tt.want)
		}
	}
}

func TestT19_DismissIsRefusedExactlyWhereTheSpecSays(t *testing.T) {
	enabled := &v1alpha1.SREConfig{Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeEnabled}}
	paused := &v1alpha1.SREConfig{Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeExecutionPaused}}
	halted := &v1alpha1.SREConfig{Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeHalted}}
	now := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	open := func() *v1alpha1.SREProposal {
		return &v1alpha1.SREProposal{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(now.Add(-time.Hour))},
			Spec:       v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeAPI},
		}
	}
	done := open()
	done.Status.Execution = &v1alpha1.ExecutionStatus{Phase: "Executed"}
	git := open()
	git.Spec.Type = v1alpha1.ProposalTypeGit

	tests := []struct {
		name   string
		cfg    *v1alpha1.SREConfig
		p      *v1alpha1.SREProposal
		expiry time.Duration
		want   []string
	}{
		{"enabled and open", enabled, open(), 0, nil},
		{"ExecutionPaused still allows it", paused, open(), 0, nil},
		{"Halted", halted, open(), 0, []string{"Halted"}},
		{"SREConfig missing or unreadable", nil, open(), 0, []string{"Halted"}},
		{"has an outcome", enabled, done, 0, []string{"NotOpen"}},
		{"expired", enabled, open(), 30 * time.Minute, []string{"Expired"}},
		{"not yet expired", enabled, open(), 2 * time.Hour, nil},
		{"a Git proposal", enabled, git, 0, []string{"GitProposal"}},
		{"halted and finished", halted, done, 0, []string{"Halted", "NotOpen"}},
	}
	for _, tt := range tests {
		var got []string
		for _, r := range dismissRefusals(tt.cfg, tt.p, tt.expiry, now) {
			got = append(got, r.Reason)
		}
		if strings.Join(got, ",") != strings.Join(tt.want, ",") {
			t.Errorf("%s: refusals = %v, want %v", tt.name, got, tt.want)
		}
	}
}

func TestT17_ExecutionStatusRecordsTheViewerAndEveryResult(t *testing.T) {
	at := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	st := executionStatus("PartiallyExecuted", "oidc:alice", at, []RequestResult{
		{Index: 0, Outcome: outcomeSucceeded}, {Index: 1, Outcome: outcomeFailed, Message: "forbidden"}, {Index: 2, Outcome: outcomeSkipped, Message: skippedMessage},
	})
	if st.Phase != "PartiallyExecuted" || st.ActedBy != "oidc:alice" || !st.ActedAt.Time.Equal(at) || len(st.Results) != 3 {
		t.Fatalf("status = %+v", st)
	}
	if r := st.Results[1]; *r.Index != 1 || r.Outcome != "Failed" || r.Message != "forbidden" {
		t.Errorf("result 1 = %+v", r)
	}
	if st := executionStatus("Dismissed", "oidc:alice", at, nil); len(st.Results) != 0 || st.Phase != "Dismissed" {
		t.Errorf("dismissed status = %+v", st)
	}
}

func TestTruncateCutsOnACharacterBoundary(t *testing.T) {
	if got := truncate("héllo", 2); got != "hé" {
		t.Errorf("truncate = %q", got)
	}
	s := strings.Repeat("é", 2000)
	if got := truncate(s, 1024); len([]rune(got)) != 1024 {
		t.Errorf("truncated to %d characters, want 1024", len([]rune(got)))
	}
	if got := truncate("short", 10); got != "short" {
		t.Errorf("truncate = %q", got)
	}
}

type unreachableKube struct{}

func (unreachableKube) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("connection refused")
}

func TestT17_ARecheckThatCannotBeMadeHoldsTheRequestBack(t *testing.T) {
	s, err := New(Deps{KubeAPIServer: "https://kube.invalid", Transport: unreachableKube{}, Metrics: server.NewMetrics("test")}).newSession("t", "")
	if err != nil {
		t.Fatal(err)
	}
	req := v1alpha1.APIRequest{RequestFields: v1alpha1.RequestFields{Verb: "patch", APIVersion: "v1", Resource: "configmaps", Namespace: "a", Name: "b",
		PatchType: v1alpha1.PatchTypeMergePatch, Body: `{}`}}
	p := &v1alpha1.SREProposal{Spec: v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeAPI,
		API: &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{req, req}}}}
	pv := &Preview{Requests: []RequestPreview{{DryRun: DryRun{OK: true}}, {Index: 1, DryRun: DryRun{OK: true}}}}
	if got := s.holdBack(t.Context(), p, pv, 1, true); !strings.Contains(got, "could not be repeated") {
		t.Errorf("reason = %q", got)
	}
}
