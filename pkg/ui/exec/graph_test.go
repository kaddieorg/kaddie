package exec

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"
)

// graphKube serves discovery and a few objects by exact request path; a path
// in deny answers 403 and any path it does not know answers 404.
type graphKube struct {
	mu    sync.Mutex
	calls []string
	auths []string
	pages map[string]string
	deny  map[string]bool
}

func (f *graphKube) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	f.calls = append(f.calls, req.Method+" "+req.URL.RequestURI())
	f.auths = append(f.auths, req.Header.Get("Authorization"))
	f.mu.Unlock()
	status, body := http.StatusNotFound, `{"kind":"Status","code":404}`
	if f.deny[req.URL.Path] {
		status, body = http.StatusForbidden, `{"kind":"Status","code":403}`
	} else if b, ok := f.pages[req.URL.Path]; ok {
		status, body = http.StatusOK, b
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{"Content-Type": {"application/json"}}, Request: req}, nil
}

const (
	appsDisco = `{"kind":"APIResourceList","groupVersion":"apps/v1","resources":[{"name":"deployments","kind":"Deployment","namespaced":true},{"name":"replicasets","kind":"ReplicaSet","namespaced":true}]}`
	coreDisco = `{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"pods","kind":"Pod","namespaced":true},{"name":"nodes","kind":"Node","namespaced":false},{"name":"services","kind":"Service","namespaced":true}]}`
	empty     = `{"items":[]}`
)

func graphWorld() *graphKube {
	return &graphKube{deny: map[string]bool{}, pages: map[string]string{
		"/apis/apps/v1": appsDisco,
		"/api/v1":       coreDisco,
		"/apis/apps/v1/namespaces/prod/deployments/api":                 `{"kind":"Deployment","metadata":{"name":"api","namespace":"prod","uid":"d1"},"spec":{"selector":{"matchLabels":{"app":"api"}},"template":{"metadata":{"labels":{"app":"api"}}}}}`,
		"/apis/apps/v1/namespaces/prod/replicasets":                     `{"items":[{"kind":"ReplicaSet","metadata":{"name":"api-1","uid":"r1","ownerReferences":[{"apiVersion":"apps/v1","kind":"Deployment","name":"api","uid":"d1","controller":true}]}}]}`,
		"/api/v1/namespaces/prod/services":                              `{"items":[{"metadata":{"name":"api"},"spec":{"selector":{"app":"api"}}}]}`,
		"/apis/policy/v1/namespaces/prod/poddisruptionbudgets":          empty,
		"/apis/autoscaling/v2/namespaces/prod/horizontalpodautoscalers": empty,
		"/api/v1/nodes/n1": `{"kind":"Node","metadata":{"name":"n1","uid":"n"}}`,
	}}
}

func getGraph(t *testing.T, f *graphKube, path string) (int, map[string]any) {
	t.Helper()
	e := New(Deps{KubeAPIServer: "https://kube.invalid", Transport: f})
	mux := http.NewServeMux()
	e.Routes(mux)
	rr := serve(mux, path, "viewer-token")
	var out map[string]any
	_ = json.Unmarshal(rr.Body.Bytes(), &out)
	return rr.Code, out
}

func TestUIGraph_BuildsAsTheViewer(t *testing.T) {
	f := graphWorld()
	code, out := getGraph(t, f, "/api/resources/apps/v1/deployments/prod/api/graph")
	if code != 200 {
		t.Fatalf("%d %v", code, out)
	}
	ctl := out["controlled"].([]any)
	if len(ctl) != 1 || ctl[0].(map[string]any)["name"] != "api-1" || ctl[0].(map[string]any)["state"] != "ok" {
		t.Errorf("controlled = %v", ctl)
	}
	if svc := out["services"].([]any); len(svc) != 1 {
		t.Errorf("services = %v", svc)
	}
	root := out["root"].(map[string]any)
	if root["kind"] != "Deployment" || root["resource"] != "deployments" || root["namespace"] != "prod" || root["state"] != "ok" {
		t.Errorf("root = %v", root)
	}
	for _, a := range f.auths {
		if a != "Bearer viewer-token" {
			t.Errorf("a call carried %q", a)
		}
	}
	for _, c := range f.calls {
		if strings.Contains(c, "/pods") && !strings.Contains(c, "/namespaces/") {
			t.Errorf("listed cluster-wide: %s", c)
		}
	}
}

func TestUIGraph_DegradesInsteadOfFailing(t *testing.T) {
	f := graphWorld()
	f.deny["/api/v1/namespaces/prod/services"] = true
	code, out := getGraph(t, f, "/api/resources/apps/v1/deployments/prod/api/graph")
	gaps := out["gaps"].([]any)
	if code != 200 || len(gaps) != 1 || gaps[0].(map[string]any)["what"] != "services" {
		t.Errorf("%d %v", code, out)
	}

	f = graphWorld()
	f.deny["/apis/apps/v1/namespaces/prod/deployments/api"] = true
	code, out = getGraph(t, f, "/api/resources/apps/v1/deployments/prod/api/graph")
	if code != 200 || out["root"].(map[string]any)["state"] != "no-access" {
		t.Errorf("%d %v", code, out)
	}

	code, out = getGraph(t, graphWorld(), "/api/resources/apps/v1/deployments/prod/missing/graph")
	if code != 200 || out["root"].(map[string]any)["state"] != "not-found" {
		t.Errorf("%d %v", code, out)
	}
}

func TestUIGraph_NeverReadsASecretThroughTheOwnerChain(t *testing.T) {
	f := graphWorld()
	f.pages["/api/v1"] = `{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"pods","kind":"Pod","namespaced":true},{"name":"secrets","kind":"Secret","namespaced":true}]}`
	f.pages["/api/v1/namespaces/prod/pods/p"] = `{"kind":"Pod","metadata":{"name":"p","namespace":"prod","uid":"p1","ownerReferences":[{"apiVersion":"v1","kind":"Secret","name":"tls","uid":"s1","controller":true}]}}`
	f.pages["/api/v1/namespaces/prod/secrets/tls"] = `{"kind":"Secret","metadata":{"name":"tls"},"data":{"k":"c2VjcmV0"}}`
	code, out := getGraph(t, f, "/api/resources/core/v1/pods/prod/p/graph")
	owners, _ := out["owners"].([]any)
	if code != 200 || len(owners) != 1 || owners[0].(map[string]any)["state"] != "no-access" {
		t.Errorf("%d %v", code, out)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "/secrets") {
			t.Errorf("read a secret: %s", c)
		}
	}
}

func TestUIGraph_WaitsForAPreviewSlot(t *testing.T) {
	f := graphWorld()
	e := New(Deps{KubeAPIServer: "https://kube.invalid", Transport: f, MaxConcurrentPreviews: 1})
	mux := http.NewServeMux()
	e.Routes(mux)
	if err := e.slots.acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	req := httptest.NewRequest(http.MethodGet, "/api/resources/apps/v1/deployments/prod/api/graph", nil).WithContext(ctx)
	req.Header.Set("Authorization", "Bearer viewer-token")
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, req)
	if rr.Code == 200 {
		t.Errorf("the graph was built while every slot was taken: %s", rr.Body)
	}
	for _, c := range f.calls {
		if strings.Contains(c, "/deployments/api") {
			t.Errorf("read the object without a slot: %s", c)
		}
	}
	e.slots.release()
	if rr := serve(mux, "/api/resources/apps/v1/deployments/prod/api/graph", "viewer-token"); rr.Code != 200 {
		t.Errorf("%d after the slot was freed", rr.Code)
	}
}

func TestUIGraph_ClusterScopedAndCoreTokens(t *testing.T) {
	code, out := getGraph(t, graphWorld(), "/api/resources/core/v1/nodes/_/n1/graph")
	if code != 200 || out["root"].(map[string]any)["kind"] != "Node" {
		t.Errorf("%d %v", code, out)
	}
}

func TestUIGraph_Refusals(t *testing.T) {
	cases := []struct {
		name, path string
		status     int
		code       string
	}{
		{"unknown resource", "/api/resources/apps/v1/widgets/prod/x/graph", 404, "NotFound"},
		{"unserved group", "/api/resources/nope.io/v1/things/prod/x/graph", 404, "NotFound"},
		{"namespaced without namespace", "/api/resources/core/v1/pods/_/x/graph", 400, "BadRequest"},
		{"cluster scoped with namespace", "/api/resources/core/v1/nodes/prod/x/graph", 400, "BadRequest"},
		{"secrets", "/api/resources/core/v1/secrets/prod/x/graph", 403, "NotAllowed"},
		{"bad version", "/api/resources/apps/V1/deployments/prod/x/graph", 400, "BadRequest"},
		{"bad name", "/api/resources/apps/v1/deployments/prod/..%2Fx/graph", 400, "BadRequest"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			code, out := getGraph(t, graphWorld(), c.path)
			env, _ := out["error"].(map[string]any)
			if code != c.status || env["code"] != c.code {
				t.Errorf("%d %v", code, out)
			}
		})
	}
	t.Run("no token", func(t *testing.T) {
		e := New(Deps{KubeAPIServer: "https://kube.invalid", Transport: graphWorld()})
		mux := http.NewServeMux()
		e.Routes(mux)
		if rr := serve(mux, "/api/resources/apps/v1/deployments/prod/x/graph", ""); rr.Code != 401 {
			t.Errorf("%d", rr.Code)
		}
	})
}
