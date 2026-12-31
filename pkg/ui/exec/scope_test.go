package exec

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const liveRole = `{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole",` +
	`"metadata":{"name":"kaddie-agent-read","resourceVersion":"7","managedFields":[{"manager":"helm"}]},` +
	`"rules":[{"apiGroups":[""],"resources":["pods"],"verbs":["get","list","watch"]}]}`

type roleKube struct {
	mu        sync.Mutex
	calls     []string
	getStatus int
	putStatus int
}

func (f *roleKube) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req.Method+" "+req.URL.RequestURI()+" "+req.Header.Get("Authorization"))
	f.mu.Unlock()
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: req}, nil
	}
	failure := func(status int) (*http.Response, error) {
		return reply(status, `{"kind":"Status","status":"Failure","reason":"Forbidden","message":"no"}`)
	}
	if req.URL.Path != agentReadRolePath {
		return reply(http.StatusNotFound, `{}`)
	}
	switch req.Method {
	case http.MethodGet:
		if f.getStatus != 0 {
			return failure(f.getStatus)
		}
		return reply(http.StatusOK, liveRole)
	case http.MethodPut:
		if f.putStatus != 0 {
			return failure(f.putStatus)
		}
		b, _ := io.ReadAll(req.Body)
		return reply(http.StatusOK, string(b))
	case http.MethodPatch:
		return reply(http.StatusOK, strings.Replace(liveRole, `"verbs":["get","list","watch"]}]`,
			`"verbs":["get","list","watch"]},{"apiGroups":["cert-manager.io"],"resources":["certificates"],"verbs":["get","list","watch"]}]`, 1))
	}
	return reply(http.StatusMethodNotAllowed, `{}`)
}

func scopeEngine(f *roleKube) http.Handler {
	e := New(Deps{Metrics: server.NewMetrics("test"), KubeAPIServer: "https://kube.invalid", Transport: f})
	mux := http.NewServeMux()
	e.Routes(mux)
	return mux
}

func postScope(t *testing.T, h http.Handler, role string) (*httptest.ResponseRecorder, ScopePreview) {
	t.Helper()
	body, _ := json.Marshal(map[string]json.RawMessage{"role": json.RawMessage(role)})
	req := httptest.NewRequest(http.MethodPost, "/api/scope/preview", bytes.NewReader(body))
	req.Header.Set("Authorization", "Bearer viewer-token")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	var out ScopePreview
	if rr.Code == http.StatusOK {
		if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
			t.Fatalf("answer is not a ScopePreview: %v\n%s", err, rr.Body)
		}
	}
	return rr, out
}

func editedRole(extraRule string) string {
	return `{"apiVersion":"rbac.authorization.k8s.io/v1","kind":"ClusterRole","metadata":{"name":"kaddie-agent-read","resourceVersion":"7"},` +
		`"rules":[{"apiGroups":[""],"resources":["pods"],"verbs":["get","list","watch"]},` + extraRule + `]}`
}

// TestUT12_ScopePreviewDryRunsTheEditAsTheViewer: the edit goes to the
// kube-apiserver as a dry-run PUT with the viewer's token, and the answer is
// the field diff and no problems for a read rule.
func TestUT12_ScopePreviewDryRunsTheEditAsTheViewer(t *testing.T) {
	f := &roleKube{}
	rr, out := postScope(t, scopeEngine(f), editedRole(`{"apiGroups":["cert-manager.io"],"resources":["certificates"],"verbs":["get","list","watch"]}`))
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	if !out.DryRun.OK || out.HighRisk || len(out.Problems) != 0 {
		t.Errorf("preview = %+v, want an OK dry run with no problems", out)
	}
	if len(out.Diff) != 5 {
		t.Errorf("diff = %+v, want the five leaves of the added rule", out.Diff)
	}
	for _, c := range out.Diff {
		if !strings.HasPrefix(c.Path, "rules[1].") || len(c.Before) != 0 {
			t.Errorf("change %+v is not part of the added rule", c)
		}
	}
	want := []string{
		"GET " + agentReadRolePath + " Bearer viewer-token",
		"PUT " + agentReadRolePath + "?dryRun=All Bearer viewer-token",
	}
	if strings.Join(f.calls, "\n") != strings.Join(want, "\n") {
		t.Errorf("calls =\n%s\nwant\n%s", strings.Join(f.calls, "\n"), strings.Join(want, "\n"))
	}
}

// TestUT12_ScopePreviewFlagsARuleTheReadRoleRuleForbids: a rule on secrets
// is high risk, with the failing rule and its reason named.
func TestUT12_ScopePreviewFlagsARuleTheReadRoleRuleForbids(t *testing.T) {
	_, out := postScope(t, scopeEngine(&roleKube{}), editedRole(`{"apiGroups":[""],"resources":["secrets"],"verbs":["get"]}`))
	if !out.HighRisk || len(out.Problems) != 1 || out.Problems[0] != (proposal.RoleProblem{Rule: 1, Problem: "secrets"}) {
		t.Errorf("preview = %+v, want rule 1 flagged for secrets", out)
	}
}

func TestScopePreviewRefusals(t *testing.T) {
	for _, tt := range []struct {
		name   string
		f      *roleKube
		role   string
		status int
	}{
		{"another role", &roleKube{}, strings.Replace(editedRole(`{}`), "kaddie-agent-read", "cluster-admin", 1), http.StatusBadRequest},
		{"no resourceVersion", &roleKube{}, strings.Replace(editedRole(`{}`), `,"resourceVersion":"7"`, "", 1), http.StatusBadRequest},
		{"not a role", &roleKube{}, `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"kaddie-agent-read","resourceVersion":"7"}}`, http.StatusBadRequest},
		{"the viewer can't read the role", &roleKube{getStatus: http.StatusForbidden}, editedRole(`{}`), http.StatusForbidden},
	} {
		t.Run(tt.name, func(t *testing.T) {
			rr, _ := postScope(t, scopeEngine(tt.f), tt.role)
			if rr.Code != tt.status {
				t.Fatalf("status %d, want %d: %s", rr.Code, tt.status, rr.Body)
			}
			for _, c := range tt.f.calls {
				if strings.HasPrefix(c, "PUT") {
					t.Errorf("sent %s", c)
				}
			}
		})
	}
}

// TestUT12_ScopePreviewFlagsARefusedEdit: a dry run the server refuses comes
// back as the refusal, and the operator still sees which rules are high risk.
func TestUT12_ScopePreviewFlagsARefusedEdit(t *testing.T) {
	rr, out := postScope(t, scopeEngine(&roleKube{putStatus: http.StatusForbidden}), editedRole(`{"apiGroups":[""],"resources":["secrets"],"verbs":["get"]}`))
	if rr.Code != http.StatusOK || out.DryRun.OK || !out.DryRun.Forbidden {
		t.Errorf("status %d, preview %+v, want a forbidden dry run", rr.Code, out)
	}
	if !out.HighRisk || len(out.Problems) != 1 || out.Problems[0].Rule != 1 {
		t.Errorf("problems = %+v, want rule 1 flagged", out.Problems)
	}
}

// TestUT12_PreviewOfAReadRolePatchCarriesTheResultingRole: the review view's
// preview of a read proposal holds the role as the dry run leaves it, without
// managedFields, and a proposal view names the type it asks for.
func TestUT12_PreviewOfAReadRolePatchCarriesTheResultingRole(t *testing.T) {
	e := New(Deps{Metrics: server.NewMetrics("test"), KubeAPIServer: "https://kube.invalid", Transport: &roleKube{}})
	s, err := e.newSession("viewer-token", "")
	if err != nil {
		t.Fatal(err)
	}
	req, err := proposal.BuildReadProposal("cert-manager.io", "certificates")
	if err != nil {
		t.Fatal(err)
	}
	rp, _, err := s.previewRequest(context.Background(), simulatedProposal(req), 0)
	if err != nil {
		t.Fatal(err)
	}
	var role struct {
		Metadata map[string]any `json:"metadata"`
		Rules    []any          `json:"rules"`
	}
	if err := json.Unmarshal(rp.Role, &role); err != nil || len(role.Rules) != 2 {
		t.Fatalf("role = %s (%v), want the role with the added rule", rp.Role, err)
	}
	if _, ok := role.Metadata["managedFields"]; ok {
		t.Error("the role keeps managedFields")
	}

	other, _, err := s.previewRequest(context.Background(), simulatedProposal(v1alpha1.APIRequest{RequestFields: v1alpha1.RequestFields{
		Verb: v1alpha1.RequestVerbPatch, APIVersion: "rbac.authorization.k8s.io/v1", Resource: "clusterroles", Name: "view",
		PatchType: v1alpha1.PatchTypeMergePatch, Body: `{}`,
	}}), 0)
	if err == nil && other.Role != nil {
		t.Error("a patch of another role carries a role")
	}

	p := &v1alpha1.SREProposal{Spec: v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeAPI, API: &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{req}}}}
	if v := s.viewOf(p, registrations{}); v.ReadType == nil || *v.ReadType != (proposal.ReadType{Group: "cert-manager.io", Resource: "certificates"}) {
		t.Errorf("readType = %+v", v.ReadType)
	}
	if v := s.viewOf(named("scale", `{"verb":"delete","apiVersion":"v1","resource":"pods","namespace":"a","name":"x"}`), registrations{}); v.ReadType != nil {
		t.Errorf("a remediation has readType %+v", v.ReadType)
	}
}
