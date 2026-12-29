package exec

import (
	"encoding/json"
	"io"
	"net/http"
	"slices"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

// managedKube serves pages by path to every read and answers a dry run or a
// write of one of them with the page itself.
type managedKube struct {
	mu    sync.Mutex
	pages map[string]string
	calls []string
	// onWrite runs on a request that isn't a dry run, with mu held.
	onWrite      func(pages map[string]string)
	forbidWrites bool
}

func (f *managedKube) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := req.URL.Path
	f.calls = append(f.calls, req.Method+" "+path)
	status, body := http.StatusNotFound, `{"kind":"Status","status":"Failure","code":404,"message":"not found"}`
	switch page, ok := f.pages[path]; {
	case path == "/apis/authentication.k8s.io/v1/selfsubjectreviews":
		status, body = http.StatusCreated, `{"status":{"userInfo":{"username":"alice"}}}`
	case strings.HasSuffix(path, "/status") && req.Method != http.MethodGet:
		b, _ := io.ReadAll(req.Body)
		status, body = http.StatusOK, string(b)
	case ok && req.Method != http.MethodGet && f.forbidWrites:
		status, body = http.StatusForbidden, `{"kind":"Status","status":"Failure","code":403,"reason":"Forbidden","message":"no"}`
	case ok:
		status, body = http.StatusOK, page
		if req.Method != http.MethodGet && req.URL.Query().Get("dryRun") == "" && f.onWrite != nil {
			f.onWrite(f.pages)
		}
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: req}, nil
}

const (
	deploymentPath = "/apis/apps/v1/namespaces/prod/deployments/api"
	argoMark       = `"annotations":{"argocd.argoproj.io/tracking-id":"shop:apps/Deployment:prod/api"},`
	patchDeploy    = `{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","namespace":"prod","name":"api","patchType":"application/merge-patch+json","body":"{\"metadata\":{\"labels\":{\"a\":\"b\"}}}"}`
	scaleDeploy    = `{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","subresource":"scale","namespace":"prod","name":"api","patchType":"application/merge-patch+json","body":"{\"spec\":{\"replicas\":2}}"}`
	deletePod      = `{"verb":"delete","apiVersion":"v1","resource":"pods","namespace":"prod","name":"api-1-x"}`
	patchConfigMap = `{"verb":"patch","apiVersion":"v1","resource":"configmaps","namespace":"prod","name":"cm","patchType":"application/merge-patch+json","body":"{\"data\":{\"a\":\"b\"}}"}`
)

func deploymentPage(mark string) string {
	return `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{` + mark + `"name":"api","namespace":"prod","uid":"d1"}}`
}

func ownedPage(apiVersion, kind, name, uid, ownerKind, ownerName, ownerUID string) string {
	return `{"apiVersion":"` + apiVersion + `","kind":"` + kind + `","metadata":{"name":"` + name + `","namespace":"prod","uid":"` + uid +
		`","ownerReferences":[{"apiVersion":"apps/v1","kind":"` + ownerKind + `","name":"` + ownerName + `","uid":"` + ownerUID + `","controller":true}]}}`
}

func managedCluster(t *testing.T, mark string, requests ...string) (*managedKube, http.Handler) {
	t.Helper()
	p := named("prop", "")
	for _, r := range requests {
		p.Spec.API.Requests = append(p.Spec.API.Requests, named("", r).Spec.API.Requests...)
	}
	p.UID, p.ResourceVersion, p.CreationTimestamp = "uid-1", "11", metav1.Now()
	stored, err := json.Marshal(p)
	if err != nil {
		t.Fatal(err)
	}
	f := &managedKube{pages: map[string]string{
		proposalPath("prop"): string(stored),
		"/apis/kaddie.org/v1alpha1/sreconfigs/" + v1alpha1.SREConfigName: `{"spec":{"mode":"Enabled"}}`,
		"/api/v1": `{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"pods","kind":"Pod","namespaced":true},` +
			`{"name":"configmaps","kind":"ConfigMap","namespaced":true},{"name":"secrets","kind":"Secret","namespaced":true}]}`,
		"/apis/apps/v1": `{"kind":"APIResourceList","groupVersion":"apps/v1","resources":[{"name":"deployments","kind":"Deployment","namespaced":true},` +
			`{"name":"deployments/scale","kind":"Scale","namespaced":true},{"name":"replicasets","kind":"ReplicaSet","namespaced":true}]}`,
		deploymentPath:            deploymentPage(mark),
		deploymentPath + "/scale": `{"apiVersion":"autoscaling/v1","kind":"Scale","metadata":{"name":"api","namespace":"prod"},"spec":{"replicas":1}}`,
		"/apis/apps/v1/namespaces/prod/replicasets/api-1": ownedPage("apps/v1", "ReplicaSet", "api-1", "r1", "Deployment", "api", "d1"),
		"/api/v1/namespaces/prod/pods/api-1-x":            ownedPage("v1", "Pod", "api-1-x", "p1", "ReplicaSet", "api-1", "r1"),
		"/api/v1/namespaces/prod/configmaps/cm":           `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"cm","namespace":"prod"}}`,
	}}
	e := New(Deps{Metrics: server.NewMetrics("test"), KubeAPIServer: "https://kube.invalid", Transport: f})
	mux := http.NewServeMux()
	e.Routes(mux)
	return f, mux
}

func previewed(t *testing.T, h http.Handler) Preview {
	t.Helper()
	code, body := post(t, h, "/api/proposals/prop/preview", nil)
	var pv Preview
	if err := json.Unmarshal(body, &pv); err != nil || code != http.StatusOK {
		t.Fatalf("preview: %d %s", code, body)
	}
	return pv
}

func executed(t *testing.T, h http.Handler, pv Preview) ExecuteResponse {
	t.Helper()
	code, body := post(t, h, "/api/proposals/prop/execute", ExecuteRequest{
		UID: pv.UID, ResourceVersion: pv.ResourceVersion, PreviewHash: pv.PreviewHash, ConfirmHighRisk: true})
	var out ExecuteResponse
	if err := json.Unmarshal(body, &out); err != nil || code != http.StatusOK {
		t.Fatalf("execute: %d %s", code, body)
	}
	return out
}

func managedIn(fs []Finding) []Finding {
	return slices.DeleteFunc(slices.Clone(fs), func(f Finding) bool { return f.Reason != proposal.ReconcilerManaged })
}

func TestGT14_PreviewFlagsAChangeAReconcilerWillUndo(t *testing.T) {
	for _, tt := range []struct {
		name, mark, request string
		flagged             bool
	}{
		{"the object", argoMark, patchDeploy, true},
		{"a subresource", argoMark, scaleDeploy, true},
		{"its top-level owner", argoMark, deletePod, true},
		{"unmarked", "", patchDeploy, false},
		{"unmarked owner", "", deletePod, false},
		{"only the instance label", `"labels":{"app.kubernetes.io/instance":"shop"},`, patchDeploy, false},
	} {
		t.Run(tt.name, func(t *testing.T) {
			_, h := managedCluster(t, tt.mark, tt.request)
			pv := previewed(t, h)
			got := managedIn(pv.Reasons)
			if !tt.flagged {
				if len(got) != 0 {
					t.Errorf("reasons = %+v, want none about a reconciler", got)
				}
				return
			}
			if len(got) != 1 || !pv.HighRisk || got[0].Request != 0 || !strings.Contains(got[0].Explanation, "Argo CD application `shop`") ||
				!strings.Contains(got[0].Explanation, "undo") || !slices.Equal(managedIn(pv.Requests[0].Findings), got) {
				t.Errorf("highRisk %v, reasons %+v, request findings %+v", pv.HighRisk, pv.Reasons, pv.Requests[0].Findings)
			}
		})
	}
}

func TestGT14_PreviewFlagsAManagedObjectWhoseDryRunFails(t *testing.T) {
	f, h := managedCluster(t, argoMark, patchDeploy)
	f.forbidWrites = true
	pv := previewed(t, h)
	if pv.Requests[0].DryRun.OK || len(managedIn(pv.Reasons)) != 1 {
		t.Errorf("dry run %+v, reasons %+v, want a failed dry run and the reconciler's finding", pv.Requests[0].DryRun, pv.Reasons)
	}
}

func TestGT14_AnOperatorCanExecuteAFlaggedProposal(t *testing.T) {
	_, h := managedCluster(t, argoMark, patchDeploy)
	pv := previewed(t, h)
	if got := executed(t, h, pv); got.Result != ResultExecuted || got.Phase != "Executed" {
		t.Errorf("execute = %+v", got)
	}
}

func TestGT14_ExecuteChecksTheMarksAgain(t *testing.T) {
	f, h := managedCluster(t, "", patchDeploy)
	pv := previewed(t, h)
	f.pages[deploymentPath] = deploymentPage(argoMark)
	got := executed(t, h, pv)
	if got.Result != ResultChanged || got.Preview == nil || len(managedIn(got.Preview.Reasons)) != 1 {
		t.Errorf("execute of an object marked since the preview = %+v, want Changed with the finding", got)
	}
}

func TestGT14_AMarkSetDuringTheRunStopsBeforeThatRequest(t *testing.T) {
	f, h := managedCluster(t, "", patchConfigMap, patchDeploy)
	pv := previewed(t, h)
	f.onWrite = func(pages map[string]string) { pages[deploymentPath] = deploymentPage(argoMark) }
	got := executed(t, h, pv)
	if got.Result != ResultPaused || got.StoppedBefore == nil || *got.StoppedBefore != 1 || !strings.Contains(got.StopReason, "Argo CD application `shop`") {
		t.Errorf("execute = %+v, want a stop before request 1 naming the application", got)
	}
}

func TestPreviewReadsNoSecretForTheOwnerWalk(t *testing.T) {
	f, h := managedCluster(t, "", patchDeploy)
	f.pages[deploymentPath] = strings.Replace(ownedPage("apps/v1", "Deployment", "api", "d1", "Secret", "db", "s1"),
		`"apiVersion":"apps/v1","kind":"Secret"`, `"apiVersion":"v1","kind":"Secret"`, 1)
	previewed(t, h)
	for _, c := range f.calls {
		if strings.Contains(c, "/secrets") {
			t.Errorf("the preview called %s", c)
		}
	}
}

func TestPreviewFlagsNoRepositoryProposalOnAMarkedSREConfig(t *testing.T) {
	body, _ := json.Marshal(`[{"op":"add","path":"/spec/repositories/-","value":{"name":"shop","url":"https://git.example.com/shop.git","targetBranch":"main"}}]`)
	request := `{"verb":"patch","apiVersion":"kaddie.org/v1alpha1","resource":"sreconfigs","name":"default","patchType":"application/json-patch+json","body":` + string(body) + `}`
	mode := `{"verb":"patch","apiVersion":"kaddie.org/v1alpha1","resource":"sreconfigs","name":"default","patchType":"application/merge-patch+json","body":"{\"spec\":{\"mode\":\"Enabled\"}}"}`
	for req, want := range map[string]int{request: 0, mode: 1} {
		f, h := managedCluster(t, "", req)
		f.pages["/apis/kaddie.org/v1alpha1"] = `{"kind":"APIResourceList","groupVersion":"kaddie.org/v1alpha1","resources":[{"name":"sreconfigs","kind":"SREConfig","namespaced":false}]}`
		f.pages["/apis/kaddie.org/v1alpha1/sreconfigs/default"] = `{"apiVersion":"kaddie.org/v1alpha1","kind":"SREConfig","metadata":{"name":"default",` +
			`"annotations":{"argocd.argoproj.io/tracking-id":"platform:kaddie.org/SREConfig:argocd/default"}},"spec":{"mode":"Enabled","repositories":[]}}`
		if pv := previewed(t, h); len(managedIn(pv.Reasons)) != want || !pv.Requests[0].DryRun.OK {
			t.Errorf("%s: reasons %+v, dry run %+v, want %d about a reconciler", req, pv.Reasons, pv.Requests[0].DryRun, want)
		}
	}
}
