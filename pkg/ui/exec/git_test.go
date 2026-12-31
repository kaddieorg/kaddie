package exec

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitproposal/conformance"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
)

func withoutEdits(static []StaticFinding) []proposal.Finding {
	var out []proposal.Finding
	for _, f := range static {
		out = append(out, f.Finding)
	}
	return out
}

func registering(repos ...v1alpha1.Repository) func() (int, []byte) {
	return func() (int, []byte) {
		b, err := json.Marshal(v1alpha1.SREConfig{Spec: v1alpha1.SREConfigSpec{Repositories: repos}})
		if err != nil {
			panic(err)
		}
		return http.StatusOK, b
	}
}

func fileCreate(path, content string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationCreate, Content: &content}
}

func gitNamed(name string, edits ...v1alpha1.GitEdit) *v1alpha1.SREProposal {
	p := named(name, "")
	p.Spec.Type, p.Spec.API = v1alpha1.ProposalTypeGit, nil
	p.Spec.Git = &v1alpha1.GitProposal{Repository: "infra", BaseSHA: strings.Repeat("a", 40), Edits: edits}
	return p
}

type flag struct {
	Reason         string
	Edit, Document int
}

const absent = -1

func flagsOf(t *testing.T, static []StaticFinding) []flag {
	t.Helper()
	out := []flag{}
	for _, f := range static {
		if f.Explanation == "" || f.Request != proposal.NoRequest {
			t.Errorf("finding %+v has no explanation, or names a request", f)
		}
		got := flag{string(f.Reason), absent, absent}
		if f.Edit != nil {
			got.Edit = *f.Edit
		}
		if f.Document != nil {
			got.Document = *f.Document
		}
		out = append(out, got)
	}
	return out
}

const (
	plainConfigMap = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: a\n"
	plainSecret    = "apiVersion: v1\nkind: Secret\nmetadata:\n  name: s\n"
)

func TestGT7_GT9_GitProposalIsFlaggedByListAndGet(t *testing.T) {
	infra := v1alpha1.Repository{Name: "infra", DeployPaths: []v1alpha1.DeployPath{{Name: "system", Path: "system", Namespace: "kube-system"}}}
	proposals := map[string]struct {
		p    *v1alpha1.SREProposal
		want []flag
	}{
		"calm": {gitNamed("calm", fileCreate("a.yaml", plainConfigMap)), []flag{}},
		"risky": {gitNamed("risky",
			fileCreate("a.yaml", plainConfigMap+"---\n"+plainSecret),
			fileCreate(".github/workflows/ci.yaml", "a: \u200b\n")),
			[]flag{{"HighRiskPath", 1, absent}, {"InvisibleCharacter", 1, absent}, {"Secret", 0, 1}}},
		"deployed-to-kube-system": {gitNamed("deployed-to-kube-system", fileCreate("system/a.yaml", plainConfigMap)),
			[]flag{{"SystemNamespace", 0, 0}}},
	}
	f := &fakeKube{config: registering(infra)}
	for _, name := range []string{"calm", "risky", "deployed-to-kube-system"} {
		f.list.Items = append(f.list.Items, *proposals[name].p)
	}
	_, m, h := newFakeEngine(f)
	var list ProposalListResponse
	if err := json.Unmarshal(serve(h, "/api/proposals", "t").Body.Bytes(), &list); err != nil || len(list.Items) != len(proposals) {
		t.Fatalf("list: %v, %d items", err, len(list.Items))
	}
	for _, listed := range list.Items {
		name := listed.Proposal.Name
		t.Run(name, func(t *testing.T) {
			tc := proposals[name]
			f.one = tc.p
			var one ProposalView
			if err := json.Unmarshal(serve(h, "/api/proposals/"+name, "t").Body.Bytes(), &one); err != nil {
				t.Fatal(err)
			}
			for from, v := range map[string]ProposalView{"list": listed, "get": one} {
				if got := flagsOf(t, v.Static); !slices.Equal(got, tc.want) || v.HighRisk != (len(tc.want) > 0) {
					t.Errorf("%s: highRisk %v with %+v, want %+v", from, v.HighRisk, got, tc.want)
				}
			}
			rr := httptest.NewRecorder()
			req := httptest.NewRequest(http.MethodPost, "/api/proposals/"+name+"/preview", http.NoBody)
			req.Header.Set("Authorization", "Bearer t")
			h.ServeHTTP(rr, req)
			var pv Preview
			if err := json.Unmarshal(rr.Body.Bytes(), &pv); err != nil || pv.Name != name || pv.HighRisk != one.HighRisk {
				t.Errorf("preview: %v, highRisk %v: %s", err, pv.HighRisk, rr.Body)
			}
		})
	}
	if n := testutil.ToFloat64(m.HighRisk.WithLabelValues("Git", "HighRiskPath")); n != 1 {
		t.Errorf("kaddie_ui_high_risk_total{Git,HighRiskPath} = %v, want 1", n)
	}
}

func TestGT7_GitProposalForARepositoryNotSeenRegisteredIsFlagged(t *testing.T) {
	for name, tc := range map[string]struct {
		config func() (int, []byte)
		says   string
	}{
		"another repository is registered": {registering(v1alpha1.Repository{Name: "other"}), "not registered"},
		"no SREConfig":                     {nil, "not registered"},
		"the viewer can't read SREConfig":  {func() (int, []byte) { return http.StatusForbidden, []byte(`{}`) }, "can't read SREConfig"},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, h := newFakeEngine(&fakeKube{config: tc.config, one: gitNamed("g", fileCreate("a.yaml", plainConfigMap))})
			var v ProposalView
			if err := json.Unmarshal(serve(h, "/api/proposals/g", "t").Body.Bytes(), &v); err != nil {
				t.Fatal(err)
			}
			if got := flagsOf(t, v.Static); !v.HighRisk || !slices.Equal(got, []flag{{"UnregisteredRepository", absent, absent}}) {
				t.Fatalf("highRisk %v with %+v", v.HighRisk, got)
			}
			if !strings.Contains(v.Static[0].Explanation, tc.says) {
				t.Errorf("explanation = %q, want it to say %q", v.Static[0].Explanation, tc.says)
			}
		})
	}
}

// The shared vectors through the proposal view. kaddie-ui has no base, so the
// objects an Edit declares, and the edits that don't apply, are not its to find.
func TestGT7_GT9_GT10_GT15_GitVectorsThroughTheProposalView(t *testing.T) {
	vectors, err := conformance.Load("../../../test/conformance/gitproposal")
	if err != nil {
		t.Fatal(err)
	}
	s := &session{schemas: schema.Vendored()}
	declaredRan := 0
	for _, v := range vectors {
		t.Run(v.Name, func(t *testing.T) {
			var declared []conformance.Declared
			engine := conformance.Engine{Findings: func(g *v1alpha1.GitProposal, registered []v1alpha1.Repository) []gitproposal.Finding {
				for i := range registered {
					for _, ns := range v.Namespaces {
						registered[i].DeployPaths = append(registered[i].DeployPaths, v1alpha1.DeployPath{Name: ns, Path: ".", Namespace: ns})
					}
				}
				p := gitNamed("vector")
				p.Spec.Git = g
				var out []gitproposal.Finding
				for _, f := range s.viewOf(p, registrations{repositories: registered}).Static {
					switch {
					case f.Document != nil:
						declared = append(declared, conformance.Declared{Reason: f.Reason, Edit: *f.Edit, Document: *f.Document, Field: f.Field, Changed: f.Changed})
					case f.Edit != nil:
						out = append(out, gitproposal.Finding{Reason: gitproposal.Reason(f.Reason), Edit: *f.Edit})
					default:
						out = append(out, gitproposal.Finding{Reason: gitproposal.Reason(f.Reason), Edit: gitproposal.NoEdit})
					}
				}
				return out
			}}
			for _, d := range conformance.Check(v, engine) {
				t.Error(d)
			}
			if v.Refused != nil {
				return
			}
			var want []conformance.Declared
			for _, d := range v.Declared {
				if v.Git.Edits[d.Edit].Operation == v1alpha1.EditOperationCreate {
					want = append(want, d)
				}
			}
			declaredRan += len(want)
			if !reflect.DeepEqual(declared, want) {
				t.Errorf("declared: got %+v, want %+v", declared, want)
			}
		})
	}
	if declaredRan < 5 {
		t.Fatalf("only %d declared findings in %d vectors", declaredRan, len(vectors))
	}
}
