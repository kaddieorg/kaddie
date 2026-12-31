//go:build envtest

package envtest

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const uiUsersNS = "ui-users"

type kubeCall struct {
	Method, Path, Query, UserAgent, Authorization, ContentType string
	Body                                                       []byte
	Impersonating                                              bool
}

func (c kubeCall) dryRun() bool { return strings.Contains(c.Query, "dryRun=All") }

func (c kubeCall) liveWrite() bool {
	return c.Method != http.MethodGet && !c.dryRun() && !strings.HasSuffix(c.Path, "/selfsubjectreviews") &&
		!strings.HasSuffix(c.Path, "/selfsubjectaccessreviews")
}

type recorder struct {
	base http.RoundTripper

	mu     sync.Mutex
	calls  []kubeCall
	before func(*http.Request)
}

func (r *recorder) RoundTrip(req *http.Request) (*http.Response, error) {
	var body []byte
	if req.Body != nil {
		var err error
		if body, err = io.ReadAll(req.Body); err != nil {
			return nil, err
		}
		req.Body = io.NopCloser(bytes.NewReader(body))
	}
	imp := false
	for k := range req.Header {
		if strings.HasPrefix(strings.ToLower(k), "impersonate-") {
			imp = true
		}
	}
	r.mu.Lock()
	r.calls = append(r.calls, kubeCall{
		Method: req.Method, Path: req.URL.Path, Query: req.URL.RawQuery, UserAgent: req.Header.Get("User-Agent"),
		Authorization: req.Header.Get("Authorization"), ContentType: req.Header.Get("Content-Type"), Body: body, Impersonating: imp,
	})
	hook := r.before
	r.mu.Unlock()
	if hook != nil {
		hook(req)
	}
	return r.base.RoundTrip(req)
}

func (r *recorder) mark() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return len(r.calls)
}

func (r *recorder) since(mark int) []kubeCall {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]kubeCall(nil), r.calls[mark:]...)
}

func (r *recorder) setBefore(f func(*http.Request)) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.before = f
}

type uiRig struct {
	srv     *httptest.Server
	rec     *recorder
	metrics *server.Metrics
	logs    *syncBuffer
	ns      string
}

func newUIRig(t *testing.T, tag string, tweak func(*uiexec.Deps)) *uiRig {
	t.Helper()
	setMode(t, v1.ModeEnabled)
	ensureNamespace(t, uiUsersNS)
	base, err := rest.TransportFor(&rest.Config{Host: cfg.Host, TLSClientConfig: rest.TLSClientConfig{CAData: cfg.CAData}})
	if err != nil {
		t.Fatal(err)
	}
	rec := &recorder{base: base}
	logs := &syncBuffer{}
	deps := uiexec.Deps{
		Log: slog.New(slog.NewJSONHandler(logs, nil)), Metrics: server.NewMetrics("test"),
		KubeAPIServer: cfg.Host, Transport: rec, MaxConcurrentPreviews: 8,
	}
	if tweak != nil {
		tweak(&deps)
	}
	mux := http.NewServeMux()
	uiexec.New(deps).Routes(mux)
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	ns := "uix-" + tag
	ensureNamespace(t, ns)
	return &uiRig{srv: srv, rec: rec, metrics: deps.Metrics, logs: logs, ns: ns}
}

func uiOperator(t *testing.T, name string, rules ...rbacv1.PolicyRule) (token, username string) {
	t.Helper()
	ensureServiceAccount(t, uiUsersNS, name)
	role := "ui-" + name
	upsert(t, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: role}, Rules: rules}, nil)
	upsert(t, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: role},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: name, Namespace: uiUsersNS}},
	}, nil)
	t.Cleanup(func() {
		_ = k8s.Delete(ctx, &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: role}})
		_ = k8s.Delete(ctx, &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: role}})
	})
	return saToken(t, authnClientset(t), uiUsersNS, name), "system:serviceaccount:" + uiUsersNS + ":" + name
}

func operatorRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		rule("kaddie.org", []string{"get", "list"}, "sreproposals"),
		rule("kaddie.org", []string{"update"}, "sreproposals/status"),
		rule("kaddie.org", []string{"get"}, "sreconfigs"),
		rule("", []string{"get", "create", "patch", "delete"}, "configmaps", "namespaces"),
		rule("apps", []string{"get", "create", "patch", "delete"}, "deployments"),
	}
}

func (r *uiRig) call(t *testing.T, token, path string, body any) (int, []byte) {
	t.Helper()
	return r.callCtx(t, context.Background(), token, path, body)
}

func (r *uiRig) callCtx(t *testing.T, cctx context.Context, token, path string, body any) (int, []byte) {
	t.Helper()
	var rd io.Reader = http.NoBody
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		rd = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(cctx, http.MethodPost, r.srv.URL+path, rd)
	if err != nil {
		t.Fatal(err)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := r.srv.Client().Do(req)
	if err != nil {
		if cctx.Err() != nil {
			return 0, nil
		}
		t.Fatal(err)
	}
	defer func() { _ = resp.Body.Close() }()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, b
}

func (r *uiRig) preview(t *testing.T, token, name string) uiexec.Preview {
	t.Helper()
	status, b := r.call(t, token, "/api/proposals/"+name+"/preview", nil)
	if status != http.StatusOK {
		t.Fatalf("preview: status %d: %s", status, b)
	}
	var pv uiexec.Preview
	if err := json.Unmarshal(b, &pv); err != nil {
		t.Fatalf("preview: %v: %s", err, b)
	}
	return pv
}

func confirmed(pv uiexec.Preview, confirmHighRisk bool) uiexec.ExecuteRequest {
	return uiexec.ExecuteRequest{UID: pv.UID, ResourceVersion: pv.ResourceVersion, PreviewHash: pv.PreviewHash, ConfirmHighRisk: confirmHighRisk}
}

func (r *uiRig) execute(t *testing.T, token, name string, req uiexec.ExecuteRequest) uiexec.ExecuteResponse {
	t.Helper()
	status, b := r.call(t, token, "/api/proposals/"+name+"/execute", req)
	if status != http.StatusOK {
		t.Fatalf("execute: status %d: %s", status, b)
	}
	var resp uiexec.ExecuteResponse
	if err := json.Unmarshal(b, &resp); err != nil {
		t.Fatalf("execute: %v: %s", err, b)
	}
	return resp
}

func (r *uiRig) dismiss(t *testing.T, token, name, uid string) (int, uiexec.DismissResponse) {
	t.Helper()
	status, b := r.call(t, token, "/api/proposals/"+name+"/dismiss", uiexec.DismissRequest{UID: uid})
	var resp uiexec.DismissResponse
	if status == http.StatusOK {
		if err := json.Unmarshal(b, &resp); err != nil {
			t.Fatalf("dismiss: %v: %s", err, b)
		}
	}
	return status, resp
}

func (r *uiRig) counter(t *testing.T, name string, labels ...string) float64 {
	t.Helper()
	mfs, err := r.metrics.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, mf := range mfs {
		if mf.GetName() != name {
			continue
		}
	next:
		for _, m := range mf.GetMetric() {
			got := map[string]string{}
			for _, l := range m.GetLabel() {
				got[l.GetName()] = l.GetValue()
			}
			for i := 0; i+1 < len(labels); i += 2 {
				if got[labels[i]] != labels[i+1] {
					continue next
				}
			}
			return m.GetCounter().GetValue()
		}
	}
	return 0
}

func cmBody(ns, name, data string) string {
	return `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"` + name + `","namespace":"` + ns + `"},"data":{"k":"` + data + `"}}`
}

func cmCreate(ns, name, data string) v1.APIRequest {
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Body: cmBody(ns, name, data)}}
}

func cmPatch(ns, name, data string) v1.APIRequest {
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Name: name,
		PatchType: v1.PatchTypeMergePatch, Body: `{"data":{"k":"` + data + `"}}`}}
}

func cmDelete(ns, name string) v1.APIRequest {
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "delete", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Name: name}}
}

func mustCreateCM(t *testing.T, ns, name, data string) {
	t.Helper()
	cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: ns, Name: name}, Data: map[string]string{"k": data}}
	if err := k8s.Create(ctx, cm); err != nil {
		t.Fatal(err)
	}
}

func getCM(t *testing.T, ns, name string) (*corev1.ConfigMap, bool) {
	t.Helper()
	cm := &corev1.ConfigMap{}
	err := k8s.Get(ctx, client.ObjectKey{Namespace: ns, Name: name}, cm)
	if apierrors.IsNotFound(err) {
		return nil, false
	}
	if err != nil {
		t.Fatal(err)
	}
	return cm, true
}

func createProposal(t *testing.T, reqs ...v1.APIRequest) *v1.SREProposal {
	t.Helper()
	p := apiProposal(reqs...)
	if err := k8s.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = k8s.Delete(ctx, &v1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: systemNamespace}})
	})
	return p
}

func getProposal(t *testing.T, name string) *v1.SREProposal {
	t.Helper()
	p := &v1.SREProposal{}
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: name}, p); err != nil {
		t.Fatal(err)
	}
	return p
}

func (c kubeCall) String() string {
	return c.Method + " " + c.Path + " " + c.Query + " [" + c.UserAgent + "] " + c.ContentType
}

func (c kubeCall) statusWrite() bool {
	return c.Method == http.MethodPut && strings.HasSuffix(c.Path, "/status")
}
