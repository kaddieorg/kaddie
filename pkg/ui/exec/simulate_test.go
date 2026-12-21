package exec

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"regexp"
	"strings"
	"sync"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/proposal"
)

// simKube serves discovery, the live deployment and dry runs, and records
// every call so a test can see that nothing but dryRun=All writes reached it.
type simKube struct {
	mu     sync.Mutex
	calls  []string
	dryRun func(method string) (int, string)
}

const liveDeployment = `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"payments"},"spec":{"replicas":1}}`

func (k *simKube) RoundTrip(req *http.Request) (*http.Response, error) {
	k.mu.Lock()
	k.calls = append(k.calls, req.Method+" "+req.URL.RequestURI())
	k.mu.Unlock()
	status, body := http.StatusNotFound, `{"kind":"Status","status":"Failure","code":404}`
	switch {
	case req.Method == http.MethodGet && req.URL.Path == "/apis/apps/v1":
		status, body = 200, `{"kind":"APIResourceList","groupVersion":"apps/v1","resources":[{"name":"deployments","namespaced":true},{"name":"deployments/scale","namespaced":true}]}`
	case req.Method == http.MethodGet && req.URL.Path == "/apis/apps/v1/namespaces/payments/deployments/api":
		status, body = 200, liveDeployment
	case req.URL.Query().Get("dryRun") == "All":
		status, body = k.dryRun(req.Method)
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: req}, nil
}

func (k *simKube) writes() []string {
	k.mu.Lock()
	defer k.mu.Unlock()
	var out []string
	for _, c := range k.calls {
		if !strings.HasPrefix(c, "GET ") {
			out = append(out, c)
		}
	}
	return out
}

func okDryRun(string) (int, string) {
	return 200, `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"payments"},"spec":{"replicas":3,"template":{"spec":{"hostNetwork":true}}}}`
}

func simulateCall(h http.Handler, token, body string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(http.MethodPost, "/api/policy/simulate", strings.NewReader(body))
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr
}

func engineOn(k *simKube) http.Handler {
	e := New(Deps{KubeAPIServer: "https://kube.invalid", Transport: k})
	mux := http.NewServeMux()
	e.Routes(mux)
	return mux
}

const scalePatch = `{"request":{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","namespace":"payments","name":"api","patchType":"application/merge-patch+json","body":"{\"spec\":{\"replicas\":3}}"}}`

func decodeSim(t *testing.T, rr *httptest.ResponseRecorder) SimulateResponse {
	t.Helper()
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	var out SimulateResponse
	if err := json.Unmarshal(rr.Body.Bytes(), &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestUT13_SimulateGivesStaticAndExactAndWritesOnlyDryRuns(t *testing.T) {
	k := &simKube{dryRun: okDryRun}
	got := decodeSim(t, simulateCall(engineOn(k), "viewer", scalePatch))

	if got.Static.Findings == nil || len(got.Static.Findings) != 0 {
		t.Errorf("static findings = %#v, want an empty list", got.Static.Findings)
	}
	if len(got.Static.AssumedChanges) != 1 || got.Static.AssumedChanges[0].Path != "spec.replicas" {
		t.Errorf("assumed changes = %+v", got.Static.AssumedChanges)
	}
	ex := got.Exact
	if !ex.Available || ex.DryRun == nil || !ex.DryRun.OK {
		t.Fatalf("exact = %+v", ex)
	}
	paths := map[string]bool{}
	for _, c := range ex.Changes {
		paths[c.Path] = c.Admission
	}
	if admitted, ok := paths["spec.replicas"]; !ok || admitted {
		t.Errorf("changes = %+v, want spec.replicas as the request's own", ex.Changes)
	}
	admitted := 0
	for p, a := range paths {
		if a {
			admitted++
			if !strings.HasPrefix(p, "spec.template") {
				t.Errorf("%s is marked as added by admission", p)
			}
		}
	}
	if admitted != 1 {
		t.Errorf("changes = %+v, want one added by admission", ex.Changes)
	}
	if len(ex.Findings) != 1 || ex.Findings[0].Reason != proposal.WorkloadField || ex.Findings[0].Source != proposal.SourceAdmission {
		t.Errorf("exact findings = %+v, want one admission-attributed WorkloadField", ex.Findings)
	}

	writes := k.writes()
	if len(writes) != 1 || !strings.HasPrefix(writes[0], "PATCH ") || !strings.Contains(writes[0], "dryRun=All") {
		t.Errorf("non-read calls = %v, want exactly one dryRun=All patch", writes)
	}
}

func TestUT13_SimulateCreateAndDeleteOnlyDryRun(t *testing.T) {
	k := &simKube{dryRun: okDryRun}
	h := engineOn(k)
	for _, body := range []string{
		`{"request":{"verb":"delete","apiVersion":"apps/v1","resource":"deployments","namespace":"payments","name":"api"}}`,
		`{"request":{"verb":"create","apiVersion":"apps/v1","resource":"deployments","namespace":"payments","body":"{\"apiVersion\":\"apps/v1\",\"kind\":\"Deployment\",\"metadata\":{\"name\":\"api\"}}"}}`,
	} {
		if rr := simulateCall(h, "viewer", body); rr.Code != http.StatusOK {
			t.Fatalf("%d: %s", rr.Code, rr.Body)
		}
	}
	w := k.writes()
	if len(w) != 2 {
		t.Fatalf("writes = %v", w)
	}
	for _, c := range w {
		if !strings.Contains(c, "dryRun=All") {
			t.Errorf("%q is not a dry run", c)
		}
	}
}

func TestUT13_SimulateSaysWhyExactIsUnavailable(t *testing.T) {
	forbidden := func(string) (int, string) {
		return 403, `{"kind":"Status","status":"Failure","code":403,"reason":"Forbidden","message":"deployments.apps \"api\" is forbidden"}`
	}
	k := &simKube{dryRun: forbidden}
	got := decodeSim(t, simulateCall(engineOn(k), "viewer", scalePatch))
	if got.Exact.Available || !strings.Contains(got.Exact.Reason, "not allowed") || got.Exact.DryRun == nil || !got.Exact.DryRun.Forbidden {
		t.Errorf("exact = %+v", got.Exact)
	}
	if got.Static.Findings == nil {
		t.Error("static must still be answered")
	}

	k = &simKube{dryRun: okDryRun}
	unknown := `{"request":{"verb":"create","apiVersion":"gone.example.com/v1","resource":"things","namespace":"a","body":"{}"}}`
	got = decodeSim(t, simulateCall(engineOn(k), "viewer", unknown))
	if got.Exact.Available || !strings.Contains(got.Exact.Reason, "does not serve") {
		t.Errorf("exact = %+v", got.Exact)
	}
	if w := k.writes(); len(w) != 0 {
		t.Errorf("an unresolvable request reached the cluster: %v", w)
	}

	malformed := `{"request":{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","namespace":"payments","patchType":"application/merge-patch+json","body":"{}"}}`
	got = decodeSim(t, simulateCall(engineOn(k), "viewer", malformed))
	if got.Exact.Available || got.Exact.Reason == "" {
		t.Errorf("exact = %+v", got.Exact)
	}
	found := false
	for _, f := range got.Static.Findings {
		found = found || f.Reason == proposal.Malformed
	}
	if !found {
		t.Errorf("static = %+v, want Malformed as a proposal gets it", got.Static.Findings)
	}
}

func TestUT13_SimulateStaticFlagsAProtectedRequestWithoutTheCluster(t *testing.T) {
	k := &simKube{dryRun: okDryRun}
	body := `{"request":{"verb":"create","apiVersion":"v1","resource":"secrets","namespace":"default","name":"s","body":"{\"apiVersion\":\"v1\",\"kind\":\"Secret\",\"metadata\":{\"name\":\"s\"}}"}}`
	got := decodeSim(t, simulateCall(engineOn(k), "viewer", body))
	if len(got.Static.Findings) == 0 || got.Static.Findings[0].Reason != proposal.Secret {
		t.Errorf("static = %+v", got.Static.Findings)
	}
}

func TestUT13_SimulateRejectsWhatIsNotARequest(t *testing.T) {
	h := engineOn(&simKube{dryRun: okDryRun})
	for name, body := range map[string]string{
		"not json":      `nope`,
		"no request":    `{}`,
		"unknown field": `{"request":{"verb":"delete","bogus":1}}`,
		"wrong shape":   `{"request":"patch"}`,
	} {
		if rr := simulateCall(h, "viewer", body); rr.Code != http.StatusBadRequest {
			t.Errorf("%s: status %d", name, rr.Code)
		}
	}
	if rr := simulateCall(h, "", scalePatch); rr.Code != http.StatusUnauthorized {
		t.Errorf("no token: status %d", rr.Code)
	}
}

func TestUT13_BuiltinsAreTheCatalogueInOrderWithAnchors(t *testing.T) {
	_, _, h := newFakeEngine(&fakeKube{})
	rr := serve(h, "/api/policy/builtins", "viewer")
	if rr.Code != http.StatusOK {
		t.Fatalf("status %d: %s", rr.Code, rr.Body)
	}
	var got Builtins
	if err := json.Unmarshal(rr.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Version != proposal.ProtectionsVersion {
		t.Errorf("version %q", got.Version)
	}
	var ids, groups []string
	for _, g := range got.Groups {
		groups = append(groups, g.Name)
		for _, p := range g.Protections {
			ids = append(ids, p.ID)
			if p.ID == "" || p.Summary == "" || p.Explanation == "" {
				t.Errorf("protection %+v", p)
			}
		}
	}
	var wantIDs, wantGroups []string
	for _, p := range proposal.Protections() {
		wantIDs = append(wantIDs, string(p.Reason))
		if len(wantGroups) == 0 || wantGroups[len(wantGroups)-1] != p.Group {
			wantGroups = append(wantGroups, p.Group)
		}
	}
	if strings.Join(ids, ",") != strings.Join(wantIDs, ",") || strings.Join(groups, ",") != strings.Join(wantGroups, ",") {
		t.Errorf("ids %v groups %v, want %v %v", ids, groups, wantIDs, wantGroups)
	}
	if rr := serve(h, "/api/policy/builtins", ""); rr.Code != http.StatusUnauthorized {
		t.Errorf("no token: status %d", rr.Code)
	}
}

// The SPA links a finding to /policy/{id} only for a catalogue reason, and
// keeps its own list of them so a list needs no extra request.
func TestUT13_TheSPAKnowsExactlyTheCataloguesProtections(t *testing.T) {
	src, err := os.ReadFile("../../../web/src/api/policy.ts")
	if err != nil {
		t.Fatal(err)
	}
	m := regexp.MustCompile(`(?s)PROTECTION_IDS = \[(.*?)\] as const`).FindSubmatch(src)
	if m == nil {
		t.Fatal("PROTECTION_IDS not found in web/src/api/policy.ts")
	}
	var got, want []string
	for _, q := range regexp.MustCompile(`'([A-Za-z]+)'`).FindAllSubmatch(m[1], -1) {
		got = append(got, string(q[1]))
	}
	for _, p := range proposal.Protections() {
		want = append(want, string(p.Reason))
	}
	if strings.Join(got, ",") != strings.Join(want, ",") {
		t.Errorf("web PROTECTION_IDS = %v, catalogue = %v", got, want)
	}
}

func TestUT13_SimulateNeverReadsSecretsOrOpensStreams(t *testing.T) {
	for name, body := range map[string]string{
		"secret patch":  `{"request":{"verb":"patch","apiVersion":"v1","resource":"secrets","namespace":"payments","name":"s","patchType":"application/merge-patch+json","body":"{\"stringData\":{\"a\":\"b\"}}"}}`,
		"secret create": `{"request":{"verb":"create","apiVersion":"v1","resource":"secrets","namespace":"payments","body":"{\"apiVersion\":\"v1\",\"kind\":\"Secret\",\"metadata\":{\"name\":\"s\"}}"}}`,
		"exec":          `{"request":{"verb":"create","apiVersion":"v1","resource":"pods","subresource":"exec","namespace":"payments","name":"p","body":"{}"}}`,
		"portforward":   `{"request":{"verb":"create","apiVersion":"v1","resource":"pods","subresource":"portforward","namespace":"payments","name":"p","body":"{}"}}`,
	} {
		t.Run(name, func(t *testing.T) {
			k := &simKube{dryRun: okDryRun}
			got := decodeSim(t, simulateCall(engineOn(k), "viewer", body))
			if got.Exact.Available || got.Exact.Reason == "" || len(got.Exact.Changes) != 0 || got.Static.Findings == nil {
				t.Errorf("exact = %+v", got.Exact)
			}
			for _, c := range k.calls {
				if strings.Contains(c, "/namespaces/") || !strings.HasPrefix(c, "GET ") {
					t.Errorf("reached the object: %s", c)
				}
			}
		})
	}
}
