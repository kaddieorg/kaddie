package exec

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/conformance"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
	"github.com/kaddieorg/kaddie/pkg/ui/server"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fakeKube struct {
	mu     sync.Mutex
	calls  []string
	auths  []string
	status int
	list   v1alpha1.SREProposalList
	one    *v1alpha1.SREProposal
	// config answers a read of SREConfig; a nil one is missing.
	config func() (status int, body []byte)
}

func (f *fakeKube) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req.Method+" "+req.URL.RequestURI())
	f.auths = append(f.auths, req.Header.Get("Authorization"))
	f.mu.Unlock()
	status, body := http.StatusOK, []byte("{}")
	switch {
	case f.status != 0:
		status, body = f.status, []byte(`{"kind":"Status","status":"Failure"}`)
	case strings.HasSuffix(req.URL.Path, "/sreproposals"):
		body, _ = json.Marshal(f.list)
	case strings.Contains(req.URL.Path, "/sreproposals/") && f.one != nil:
		body, _ = json.Marshal(f.one)
	case strings.HasSuffix(req.URL.Path, "/sreconfigs/default") && f.config != nil:
		status, body = f.config()
	case strings.HasSuffix(req.URL.Path, "/selfsubjectaccessreviews"):
		body = []byte(`{"status":{"allowed":true}}`)
	default:
		status = http.StatusNotFound
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(string(body))), Header: http.Header{}, Request: req}, nil
}

func newFakeEngine(f *fakeKube) (*Engine, *server.Metrics, http.Handler) {
	m := server.NewMetrics("test")
	e := New(Deps{Metrics: m, KubeAPIServer: "https://kube.invalid", Transport: f})
	mux := http.NewServeMux()
	e.Routes(mux)
	return e, m, mux
}

func serve(h http.Handler, path, token string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodGet, path, nil)
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func named(name, req string) *v1alpha1.SREProposal {
	p := &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kaddie-system"}}
	p.Spec.Type = v1alpha1.ProposalTypeAPI
	p.Spec.API = &v1alpha1.APIProposal{}
	if req != "" {
		var r v1alpha1.APIRequest
		if err := json.Unmarshal([]byte(req), &r); err != nil {
			panic(err)
		}
		p.Spec.API.Requests = []v1alpha1.APIRequest{r}
	}
	return p
}

const (
	secretCreate = `{"verb":"create","apiVersion":"v1","resource":"secrets","namespace":"default","name":"s","body":"{\"apiVersion\":\"v1\",\"kind\":\"Secret\",\"metadata\":{\"name\":\"s\"}}"}`
	cmCreate     = `{"verb":"create","apiVersion":"v1","resource":"configmaps","namespace":"default","name":"c","body":"{\"apiVersion\":\"v1\",\"kind\":\"ConfigMap\",\"metadata\":{\"name\":\"c\"}}"}`
)

func TestT11_ListFlagsAProposalWithNoStoredRiskSignal(t *testing.T) {
	f := &fakeKube{list: v1alpha1.SREProposalList{Items: []v1alpha1.SREProposal{*named("risky", secretCreate), *named("calm", cmCreate)}}}
	f.list.Continue = "next-page"
	_, m, h := newFakeEngine(f)

	rr := serve(h, "/api/proposals?limit=2&continue=tok", "viewer-token")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	var got ProposalListResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Continue != "next-page" || len(got.Items) != 2 {
		t.Fatalf("continue %q, %d items", got.Continue, len(got.Items))
	}
	risky, calm := got.Items[0], got.Items[1]
	if !risky.HighRisk || len(risky.Static) == 0 || risky.Proposal.Spec.RiskExplanation != "" {
		t.Errorf("risky: highRisk=%v static=%v", risky.HighRisk, risky.Static)
	}
	if calm.HighRisk || calm.Static == nil || len(calm.Static) != 0 {
		t.Errorf("calm: highRisk=%v static=%#v (want an empty, non-nil list)", calm.HighRisk, calm.Static)
	}
	reason := string(risky.Static[0].Reason)
	if n := testutil.ToFloat64(m.HighRisk.WithLabelValues("Api", reason)); n != 1 {
		t.Errorf("kaddie_ui_high_risk_total{Api,%s} = %v, want 1", reason, n)
	}
	if n := testutil.CollectAndCount(m.HighRisk); n != 1 {
		t.Errorf("%d series, want only the flagged proposal's", n)
	}

	f.mu.Lock()
	defer f.mu.Unlock()
	var proposalCalls []string
	for i, c := range f.calls {
		if f.auths[i] != "Bearer viewer-token" {
			t.Errorf("call %q carried %q", c, f.auths[i])
		}
		if strings.Contains(c, "/sreproposals") {
			proposalCalls = append(proposalCalls, c)
		} else if !strings.HasPrefix(c, "GET /api") && !strings.HasPrefix(c, "GET /openapi") {
			t.Errorf("unexpected call %q", c)
		}
	}
	if len(proposalCalls) != 1 || !strings.HasPrefix(proposalCalls[0], "GET /apis/kaddie.org/v1alpha1/namespaces/kaddie-system/sreproposals?") ||
		!strings.Contains(proposalCalls[0], "limit=2") || !strings.Contains(proposalCalls[0], "continue=tok") {
		t.Errorf("proposal calls = %v", proposalCalls)
	}
}

func TestT11_GetFlagsOneProposalAndDoesNotCountTheMetric(t *testing.T) {
	f := &fakeKube{one: named("risky", secretCreate)}
	_, m, h := newFakeEngine(f)
	rr := serve(h, "/api/proposals/risky", "t")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	var v ProposalView
	if err := json.Unmarshal(rr.Body.Bytes(), &v); err != nil {
		t.Fatal(err)
	}
	if !v.HighRisk || len(v.Static) == 0 || v.Proposal.Name != "risky" {
		t.Errorf("view = %+v", v)
	}
	if n := testutil.CollectAndCount(m.HighRisk); n != 0 {
		t.Errorf("a get counted %d high-risk series", n)
	}
}

func TestListSaysWhichChangesAreRepositoryRequests(t *testing.T) {
	const (
		shopPath = `{"name":"shop","path":"apps/shop","tool":"Helm","namespace":"shop","extraArgs":["--values","prod.yaml"]}`
		docsPath = `{"name":"docs","path":".","tool":"Plain"}`
		add      = `{"op":"add","path":"/spec/repositories/-","value":{"name":"shop","url":"https://git.example.com/org/shop.git","targetBranch":"main","deployPaths":[` + shopPath + `,` + docsPath + `]}}`
		test     = `{"op":"test","path":"/spec/repositories/1/name","value":"shop"}`
		set      = `{"op":"replace","path":"/spec/repositories/1/deployPaths","value":[` + shopPath + `]}`
		pause    = `{"op":"replace","path":"/spec/mode","value":"ExecutionPaused"}`
	)
	tests := []struct {
		name, patchType, body string
		want                  string // the JSON of repository, or "" for none
	}{
		{"adds an entry", "json-patch", `[` + add + `]`,
			`{"action":"Add","name":"shop","url":"https://git.example.com/org/shop.git","targetBranch":"main","deployPaths":[` + shopPath + `,` + docsPath + `]}`},
		{"sets the deploy paths of an entry", "json-patch", `[` + test + `,` + set + `]`,
			`{"action":"Set","name":"shop","deployPaths":[` + shopPath + `]}`},
		{"removes every deploy path of an entry", "json-patch", `[` + test + `,{"op":"replace","path":"/spec/repositories/1/deployPaths","value":[]}]`,
			`{"action":"Set","name":"shop","deployPaths":[]}`},
		{"changes the mode", "json-patch", `[` + pause + `]`, ""},
		{"adds an entry and changes the mode", "json-patch", `[` + add + `,` + pause + `]`, ""},
		{"adds two entries", "json-patch", `[` + add + `,` + add + `]`, ""},
		{"removes an entry", "json-patch", `[{"op":"remove","path":"/spec/repositories/1"}]`, ""},
		{"changes the target branch of an entry", "json-patch", `[` + test + `,{"op":"replace","path":"/spec/repositories/1/targetBranch","value":"prod"}]`, ""},
		{"sets deploy paths without testing the name", "json-patch", `[` + set + `]`, ""},
		{"replaces the list with a merge patch", "merge-patch", `{"spec":{"repositories":[{"name":"shop","url":"https://git.example.com/org/shop.git","targetBranch":"main"}]}}`, ""},
	}
	f := &fakeKube{}
	for _, tt := range tests {
		p := named("change", "")
		p.Spec.API.Requests = []v1alpha1.APIRequest{{RequestFields: v1alpha1.RequestFields{
			Verb: v1alpha1.RequestVerbPatch, APIVersion: "kaddie.org/v1alpha1", Resource: "sreconfigs", Name: "default",
			PatchType: v1alpha1.PatchType("application/" + tt.patchType + "+json"), Body: tt.body,
		}}}
		f.list.Items = append(f.list.Items, *p)
	}
	_, _, h := newFakeEngine(f)
	var got struct {
		Items []struct{ Repository json.RawMessage }
	}
	if rr := serve(h, "/api/proposals", "t"); json.Unmarshal(rr.Body.Bytes(), &got) != nil || len(got.Items) != len(tests) {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	for i, tt := range tests {
		if repository := string(got.Items[i].Repository); repository != tt.want {
			t.Errorf("a change that %s: repository = %s, want %s", tt.name, repository, tt.want)
		}
	}
}

func TestT11_ListCachesNothingAcrossRequests(t *testing.T) {
	f := &fakeKube{list: v1alpha1.SREProposalList{Items: []v1alpha1.SREProposal{*named("a", secretCreate)}}}
	_, _, h := newFakeEngine(f)
	var first ProposalListResponse
	_ = json.Unmarshal(serve(h, "/api/proposals", "t").Body.Bytes(), &first)
	if !first.Items[0].HighRisk {
		t.Fatal("not flagged")
	}
	f.list.Items[0] = *named("a", cmCreate)
	var second ProposalListResponse
	_ = json.Unmarshal(serve(h, "/api/proposals", "t").Body.Bytes(), &second)
	if second.Items[0].HighRisk {
		t.Error("the second list reused the first evaluation")
	}
}

func TestUIExec_GitProposalWithAFailedRenderIsHighRisk(t *testing.T) {
	git := func(phase v1alpha1.RenderPhase, push bool) *v1alpha1.SREProposal {
		p := &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: "g", Namespace: "kaddie-system"}}
		p.Spec.Type = v1alpha1.ProposalTypeGit
		p.Spec.Git = &v1alpha1.GitProposal{Repository: "r", BaseSHA: strings.Repeat("a", 40), Edits: []v1alpha1.GitEdit{{Path: "a.yaml", Operation: v1alpha1.EditOperationDelete}}}
		p.Status.Render = &v1alpha1.RenderStatus{Phase: phase}
		if push {
			p.Status.PushFailure = &v1alpha1.PushFailure{}
		}
		return p
	}
	f := &fakeKube{config: registering(v1alpha1.Repository{Name: "r"}),
		list: v1alpha1.SREProposalList{Items: []v1alpha1.SREProposal{*git("Failed", false), *git("Rendered", false), *git("Rendered", true)}}}
	_, m, h := newFakeEngine(f)
	var got ProposalListResponse
	_ = json.Unmarshal(serve(h, "/api/proposals", "t").Body.Bytes(), &got)
	if !got.Items[0].HighRisk || !got.Items[0].RenderFailed || len(got.Items[0].Static) != 0 {
		t.Errorf("failed render: %+v", got.Items[0])
	}
	if got.Items[1].HighRisk || got.Items[2].HighRisk {
		t.Error("a rendered proposal, or a push failure, is not high risk")
	}
	if n := testutil.ToFloat64(m.HighRisk.WithLabelValues("Git", ReasonRenderFailed)); n != 1 {
		t.Errorf("Git/RenderFailed = %v, want 1", n)
	}
}

func TestUIExec_ListAndGetErrors(t *testing.T) {
	cases := []struct {
		name, path, token string
		kube              int
		status            int
		code              string
	}{
		{"no token", "/api/proposals", "", 0, 401, "Unauthenticated"},
		{"token rejected", "/api/proposals", "t", 401, 401, "Unauthenticated"},
		{"list forbidden", "/api/proposals", "t", 403, 403, "Forbidden"},
		{"get forbidden", "/api/proposals/x", "t", 403, 403, "Forbidden"},
		{"get missing", "/api/proposals/x", "t", 404, 404, "NotFound"},
		{"stale continue", "/api/proposals?continue=old", "t", 410, 400, "BadRequest"},
		{"bad limit", "/api/proposals?limit=0", "t", 0, 400, "BadRequest"},
		{"huge limit", "/api/proposals?limit=100000", "t", 0, 400, "BadRequest"},
		{"bad name", "/api/proposals/Not_A_Name", "t", 0, 400, "BadRequest"},
		{"apiserver down", "/api/proposals", "t", 500, 502, "UpstreamError"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			_, _, h := newFakeEngine(&fakeKube{status: c.kube})
			rr := serve(h, c.path, c.token)
			var env struct{ Error struct{ Code string } }
			_ = json.Unmarshal(rr.Body.Bytes(), &env)
			if rr.Code != c.status || env.Error.Code != c.code {
				t.Errorf("got %d %s (%s), want %d %s", rr.Code, env.Error.Code, rr.Body, c.status, c.code)
			}
		})
	}
}

func TestUT13_ListFlagAgreesWithKaddieToolsOnTheConformanceVectors(t *testing.T) {
	vectors, err := conformance.Load("../../../test/conformance/proposal")
	if err != nil {
		t.Fatal(err)
	}
	s := &session{schemas: schema.Vendored()}
	reg := registrations{repositories: []v1alpha1.Repository{{Name: "platform"}}}
	engine := conformance.Engine{
		Static: func(p *v1alpha1.SREProposal) []proposal.Finding {
			return withoutEdits(s.viewOf(p.DeepCopy(), reg).Static)
		},
		Exact: uiEngine().Exact,
	}
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			for _, d := range conformance.Check(v, engine) {
				t.Error(d)
			}
			view := s.viewOf(v.Proposal.DeepCopy(), reg)
			if want := len(v.Static) > 0 || hasRenderFailed(&v.Proposal); view.HighRisk != want {
				t.Errorf("highRisk = %v, want %v", view.HighRisk, want)
			}
		})
	}
	if len(vectors) < 50 {
		t.Fatalf("only %d vectors", len(vectors))
	}
}
