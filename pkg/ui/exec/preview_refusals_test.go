package exec

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

// Secret values the fake cluster holds or the proposal writes. None may reach
// the viewer through the preview.
const (
	livePassword = "TElWRS1QQVNTV09SRA==" // LIVE-PASSWORD
	liveToken    = "TElWRS1UT0tFTg=="     // LIVE-TOKEN
	newPassword  = "TkVXLVBBU1NXT1JE"     // NEW-PASSWORD
)

const liveSecret = `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db","namespace":"default","resourceVersion":"5"},` +
	`"data":{"password":"` + livePassword + `","token":"` + liveToken + `"}}`

// clusterKube is a cluster with one Secret, default/db, that serves pods,
// services, nodes and their connect subresources, and records every call.
type clusterKube struct {
	mu    sync.Mutex
	calls []string
	p     *v1alpha1.SREProposal
}

func (f *clusterKube) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req.Method+" "+req.URL.RequestURI())
	f.mu.Unlock()
	reply := func(status int, body string) (*http.Response, error) {
		return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: req}, nil
	}
	path, dryRun := req.URL.Path, req.URL.Query().Get("dryRun") == "All"
	switch {
	case path == proposalPath(f.p.Name) && req.Method == http.MethodGet:
		b, _ := json.Marshal(f.p)
		return reply(http.StatusOK, string(b))
	case path == proposalPath(f.p.Name)+"/status":
		b, _ := io.ReadAll(req.Body)
		return reply(http.StatusOK, string(b))
	case strings.HasSuffix(path, "/sreconfigs/"+v1alpha1.SREConfigName):
		return reply(http.StatusOK, `{"spec":{"mode":"Enabled"}}`)
	case path == "/apis/authentication.k8s.io/v1/selfsubjectreviews":
		return reply(http.StatusCreated, `{"status":{"userInfo":{"username":"alice"}}}`)
	case path == "/api/v1":
		return reply(http.StatusOK, `{"kind":"APIResourceList","groupVersion":"v1","resources":[`+
			`{"name":"secrets","namespaced":true,"kind":"Secret","verbs":["create","delete","get","patch"]},`+
			`{"name":"pods","namespaced":true,"kind":"Pod","verbs":["get"]},`+
			`{"name":"pods/exec","namespaced":true,"kind":"PodExecOptions","verbs":["create","get"]},`+
			`{"name":"pods/attach","namespaced":true,"kind":"PodAttachOptions","verbs":["create","get"]},`+
			`{"name":"pods/portforward","namespaced":true,"kind":"PodPortForwardOptions","verbs":["create","get"]},`+
			`{"name":"pods/proxy","namespaced":true,"kind":"PodProxyOptions","verbs":["create","delete","get","patch"]},`+
			`{"name":"services","namespaced":true,"kind":"Service","verbs":["get"]},`+
			`{"name":"services/proxy","namespaced":true,"kind":"ServiceProxyOptions","verbs":["create","delete","get","patch"]},`+
			`{"name":"nodes","namespaced":false,"kind":"Node","verbs":["get"]},`+
			`{"name":"nodes/proxy","namespaced":false,"kind":"NodeProxyOptions","verbs":["create","delete","get","patch"]}]}`)
	case path == "/api/v1/namespaces/default/secrets/db":
		switch req.Method {
		case http.MethodGet:
			return reply(http.StatusOK, liveSecret)
		case http.MethodPatch:
			return reply(http.StatusOK, strings.Replace(liveSecret, livePassword, newPassword, 1))
		case http.MethodDelete:
			if dryRun {
				return reply(http.StatusOK, liveSecret)
			}
			return reply(http.StatusOK, `{"kind":"Status","status":"Success"}`)
		}
	}
	return reply(http.StatusOK, `{"kind":"Status","status":"Success","message":"the app answered"}`)
}

func (f *clusterKube) callsTo(fragment string) []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []string
	for _, c := range f.calls {
		if strings.Contains(c, fragment) {
			out = append(out, c)
		}
	}
	return out
}

func (f *clusterKube) reset() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := f.calls
	f.calls = nil
	return out
}

// callsBeyondReads drops whoami and the reads every preview makes: the
// proposal, the SREConfig, discovery and OpenAPI schemas.
func callsBeyondReads(calls []string) []string {
	var out []string
	for _, c := range calls {
		switch {
		case c == "POST /apis/authentication.k8s.io/v1/selfsubjectreviews",
			c == "GET "+proposalPath("prop"),
			c == "GET /apis/kaddie.org/v1alpha1/sreconfigs/"+v1alpha1.SREConfigName,
			strings.HasPrefix(c, "GET /api/v1?"),
			strings.HasPrefix(c, "GET /openapi/v3"):
		default:
			out = append(out, c)
		}
	}
	return out
}

func clusterWith(t *testing.T, request string) (*clusterKube, http.Handler) {
	t.Helper()
	p := named("prop", request)
	p.UID, p.ResourceVersion, p.CreationTimestamp = "uid-1", "11", metav1.Now()
	f := &clusterKube{p: p}
	e := New(Deps{Metrics: server.NewMetrics("test"), KubeAPIServer: "https://kube.invalid", Transport: f})
	mux := http.NewServeMux()
	e.Routes(mux)
	return f, mux
}

func post(t *testing.T, h http.Handler, path string, body any) (int, []byte) {
	t.Helper()
	b, _ := json.Marshal(body)
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewReader(b))
	req.Header.Set("Authorization", "Bearer viewer-token")
	rr := httptest.NewRecorder()
	h.ServeHTTP(rr, req)
	return rr.Code, rr.Body.Bytes()
}

func TestUIExec_PreviewOfASecretRequestReadsNoSecretAndShowsNoValue(t *testing.T) {
	for _, c := range []struct {
		name, request string
		verb          string
		paths         []string
	}{
		{
			name: "patch", verb: http.MethodPatch, paths: []string{"data.password"},
			request: `{"verb":"patch","apiVersion":"v1","resource":"secrets","namespace":"default","name":"db",` +
				`"patchType":"application/merge-patch+json","body":"{\"data\":{\"password\":\"` + newPassword + `\"}}"}`,
		},
		{
			name: "delete", verb: http.MethodDelete,
			request: `{"verb":"delete","apiVersion":"v1","resource":"secrets","namespace":"default","name":"db"}`,
		},
	} {
		t.Run(c.name, func(t *testing.T) {
			f, h := clusterWith(t, c.request)

			code, body := post(t, h, "/api/proposals/prop/preview", nil)
			if code != http.StatusOK {
				t.Fatalf("preview: status %d: %s", code, body)
			}
			for _, v := range []string{livePassword, liveToken, newPassword} {
				if bytes.Contains(body, []byte(v)) {
					t.Errorf("the preview holds the Secret value %s: %s", v, body)
				}
			}
			if gets := f.callsTo("GET /api/v1/namespaces/default/secrets/"); len(gets) > 0 {
				t.Errorf("the preview read the Secret: %v", gets)
			}
			if dry := f.callsTo(c.verb + " /api/v1/namespaces/default/secrets/db?dryRun=All"); len(dry) != 1 {
				t.Errorf("dry runs %v, want one: allowed or forbidden is still known", dry)
			}

			var pv Preview
			if err := json.Unmarshal(body, &pv); err != nil {
				t.Fatal(err)
			}
			rp := pv.Requests[0]
			if len(pv.CanAct) != 0 || !rp.DryRun.OK || !pv.HighRisk {
				t.Fatalf("canAct %v, dryRun %+v, highRisk %v: want an actionable, high-risk preview", pv.CanAct, rp.DryRun, pv.HighRisk)
			}
			if !strings.Contains(rp.ValuesWithheld, "kaddie-ui never reads Secrets") {
				t.Errorf("valuesWithheld = %q, want it to say why there are no values", rp.ValuesWithheld)
			}
			var paths []string
			for _, fc := range rp.Diff {
				paths = append(paths, fc.Path)
			}
			if strings.Join(paths, ",") != strings.Join(c.paths, ",") {
				t.Errorf("diff paths %v, want %v", paths, c.paths)
			}

			f.reset()
			code, body = post(t, h, "/api/proposals/prop/execute",
				ExecuteRequest{UID: pv.UID, ResourceVersion: pv.ResourceVersion, PreviewHash: pv.PreviewHash, ConfirmHighRisk: true})
			var res ExecuteResponse
			if code != http.StatusOK || json.Unmarshal(body, &res) != nil || res.Result != ResultExecuted || res.Phase != "Executed" {
				t.Fatalf("execute: status %d: %s", code, body)
			}
			if gets := f.callsTo("GET /api/v1/namespaces/default/secrets/"); len(gets) > 0 {
				t.Errorf("execute read the Secret: %v", gets)
			}
			if writes := f.callsTo(c.verb + " /api/v1/namespaces/default/secrets/db"); len(writes) != 2 {
				t.Errorf("writes %v, want the dry run again and the stored request", writes)
			}
		})
	}
}

func TestUIExec_ConnectSubresourcesAreRefusedBeforeAnyCallAboutThem(t *testing.T) {
	for _, c := range []struct{ sub, request string }{
		{"proxy", `{"verb":"patch","apiVersion":"v1","resource":"services","subresource":"proxy","namespace":"default","name":"web",` +
			`"patchType":"application/merge-patch+json","body":"{}"}`},
		{"proxy", `{"verb":"delete","apiVersion":"v1","resource":"nodes","subresource":"proxy","name":"node-1"}`},
		{"proxy", `{"verb":"create","apiVersion":"v1","resource":"pods","subresource":"proxy","namespace":"default","name":"app","body":"{}"}`},
		{"exec", `{"verb":"create","apiVersion":"v1","resource":"pods","subresource":"exec","namespace":"default","name":"app","body":"{}"}`},
		{"attach", `{"verb":"create","apiVersion":"v1","resource":"pods","subresource":"attach","namespace":"default","name":"app","body":"{}"}`},
		{"portforward", `{"verb":"create","apiVersion":"v1","resource":"pods","subresource":"portforward","namespace":"default","name":"app","body":"{}"}`},
	} {
		t.Run(c.request, func(t *testing.T) {
			f, h := clusterWith(t, c.request)
			want := "Request 0 can't be executed: kaddie-ui never sends " + c.sub + " requests."

			code, body := post(t, h, "/api/proposals/prop/preview", nil)
			var pv Preview
			if code != http.StatusOK || json.Unmarshal(body, &pv) != nil {
				t.Fatalf("preview: status %d: %s", code, body)
			}
			if len(pv.CanAct) != 1 || pv.CanAct[0].Reason != ReasonUnresolvable || pv.CanAct[0].Explanation != want {
				t.Errorf("canAct = %+v, want one Unresolvable refusal %q", pv.CanAct, want)
			}
			if calls := callsBeyondReads(f.reset()); len(calls) > 0 {
				t.Errorf("preview sent %v, want only reads of the proposal, SREConfig and schemas", calls)
			}

			code, body = post(t, h, "/api/proposals/prop/execute",
				ExecuteRequest{UID: pv.UID, ResourceVersion: pv.ResourceVersion, PreviewHash: pv.PreviewHash})
			var res ExecuteResponse
			if code != http.StatusOK || json.Unmarshal(body, &res) != nil || res.Result != ResultRefused {
				t.Fatalf("execute: status %d: %s", code, body)
			}
			if len(res.Refusals) != 1 || res.Refusals[0].Explanation != want {
				t.Errorf("refusals = %+v, want %q", res.Refusals, want)
			}
			if calls := callsBeyondReads(f.reset()); len(calls) > 0 {
				t.Errorf("execute sent %v, want only reads of the proposal, SREConfig and schemas", calls)
			}
		})
	}
}
