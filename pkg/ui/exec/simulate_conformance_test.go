package exec

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strconv"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	dynamicfake "k8s.io/client-go/dynamic/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/conformance"
	proposalschema "github.com/kaddieorg/kaddie/pkg/proposal/schema"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	kubediscovery "github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
	"github.com/kaddieorg/kaddie/pkg/tools/propose"
)

// vectorKube is the cluster of one conformance vector request: it serves the
// vector's observed live object and dry run, and nothing else.
type vectorKube struct {
	req v1alpha1.RequestFields
	obs *proposal.Observed
}

func (k vectorKube) RoundTrip(r *http.Request) (*http.Response, error) {
	status, body := http.StatusNotFound, `{"kind":"Status","status":"Failure","code":404}`
	gv := k.req.APIVersion
	name := k.req.Resource
	if k.req.Subresource != "" {
		name += "/" + k.req.Subresource
	}
	switch {
	case r.Method == http.MethodGet && (r.URL.Path == "/apis/"+gv || (gv == "v1" && r.URL.Path == "/api/v1")):
		list := metav1.APIResourceList{TypeMeta: metav1.TypeMeta{Kind: "APIResourceList"}, GroupVersion: gv,
			APIResources: []metav1.APIResource{{Name: name, Namespaced: k.req.Namespace != ""}}}
		b, _ := json.Marshal(list)
		status, body = http.StatusOK, string(b)
	case r.URL.Query().Get("dryRun") == "All" && k.obs != nil:
		status, body = http.StatusOK, string(k.obs.DryRun)
	case r.URL.Query().Get("dryRun") == "All":
		status, body = http.StatusForbidden, `{"kind":"Status","status":"Failure","code":403,"reason":"Forbidden","message":"no"}`
	case r.Method == http.MethodGet && r.URL.Path == callPath(k.req) && k.obs != nil && len(k.obs.Live) > 0:
		status, body = http.StatusOK, string(k.obs.Live)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: r}, nil
}

func vendoredEngine(tr http.RoundTripper) http.Handler {
	e := New(Deps{KubeAPIServer: "https://kube.invalid", Transport: tr})
	e.schemasFor = func(discovery.DiscoveryInterface) proposalschema.Provider { return proposalschema.Vendored() }
	mux := http.NewServeMux()
	e.Routes(mux)
	return mux
}

// simulated runs the simulator over HTTP, as a viewer would.
func simulated(t *testing.T, req v1alpha1.APIRequest, obs *proposal.Observed) SimulateResponse {
	t.Helper()
	body, err := json.Marshal(SimulateRequest{Request: &req})
	if err != nil {
		t.Fatal(err)
	}
	return decodeSim(t, simulateCall(vendoredEngine(vectorKube{req: req.RequestFields, obs: obs}), "viewer", string(body)))
}

// listed is the static findings the proposal list shows for p.
func listed(t *testing.T, p *v1alpha1.SREProposal) []proposal.Finding {
	t.Helper()
	p = p.DeepCopy()
	p.Name = "p"
	f := &fakeKube{list: v1alpha1.SREProposalList{Items: []v1alpha1.SREProposal{*p}}}
	e := New(Deps{KubeAPIServer: "https://kube.invalid", Transport: f})
	e.schemasFor = func(discovery.DiscoveryInterface) proposalschema.Provider { return proposalschema.Vendored() }
	mux := http.NewServeMux()
	e.Routes(mux)
	rr := serve(mux, "/api/proposals", "viewer")
	var got ProposalListResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil || len(got.Items) != 1 {
		t.Fatalf("list: %v %s", err, rr.Body)
	}
	return withoutEdits(got.Items[0].Static)
}

// toolsPreCheck is the findings kaddie-tools' propose reports for p.
func toolsPreCheck(t *testing.T, p *v1alpha1.SREProposal) []proposal.Finding {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	cfg := &v1alpha1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.SREConfigName}, Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeEnabled, Repositories: conformance.Registered(p)}}
	d := propose.Deps{Cluster: fake.NewClientBuilder().WithScheme(scheme).WithObjects(cfg).Build(), Namespace: "kaddie-system",
		Redactor: noRedactor{}, Schemas: proposalschema.Vendored(), Types: nothingReadable{asked: proposal.ReadRequestTypes(p.Spec.API.Requests)}, Dynamic: dynamicfake.NewSimpleDynamicClient(runtime.NewScheme()), Git: anyGit{}}
	args, err := json.Marshal(map[string]any{"requests": p.Spec.API.Requests, "justification": "a conformance vector"})
	if err != nil {
		t.Fatal(err)
	}
	for _, b := range propose.Tools(d) {
		if b.Def.WireName != "propose" {
			continue
		}
		_, err = b.Handle(context.Background(), catalog.Call{Session: "ses", Run: "run", Args: args})
	}
	var e *api.Error
	switch {
	case err == nil:
		return nil
	case errors.As(err, &e) && e.Details["findings"] != nil:
		return e.Details["findings"].([]proposal.Finding)
	}
	t.Fatalf("propose neither created the proposal nor reported findings: %v", err)
	return nil
}

// nothingReadable reports the types asked for as type-only.
type nothingReadable struct {
	propose.Types
	asked []proposal.ReadType
}

func (n nothingReadable) Snapshot() *kubediscovery.Snapshot {
	snap := &kubediscovery.Snapshot{}
	for _, t := range n.asked {
		snap.Types = append(snap.Types, kubediscovery.Type{Group: t.Group, Resource: t.Resource, Status: kubediscovery.TypeOnly})
	}
	return snap
}

type anyGit struct{ propose.Git }

func (anyGit) CheckURL(string) error     { return nil }
func (anyGit) HasCredential(string) bool { return true }

func (nothingReadable) ResolveReadable(context.Context, string, *string) (kubediscovery.Type, error) {
	return kubediscovery.Type{}, errors.New("not readable")
}

type noRedactor struct{}

func (noRedactor) RedactObject(context.Context, schema.GroupVersionKind, map[string]any) (map[string]any, error) {
	return nil, errors.New("unused")
}

func same(a, b []proposal.Finding) bool {
	if len(a) == 0 || len(b) == 0 {
		return len(a) == len(b)
	}
	ja, _ := json.Marshal(a)
	jb, _ := json.Marshal(b)
	return string(ja) == string(jb)
}

// UT13: the simulator's static findings, the proposal list's and kaddie-tools'
// pre-check agree for every request of every Api vector, each taken as the
// one request the simulator evaluates; and its exact findings are the
// executor's.
func TestUT13_SimulatorAgreesWithListToolsAndExecutorOnEveryVector(t *testing.T) {
	vectors, err := conformance.Load("../../../test/conformance/proposal")
	if err != nil {
		t.Fatal(err)
	}
	requests, exact := 0, 0
	for _, v := range vectors {
		if v.Proposal.Spec.Type != v1alpha1.ProposalTypeAPI || v.Proposal.Spec.API == nil {
			continue
		}
		for i, req := range v.Proposal.Spec.API.Requests {
			requests++
			t.Run(v.Name+"/"+strconv.Itoa(i), func(t *testing.T) {
				one := simulatedProposal(req)
				var obs *proposal.Observed
				for _, o := range v.Observed {
					if o.Request == i {
						o.Request = 0
						obs = &o
					}
				}
				got := simulated(t, req, obs)

				if want := listed(t, one); !same(got.Static.Findings, want) {
					t.Errorf("static findings differ from the proposal list's:\n sim  %+v\n list %+v", got.Static.Findings, want)
				}
				if want := toolsPreCheck(t, one); !same(got.Static.Findings, want) {
					t.Errorf("static findings differ from kaddie-tools':\n sim   %+v\n tools %+v", got.Static.Findings, want)
				}
				if obs == nil || !got.Exact.Available {
					return
				}
				exact++
				want := exactFindings(one, []proposal.Observed{*obs}, proposalschema.Vendored())[0]
				if !same(got.Exact.Findings, want) {
					t.Errorf("exact findings differ from the executor's:\n sim      %+v\n executor %+v", got.Exact.Findings, want)
				}
			})
		}
	}
	if requests < 50 || exact < 5 {
		t.Fatalf("only %d requests ran, %d of them exact", requests, exact)
	}
}
