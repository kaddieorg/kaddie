package exec

import (
	"encoding/json"
	"io"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/conformance"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const treeA, treeB = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

// reviewKube is a cluster that holds one Git proposal and the live objects.
type reviewKube struct {
	mu        sync.Mutex
	p         *v1alpha1.SREProposal
	mode      v1alpha1.Mode
	mayDecide bool
	live      map[string]string
	forbidden map[string]bool
	calls     []string
	// beforeWrite runs once, before the first status write is judged.
	beforeWrite func()
}

func (f *reviewKube) RoundTrip(req *http.Request) (*http.Response, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	path := req.URL.Path
	f.calls = append(f.calls, req.Method+" "+req.URL.RequestURI())
	status, body := http.StatusNotFound, `{"kind":"Status","code":404}`
	encoded := func(v any) string { b, _ := json.Marshal(v); return string(b) }
	switch object, exists := f.live[path]; {
	case f.forbidden[path]:
		status, body = http.StatusForbidden, `{"kind":"Status","code":403}`
	case path == proposalPath(f.p.Name) && req.Method == http.MethodGet:
		status, body = http.StatusOK, encoded(f.p)
	case path == proposalPath(f.p.Name)+"/status" && req.Method == http.MethodPut:
		if f.beforeWrite != nil {
			f.beforeWrite()
			f.beforeWrite = nil
		}
		var sent v1alpha1.SREProposal
		_ = json.NewDecoder(req.Body).Decode(&sent)
		if sent.ResourceVersion != f.p.ResourceVersion {
			status, body = http.StatusConflict, `{"kind":"Status","code":409,"reason":"Conflict"}`
			break
		}
		f.write(func(s *v1alpha1.SREProposalStatus) { *s = sent.Status })
		status, body = http.StatusOK, encoded(f.p)
	case path == configPath:
		status, body = http.StatusOK, encoded(v1alpha1.SREConfig{Spec: v1alpha1.SREConfigSpec{Mode: f.mode, Repositories: []v1alpha1.Repository{{Name: "infra"}}}})
	case strings.HasSuffix(path, "/selfsubjectreviews"):
		status, body = http.StatusCreated, `{"status":{"userInfo":{"username":"alice"}}}`
	case strings.HasSuffix(path, "/selfsubjectaccessreviews"):
		sent, _ := io.ReadAll(req.Body)
		allowed := f.mayDecide && strings.Contains(string(sent), `"verb":"update","group":"kaddie.org","resource":"sreproposals","subresource":"status"`)
		status, body = http.StatusCreated, `{"status":{"allowed":`+strconv.FormatBool(allowed)+`}}`
	case path == "/api/v1":
		status, body = http.StatusOK, `{"kind":"APIResourceList","groupVersion":"v1","resources":[{"name":"configmaps","kind":"ConfigMap","namespaced":true},`+
			`{"name":"secrets","kind":"Secret","namespaced":true},{"name":"pods","kind":"Pod","namespaced":true}]}`
	case path == "/apis/apps/v1":
		status, body = http.StatusOK, `{"kind":"APIResourceList","groupVersion":"apps/v1","resources":[{"name":"deployments","kind":"Deployment","namespaced":true}]}`
	case path == "/apis/stable.example.com/v1":
		status, body = http.StatusOK, `{"kind":"APIResourceList","groupVersion":"stable.example.com/v1","resources":[{"name":"crontabs","kind":"CronTab","namespaced":true}]}`
	case exists:
		status, body = http.StatusOK, object
	}
	return &http.Response{StatusCode: status, Body: io.NopCloser(strings.NewReader(body)), Header: http.Header{}, Request: req}, nil
}

// write changes the stored status as another client would, with mu held.
func (f *reviewKube) write(change func(*v1alpha1.SREProposalStatus)) {
	change(&f.p.Status)
	n, _ := strconv.Atoi(f.p.ResourceVersion)
	f.p.ResourceVersion = strconv.Itoa(n + 1)
}

// objectCalls are the calls that are neither about the proposal and the viewer
// nor discovery.
func (f *reviewKube) objectCalls() []string {
	return slices.DeleteFunc(slices.Clone(f.calls), func(c string) bool {
		return strings.Contains(c, "kaddie.org") || strings.Contains(c, "/selfsubject") || strings.HasPrefix(c, "GET /openapi") ||
			strings.HasPrefix(c, "GET /api/v1?") || strings.HasPrefix(c, "GET /apis/apps/v1?") || c == "GET /api/v1" || c == "GET /apis/apps/v1"
	})
}

func rendered(phase v1alpha1.RenderPhase, tree string, requests ...v1alpha1.RequestFields) *v1alpha1.RenderStatus {
	out := &v1alpha1.RenderStatus{Phase: phase, HeadTreeSHA: tree}
	for _, r := range requests {
		out.Requests = append(out.Requests, v1alpha1.RenderedRequest{RequestFields: r})
	}
	return out
}

// reviewing serves kaddie-ui on a proposal whose edit declares no object.
func reviewing(render *v1alpha1.RenderStatus) (*reviewKube, *server.Metrics, http.Handler) {
	p := gitNamed("prop", fileCreate("values.yaml", "a: 1\n"))
	p.UID, p.ResourceVersion, p.CreationTimestamp = "uid-1", "11", metav1.Now()
	p.Status.Render = render
	f := &reviewKube{p: p, mode: v1alpha1.ModeEnabled, mayDecide: true, live: map[string]string{}, forbidden: map[string]bool{}}
	m := server.NewMetrics("test")
	e := New(Deps{Metrics: m, KubeAPIServer: "https://kube.invalid", Transport: f, ProposalExpirySeconds: 3600})
	e.schemasFor = func(discovery.DiscoveryInterface) schema.Provider { return schema.Vendored() }
	mux := http.NewServeMux()
	e.Routes(mux)
	return f, m, mux
}

func answered[T any](t *testing.T, h http.Handler, route string, body any) T {
	t.Helper()
	code, b := post(t, h, "/api/proposals/prop/"+route, body)
	var out T
	if err := json.Unmarshal(b, &out); err != nil || code != http.StatusOK {
		t.Fatalf("%s: %d %s", route, code, b)
	}
	return out
}

func approvalOf(pv Preview) ApproveRequest {
	return ApproveRequest{UID: pv.UID, PreviewHash: pv.PreviewHash, HeadTreeSHA: pv.Git.Render.HeadTreeSHA}
}

func confirmingAll(req ApproveRequest) ApproveRequest {
	req.ConfirmHighRisk, req.ConfirmUnrenderable, req.ConfirmLiveDiffers = true, true, true
	return req
}

func reasons(rs []Refusal) []string {
	out := []string{}
	for _, r := range rs {
		out = append(out, r.Reason)
	}
	return out
}

func mergePatch(resource, name, body string) v1alpha1.RequestFields {
	apiVersion := "v1"
	if resource == "deployments" {
		apiVersion = "apps/v1"
	}
	return v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbPatch, APIVersion: apiVersion, Resource: resource, Namespace: "prod", Name: name,
		PatchType: v1alpha1.PatchTypeMergePatch, Body: body}
}

var configMapPatch = mergePatch("configmaps", "cm", `{"data":{"a":"2"}}`)

const (
	configMapPath = "/api/v1/namespaces/prod/configmaps/cm"
	liveConfigMap = `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"cm","namespace":"prod"},"data":{"a":"1","b":"1"}}`
)

func TestGT32_GT39_UT29_RenderedRequestsGetTheFindingsOfAnEquivalentAPIProposal(t *testing.T) {
	vectors, err := conformance.Load("../../../test/conformance/proposal")
	if err != nil {
		t.Fatal(err)
	}
	s := &session{schemas: schema.Vendored()}
	aboutRequests := func(p *v1alpha1.SREProposal) []Finding {
		return slices.DeleteFunc(withoutEdits(s.viewOf(p, registrations{repositories: []v1alpha1.Repository{{Name: "infra"}}}).Static),
			func(f Finding) bool { return f.Request == proposal.NoRequest })
	}
	flagged, reconcilerKinds := 0, 0
	for _, v := range vectors {
		if v.Proposal.Spec.API == nil {
			continue
		}
		git := gitNamed("g", fileCreate("values.yaml", "a: 1\n"))
		git.Status.Render = rendered(v1alpha1.RenderPhaseRendered, treeA)
		for _, r := range v.Proposal.Spec.API.Requests {
			git.Status.Render.Requests = append(git.Status.Render.Requests, v1alpha1.RenderedRequest(r))
		}
		want := aboutRequests(v.Proposal.DeepCopy())
		if got := aboutRequests(git); !slices.Equal(got, want) {
			t.Errorf("%s: rendered %+v, as an Api proposal %+v", v.Name, got, want)
		}
		if len(want) > 0 {
			flagged++
		}
		if slices.ContainsFunc(want, func(f Finding) bool { return f.Reason == proposal.ReconcilerKind }) {
			reconcilerKinds++
		}
	}
	if flagged < 30 {
		t.Fatalf("only %d vectors have findings", flagged)
	}
	if reconcilerKinds == 0 {
		t.Fatal("no vector targets a reconciler kind")
	}
}

func TestT48_GT33_ARenderedPatchOfTheReadRoleIsHighRiskOnlyWhenItBreaksTheRule(t *testing.T) {
	const pods = `{"apiGroups":[""],"resources":["pods"],"verbs":["get","list","watch"]}`
	for name, tc := range map[string]struct {
		rule string
		want bool
	}{
		"a type the agent may read": {`{"apiGroups":["cert-manager.io"],"resources":["certificates"],"verbs":["get","list","watch"]}`, false},
		"Secrets":                   {`{"apiGroups":[""],"resources":["secrets"],"verbs":["get","list","watch"]}`, true},
		"a verb that writes":        {`{"apiGroups":["cert-manager.io"],"resources":["certificates"],"verbs":["get","delete"]}`, true},
	} {
		t.Run(name, func(t *testing.T) {
			_, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA, v1alpha1.RequestFields{
				Verb: v1alpha1.RequestVerbPatch, APIVersion: "rbac.authorization.k8s.io/v1", Resource: "clusterroles", Name: proposal.AgentReadRole,
				PatchType: v1alpha1.PatchTypeMergePatch, Body: `{"rules":[` + pods + "," + tc.rule + `]}`,
			}))
			pv := answered[Preview](t, h, "preview", nil)
			flagged := slices.ContainsFunc(pv.Git.Requests[0].Findings, func(f Finding) bool { return f.Reason == proposal.ReadRoleRule })
			if pv.HighRisk != tc.want || flagged != tc.want {
				t.Errorf("highRisk = %v, findings = %+v, want high risk by %s: %v", pv.HighRisk, pv.Git.Requests[0].Findings, proposal.ReadRoleRule, tc.want)
			}
		})
	}
}

func TestGT9_GT39_UT29_ARenderAddsFindingsAndHidesNone(t *testing.T) {
	image := mergePatch("deployments", "api", `{"spec":{"template":{"spec":{"containers":[{"name":"api","image":"api:2"}]}}}}`)
	for name, tc := range map[string]struct {
		edit    v1alpha1.GitEdit
		request v1alpha1.RequestFields
		want    []flag
	}{
		"a values edit that renders to a new image":  {fileCreate("values.yaml", "image: api:2\n"), image, nil},
		"a declared Secret beside a harmless render": {fileCreate("s.yaml", plainSecret), configMapPatch, []flag{{"Secret", 0, 0}}},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA, tc.request))
			f.p.Spec.Git.Edits = []v1alpha1.GitEdit{tc.edit}
			pv := answered[Preview](t, h, "preview", nil)
			var view ProposalView
			if err := json.Unmarshal(serve(h, "/api/proposals/prop", "t").Body.Bytes(), &view); err != nil {
				t.Fatal(err)
			}
			if !pv.HighRisk || !view.HighRisk || !reflect.DeepEqual(pv.Static, view.Static) {
				t.Errorf("highRisk %v and %v, preview %+v, proposal %+v", pv.HighRisk, view.HighRisk, pv.Static, view.Static)
			}
			edits := slices.DeleteFunc(slices.Clone(pv.Reasons), func(f StaticFinding) bool { return f.Edit == nil })
			if got := flagsOf(t, edits); !slices.Equal(got, append([]flag{}, tc.want...)) {
				t.Errorf("reasons about edits %+v, want %+v", got, tc.want)
			}
			ofRequest := slices.ContainsFunc(pv.Git.Requests[0].Findings, func(f Finding) bool {
				return f.Reason == proposal.WorkloadField && f.Request == 0 && f.Explanation != ""
			})
			if ofRequest != (tc.want == nil) {
				t.Errorf("findings of request 0: %+v", pv.Git.Requests[0].Findings)
			}
		})
	}
}

func deploymentWith(containers, volumes string) string {
	return `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"prod"},"spec":{"replicas":3,"template":{"spec":{"containers":` +
		containers + `,"volumes":` + volumes + `}}}}`
}

func TestUT29_LiveComparison(t *testing.T) {
	const deployment = "/apis/apps/v1/namespaces/prod/deployments/api"
	create := v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbCreate, APIVersion: "v1", Resource: "configmaps", Namespace: "prod", Name: "cm", Body: liveConfigMap}
	remove := v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbDelete, APIVersion: "v1", Resource: "configmaps", Namespace: "prod", Name: "cm"}
	unnamed := create
	unnamed.Name, unnamed.Body = "", `{"apiVersion":"v1","kind":"ConfigMap","metadata":{"generateName":"cm-","namespace":"prod"}}`
	unserved := create
	unserved.APIVersion, unserved.Resource = "example.com/v1", "widgets"
	pod := func(spec string) v1alpha1.RequestFields {
		return mergePatch("deployments", "api", `{"spec":{"template":{"spec":`+spec+`}}}`)
	}
	only := func(entries ...LiveOnlyEntry) LiveComparison {
		return LiveComparison{State: LiveAsExpected, LiveOnly: entries}
	}
	in := func(entries ...ListEntry) []ListEntry { return append([]ListEntry{}, entries...) }
	const containers = "spec.template.spec.containers"

	for name, tc := range map[string]struct {
		request v1alpha1.RequestFields
		live    map[string]string
		forbid  string
		want    LiveComparison
	}{
		"a create of a new object":           {create, nil, "", LiveComparison{State: LiveAsExpected}},
		"a create of an object that exists":  {create, map[string]string{configMapPath: liveConfigMap}, "", LiveComparison{State: LiveAlreadyExists}},
		"a create the server names":          {unnamed, nil, "", LiveComparison{State: LiveNotCompared, Reason: NotComparedUnnamed}},
		"a create of a kind not served yet":  {unserved, nil, "", LiveComparison{State: LiveAsExpected}},
		"a patch of an object that is gone":  {configMapPatch, nil, "", LiveComparison{State: LiveMissing}},
		"a delete of an object that is gone": {remove, nil, "", LiveComparison{State: LiveMissing}},
		"a delete":                           {remove, map[string]string{configMapPath: liveConfigMap}, "", LiveComparison{State: LiveAsExpected}},
		"a patch":                            {configMapPatch, map[string]string{configMapPath: liveConfigMap}, "", LiveComparison{State: LiveAsExpected}},
		"a patch the cluster already has": {mergePatch("configmaps", "cm", `{"data":{"a":"1","gone":null}}`), map[string]string{configMapPath: liveConfigMap}, "",
			LiveComparison{State: LiveAsExpected, NoEffect: true}},
		"an object the viewer can't read": {configMapPatch, map[string]string{configMapPath: liveConfigMap}, configMapPath,
			LiveComparison{State: LiveNotCompared, Reason: NotComparedForbidden}},
		"entries only the cluster has in lists merged by key": {
			pod(`{"containers":[{"name":"api","image":"api:2","env":[{"name":"A","value":"2"}]}],"volumes":[{"name":"data"}]}`),
			map[string]string{deployment: deploymentWith(`[{"name":"mesh","image":"mesh:1"},{"name":"api","image":"api:1","imagePullPolicy":"IfNotPresent","env":[{"name":"A","value":"1"},{"name":"B","value":"1"}],"ports":[{"containerPort":53,"protocol":"UDP"}]}]`,
				`[{"name":"data","emptyDir":{}},{"name":"certs","emptyDir":{}}]`)}, "",
			LiveComparison{State: LiveAsExpected}},
		"a list of a custom resource": {
			v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbPatch, APIVersion: "stable.example.com/v1", Resource: "crontabs", Namespace: "prod", Name: "job",
				PatchType: v1alpha1.PatchTypeMergePatch, Body: `{"spec":{"containers":[{"name":"a"}]}}`},
			map[string]string{"/apis/stable.example.com/v1/namespaces/prod/crontabs/job": `{"apiVersion":"stable.example.com/v1","kind":"CronTab","metadata":{"name":"job","namespace":"prod"},"spec":{"containers":[{"name":"a"},{"name":"b"}]}}`}, "",
			only(LiveOnlyEntry{ListEntry{"containers", "b"}, "spec.containers[1]", in()})},
		"plain values": {pod(`{"containers":[{"name":"api","args":["--b"]}]}`),
			map[string]string{deployment: deploymentWith(`[{"name":"api","args":["--a","--b"]}]`, `[]`)}, "",
			only(LiveOnlyEntry{ListEntry{"args", "--a"}, containers + "[0].args[0]", in(ListEntry{"containers", "api"})})},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA, tc.request))
			f.live, f.forbidden[tc.forbid] = tc.live, true
			pv := answered[Preview](t, h, "preview", nil)
			if tc.want.LiveOnly == nil {
				tc.want.LiveOnly = []LiveOnlyEntry{}
			}
			if got := pv.Git.Requests[0].Live; !reflect.DeepEqual(got, tc.want) {
				t.Errorf("live = %+v, want %+v", got, tc.want)
			}
			want := 0
			if tc.want.Differs() {
				want = 1
			}
			if pv.Git.LiveDiffers != want {
				t.Errorf("liveDiffers = %d, want %d", pv.Git.LiveDiffers, want)
			}
			if f.objectCalls() != nil && slices.ContainsFunc(f.objectCalls(), func(c string) bool { return !strings.HasPrefix(c, "GET ") }) {
				t.Errorf("calls %q, want reads only", f.objectCalls())
			}
		})
	}
}

func field(path, before, after string) FieldChange {
	out := FieldChange{Path: path}
	if before != "" {
		out.Before = json.RawMessage(before)
	}
	if after != "" {
		out.After = json.RawMessage(after)
	}
	return out
}

func TestUT29_DiffIsTheRequestBesideTheLiveValues(t *testing.T) {
	requests := []v1alpha1.RequestFields{
		mergePatch("configmaps", "cm", `{"data":{"a":"2","b":null,"c":"3"}}`),
		mergePatch("configmaps", "hidden", `{"data":{"a":"2"}}`),
		mergePatch("deployments", "api", `{"spec":{"template":{"spec":{"volumes":[{"name":"v"}]}}}}`),
		{Verb: v1alpha1.RequestVerbCreate, APIVersion: "v1", Resource: "configmaps", Namespace: "prod", Name: "cm", Body: `{"kind":"ConfigMap","data":{"a":"9"}}`},
		{Verb: v1alpha1.RequestVerbDelete, APIVersion: "v1", Resource: "configmaps", Namespace: "prod", Name: "cm"},
	}
	f, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA, requests...))
	f.live = map[string]string{configMapPath: liveConfigMap, "/apis/apps/v1/namespaces/prod/deployments/api": deploymentWith(`[]`, `[{"name":"old"}]`)}
	f.forbidden["/api/v1/namespaces/prod/configmaps/hidden"] = true

	want := [][]FieldChange{
		{field("data.a", `"1"`, `"2"`), field("data.b", `"1"`, ""), field("data.c", "", `"3"`)},
		{field("data.a", "", `"2"`)},
		{field("spec.template.spec.volumes[old]", `{"name":"old"}`, ""), field("spec.template.spec.volumes[v]", "", `{"name":"v"}`)},
		{field("data.a", "", `"9"`), field("kind", "", `"ConfigMap"`)},
		{},
	}
	for i, r := range answered[Preview](t, h, "preview", nil).Git.Requests {
		if r.Index != i || !reflect.DeepEqual(r.Diff, want[i]) {
			t.Errorf("request %d: %s, want %s", i, encodeValue(r.Diff), encodeValue(want[i]))
		}
	}
}

func TestUT29_DiffNamesWhatChangesInsideAList(t *testing.T) {
	const at = "spec.template.spec.containers"
	const (
		stored = `"imagePullPolicy":"IfNotPresent","terminationMessagePath":"/dev/termination-log","terminationMessagePolicy":"File"`
		mesh   = `{"name":"mesh","image":"mesh:1"}`
	)
	for name, tc := range map[string]struct {
		live, patch string
		want        []FieldChange
		noEffect    bool
		liveOnly    []string
	}{
		"one limit of one of two containers": {
			live:  `[{"name":"api","image":"api:1","resources":{"limits":{"cpu":"1","memory":"64Mi"}},` + stored + `},` + mesh + `]`,
			patch: `[{"name":"api","image":"api:1","resources":{"limits":{"cpu":"1","memory":"128Mi"}}},` + mesh + `]`,
			want:  []FieldChange{field(at+"[api].resources.limits.memory", `"64Mi"`, `"128Mi"`)},
		},
		"an added env entry": {
			live:  `[{"name":"api","env":[{"name":"A","value":"1"}]}]`,
			patch: `[{"name":"api","env":[{"name":"B","value":"2"},{"name":"A","value":"1"}]}]`,
			want:  []FieldChange{field(at+"[api].env[B].value", "", `"2"`)},
		},
		"a first entry only the cluster has": {
			live:  `[` + mesh + `,{"name":"api","image":"api:1"}]`,
			patch: `[{"name":"api","image":"api:2"}]`,
			want:  []FieldChange{field(at+"[mesh].image", `"mesh:1"`, ""), field(at+"[api].image", `"api:1"`, `"api:2"`)},
		},
		"a value only the cluster has": {
			live:  `[{"name":"api","image":"api:1","imagePullPolicy":"Always","resources":{"limits":{"memory":"64Mi"}}}]`,
			patch: `[{"name":"api","image":"api:1"}]`,
			want:  []FieldChange{field(at+"[api].imagePullPolicy", `"Always"`, ""), field(at+"[api].resources.limits.memory", `"64Mi"`, "")},
		},
		"only defaults that the API server sets again": {
			live:     `[{"name":"api","image":"api:1",` + stored + `}]`,
			patch:    `[{"name":"api","image":"api:1"}]`,
			want:     []FieldChange{},
			noEffect: true,
		},
		"entries by a merge key that is a number": {
			live:  `[{"name":"api","ports":[{"containerPort":8080,"name":"http","protocol":"TCP"}]}]`,
			patch: `[{"name":"api","ports":[{"containerPort":8080,"name":"web"}]}]`,
			want:  []FieldChange{field(at+`[api].ports["8080"].name`, `"http"`, `"web"`)},
		},
		"a list of plain values": {
			live:  `[{"name":"api","args":["--a"]}]`,
			patch: `[{"name":"api","args":["--a","--b"]}]`,
			want:  []FieldChange{field(at+"[api].args", `["--a"]`, `["--a","--b"]`)},
		},
		"another order": {
			live:  `[{"name":"a"},{"name":"b"}]`,
			patch: `[{"name":"b"},{"name":"a"}]`,
			want:  []FieldChange{field(at, `[{"name":"a"},{"name":"b"}]`, `[{"name":"b"},{"name":"a"}]`)},
		},
	} {
		t.Run(name, func(t *testing.T) {
			f, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA,
				mergePatch("deployments", "api", `{"spec":{"template":{"spec":{"containers":`+tc.patch+`}}}}`)))
			f.live["/apis/apps/v1/namespaces/prod/deployments/api"] = deploymentWith(tc.live, `[]`)
			got := answered[Preview](t, h, "preview", nil).Git.Requests[0]
			if !reflect.DeepEqual(got.Diff, tc.want) {
				t.Errorf("diff %s, want %s", encodeValue(got.Diff), encodeValue(tc.want))
			}
			var liveOnly []string
			for _, e := range got.Live.LiveOnly {
				liveOnly = append(liveOnly, e.Name)
			}
			if got.Live.NoEffect != tc.noEffect || !slices.Equal(liveOnly, tc.liveOnly) {
				t.Errorf("live = %+v, want noEffect %v and only in the cluster %q", got.Live, tc.noEffect, tc.liveOnly)
			}
		})
	}
}

// The live object, unlike the patch, may be as large as etcd allows.
func TestUT29_ADiffOfVeryManyFieldsIsThatOfTheRequest(t *testing.T) {
	entries := make([]string, 5000)
	for i := range entries {
		entries[i] = `{"name":"entry-` + strconv.Itoa(i) + `"}`
	}
	volumes := `[` + strings.Join(entries, ",") + `]`
	f, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA, mergePatch("deployments", "api", `{"spec":{"template":{"spec":{"volumes":null}}}}`)))
	f.live["/apis/apps/v1/namespaces/prod/deployments/api"] = deploymentWith(`[]`, volumes)
	got := answered[Preview](t, h, "preview", nil).Git.Requests[0]
	if want := []FieldChange{field("spec.template.spec.volumes", volumes, "")}; !reflect.DeepEqual(got.Diff, want) || got.Live.NoEffect {
		t.Errorf("%d changes, noEffect %v, want the list as one change", len(got.Diff), got.Live.NoEffect)
	}
}

// Whoever may write status.render must not make a viewer's token read anything
// but an ordinary object.
func TestGT39_AForgedRenderMakesTheViewerReadNothingElse(t *testing.T) {
	with := func(change func(*v1alpha1.RequestFields)) v1alpha1.RequestFields {
		r := mergePatch("pods", "p", `{"metadata":{"labels":{"a":"b"}}}`)
		change(&r)
		return r
	}
	f, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA,
		mergePatch("secrets", "db", `{"data":{"password":"`+newPassword+`"}}`),
		with(func(r *v1alpha1.RequestFields) { r.Subresource = "proxy" }),
		with(func(r *v1alpha1.RequestFields) { r.Name = "../secrets/db" }),
		with(func(r *v1alpha1.RequestFields) { r.Resource = "watch"; r.Namespace = ""; r.Name = "secrets" }),
		with(func(r *v1alpha1.RequestFields) { r.PatchType = v1alpha1.PatchTypeJSONPatch }),
	))
	pv := answered[Preview](t, h, "preview", nil)
	if got := f.objectCalls(); len(got) != 0 {
		t.Errorf("the preview called %q", got)
	}
	secret := pv.Git.Requests[0]
	if secret.Live.Reason != NotComparedSecret || secret.ValuesWithheld == "" || len(secret.Diff) != 1 || secret.Diff[0].Path != "data.password" || secret.Diff[0].After != nil {
		t.Errorf("the request to a Secret = %+v", secret)
	}
}

func TestGT41_UT30_ApproveRecordsTheViewerAndTheTreeTheySaw(t *testing.T) {
	f, m, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA, configMapPatch))
	f.live[configMapPath] = liveConfigMap
	pv := answered[Preview](t, h, "preview", nil)
	if len(pv.CanAct) != 0 || len(pv.Git.CanDismiss) != 0 || pv.HighRisk {
		t.Fatalf("canAct %+v, canDismiss %+v, highRisk %v", pv.CanAct, pv.Git.CanDismiss, pv.HighRisk)
	}
	started := time.Now().Add(-time.Second)
	got := answered[ApproveResponse](t, h, "approve", approvalOf(pv))
	a := f.p.Status.Approval
	if got.Result != ResultApproved || a == nil || a.Phase != v1alpha1.ApprovalPhaseReadyForPR || a.ActedBy != "alice" || a.HeadTreeSHA != treeA ||
		a.ActedAt == nil || a.ActedAt.Time.Before(started.Truncate(time.Second)) {
		t.Fatalf("approve = %+v, status.approval = %+v", got, a)
	}
	if got.Approval == nil || got.Approval.ActedBy != a.ActedBy || got.Approval.HeadTreeSHA != a.HeadTreeSHA {
		t.Errorf("the answer has %+v, status.approval is %+v", got.Approval, a)
	}
	if n := testutil.ToFloat64(m.GitApprovals.WithLabelValues("ReadyForPR", "normal")); n != 1 {
		t.Errorf("kaddie_ui_git_approvals_total{ReadyForPR,normal} = %v", n)
	}
	for route, body := range map[string]any{"approve": confirmingAll(approvalOf(pv)), "dismiss": DismissRequest{UID: pv.UID}} {
		if again := answered[ApproveResponse](t, h, route, body); again.Result != ResultRefused || !slices.Equal(reasons(again.Refusals), []string{ReasonAlreadyApproved}) {
			t.Errorf("%s after an approval = %+v", route, again)
		}
	}
	if !reflect.DeepEqual(f.p.Status.Approval, a) {
		t.Errorf("status.approval was rewritten to %+v", f.p.Status.Approval)
	}
}

func TestGT11_GT40_GT41_UT30_ApproveAndDismissRefusals(t *testing.T) {
	ready := func() *v1alpha1.RenderStatus { return rendered(v1alpha1.RenderPhaseRendered, treeA) }
	unchanged := func(*reviewKube) {}
	failed := rendered(v1alpha1.RenderPhaseFailed, treeA)
	failed.Reason = "TooLarge"
	status := func(change func(*v1alpha1.SREProposalStatus)) func(*reviewKube) {
		return func(f *reviewKube) { change(&f.p.Status) }
	}
	for name, tc := range map[string]struct {
		render           *v1alpha1.RenderStatus
		change           func(*reviewKube)
		approve, dismiss []string
	}{
		"no render yet":       {nil, unchanged, []string{ReasonNotRendered}, nil},
		"a waiting render":    {rendered(v1alpha1.RenderPhaseWaiting, treeA), unchanged, []string{ReasonNotRendered}, nil},
		"a failed render":     {failed, unchanged, []string{ReasonRenderFailed}, nil},
		"a paused system":     {ready(), func(f *reviewKube) { f.mode = v1alpha1.ModeExecutionPaused }, []string{"ExecutionPaused"}, []string{"ExecutionPaused"}},
		"a halted system":     {ready(), func(f *reviewKube) { f.mode = v1alpha1.ModeHalted }, []string{"Halted"}, []string{"Halted"}},
		"no permission":       {ready(), func(f *reviewKube) { f.mayDecide = false }, []string{ReasonNotPermitted}, []string{ReasonNotPermitted}},
		"an expired proposal": {ready(), func(f *reviewKube) { f.p.CreationTimestamp = metav1.NewTime(time.Now().Add(-2 * time.Hour)) }, []string{"Expired"}, []string{"Expired"}},
		"a dismissed proposal": {ready(), status(func(s *v1alpha1.SREProposalStatus) {
			s.Approval = &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseDismissed}
		}), []string{"NotOpen"}, []string{"NotOpen"}},
		"an open pull request": {ready(), status(func(s *v1alpha1.SREProposalStatus) { s.PR = &v1alpha1.PRStatus{State: v1alpha1.PRStateOpen} }),
			[]string{ReasonPullRequestExists}, []string{ReasonPullRequestExists}},
	} {
		t.Run(name, func(t *testing.T) {
			f, m, h := reviewing(tc.render)
			tc.change(f)
			decided := f.p.Status.Approval
			pv := answered[Preview](t, h, "preview", nil)
			if !slices.Equal(reasons(pv.CanAct), tc.approve) || !slices.Equal(reasons(pv.Git.CanDismiss), append([]string{}, tc.dismiss...)) {
				t.Errorf("canAct %v, canDismiss %v, want %v and %v", reasons(pv.CanAct), reasons(pv.Git.CanDismiss), tc.approve, tc.dismiss)
			}
			if tc.render != nil && tc.render.Phase == v1alpha1.RenderPhaseWaiting && pv.HighRisk {
				t.Error("a waiting render is high risk")
			}
			if tc.render == failed && (!pv.HighRisk || !strings.Contains(pv.CanAct[0].Explanation, "TooLarge")) {
				t.Errorf("highRisk %v, canAct %+v, want the failed render flagged with its reason", pv.HighRisk, pv.CanAct)
			}
			got := answered[ApproveResponse](t, h, "approve", confirmingAll(ApproveRequest{UID: pv.UID, PreviewHash: pv.PreviewHash, HeadTreeSHA: treeA}))
			if got.Result != ResultRefused || !slices.Equal(reasons(got.Refusals), tc.approve) || got.Refusals[0].Explanation == "" || f.p.Status.Approval != decided {
				t.Errorf("approve = %+v, status.approval %+v", got, f.p.Status.Approval)
			}
			dismissed := answered[DismissResponse](t, h, "dismiss", DismissRequest{UID: pv.UID})
			if len(tc.dismiss) > 0 {
				if dismissed.Result != ResultRefused || !slices.Equal(reasons(dismissed.Refusals), tc.dismiss) || f.p.Status.Approval != decided {
					t.Errorf("dismiss = %+v, status.approval %+v", dismissed, f.p.Status.Approval)
				}
				return
			}
			if a := f.p.Status.Approval; dismissed.Result != ResultDismissed || a == nil || a.Phase != v1alpha1.ApprovalPhaseDismissed || a.ActedBy != "alice" || f.p.Status.Execution != nil {
				t.Errorf("dismiss = %+v, status %+v", dismissed, f.p.Status)
			}
			if testutil.CollectAndCount(m.GitApprovals) != 1 {
				t.Error("the dismissal was not counted")
			}
		})
	}
}

func TestGT37_GT41_UT30_WhatNeedsAConfirmation(t *testing.T) {
	image := mergePatch("deployments", "api", `{"spec":{"template":{"spec":{"containers":[{"name":"api","image":"api:2"}]}}}}`)
	f, m, h := reviewing(rendered(v1alpha1.RenderPhaseUnrenderable, treeA, image))
	pv := answered[Preview](t, h, "preview", nil)
	if len(pv.CanAct) != 0 || !pv.HighRisk || pv.Git.LiveDiffers != 1 {
		t.Fatalf("canAct %+v, highRisk %v, liveDiffers %d, want it approvable once confirmed", pv.CanAct, pv.HighRisk, pv.Git.LiveDiffers)
	}
	all := confirmingAll(approvalOf(pv))
	for reason, forget := range map[string]func(*ApproveRequest){
		ReasonNeedsConfirmation:             func(r *ApproveRequest) { r.ConfirmHighRisk = false },
		ReasonNeedsUnrenderableConfirmation: func(r *ApproveRequest) { r.ConfirmUnrenderable = false },
		ReasonNeedsLiveConfirmation:         func(r *ApproveRequest) { r.ConfirmLiveDiffers = false },
	} {
		req := all
		forget(&req)
		if got := answered[ApproveResponse](t, h, "approve", req); got.Result != ResultRefused || !slices.Equal(reasons(got.Refusals), []string{reason}) || f.p.Status.Approval != nil {
			t.Errorf("without %s: %+v", reason, got)
		}
	}
	if got := answered[ApproveResponse](t, h, "approve", all); got.Result != ResultApproved {
		t.Errorf("with every confirmation: %+v", got)
	}
	if testutil.ToFloat64(m.GitApprovals.WithLabelValues("ReadyForPR", "high")) != 1 || testutil.ToFloat64(m.HighRiskConfirmation.WithLabelValues("Git", "ReadyForPR")) != 1 {
		t.Error("the confirmed high-risk approval was not counted")
	}
}

func TestGT11_GT41_AnUnconsumedEditIsApprovedAsHighRisk(t *testing.T) {
	render := rendered(v1alpha1.RenderPhaseUnrenderable, treeA, configMapPatch)
	f, m, h := reviewing(render)
	f.live[configMapPath] = liveConfigMap
	if pv := answered[Preview](t, h, "preview", nil); pv.HighRisk || len(pv.Reasons) != 0 {
		t.Errorf("without the reason: highRisk %v, reasons %+v, want no risk of its own", pv.HighRisk, pv.Reasons)
	}

	render.Reason = "UnconsumedPath"
	pv := answered[Preview](t, h, "preview", nil)
	if len(pv.CanAct) != 0 || !pv.HighRisk || len(pv.Reasons) != 1 || pv.Reasons[0].Reason != "UnconsumedPath" || pv.Reasons[0].Explanation == "" || len(pv.Git.Requests) != 1 {
		t.Fatalf("canAct %+v, highRisk %v, reasons %+v, %d requests", pv.CanAct, pv.HighRisk, pv.Reasons, len(pv.Git.Requests))
	}
	if got := answered[ApproveResponse](t, h, "approve", approvalOf(pv)); got.Result != ResultRefused ||
		!slices.Equal(reasons(got.Refusals), []string{ReasonNeedsConfirmation, ReasonNeedsUnrenderableConfirmation}) || f.p.Status.Approval != nil {
		t.Errorf("without a confirmation: %+v", got)
	}
	if got := answered[ApproveResponse](t, h, "approve", confirmingAll(approvalOf(pv))); got.Result != ResultApproved {
		t.Errorf("with both confirmations: %+v", got)
	}
	if n := testutil.ToFloat64(m.GitApprovals.WithLabelValues("ReadyForPR", "high")); n != 1 {
		t.Errorf("kaddie_ui_git_approvals_total{ReadyForPR,high} = %v, want 1", n)
	}
}

func TestGT41_UT30_ApproveComparesWithAFreshEvaluation(t *testing.T) {
	for name, tc := range map[string]struct {
		change func(*reviewKube)
		reason string
		// unlocked: a write's lock is on the proposal, not on live objects.
		unlocked bool
	}{
		"another tree": {func(f *reviewKube) {
			f.write(func(s *v1alpha1.SREProposalStatus) { s.Render.HeadTreeSHA = treeB })
		}, ReasonRenderChanged, false},
		"another render of the same tree": {func(f *reviewKube) {
			f.write(func(s *v1alpha1.SREProposalStatus) { s.Render.Requests[0].Body = `{"data":{"a":"3"}}` })
		}, ReasonProposalChanged, false},
		"another live value":        {func(f *reviewKube) { f.live[configMapPath] = strings.Replace(liveConfigMap, `"a":"1"`, `"a":"7"`, 1) }, ReasonProposalChanged, true},
		"a new live-vs-git warning": {func(f *reviewKube) { delete(f.live, configMapPath) }, ReasonProposalChanged, true},
	} {
		for when, arrange := range map[string]func(*reviewKube){
			"before the approval": tc.change,
			"during the write":    func(f *reviewKube) { f.beforeWrite = func() { tc.change(f) } },
		} {
			if tc.unlocked && when == "during the write" {
				continue
			}
			t.Run(name+" "+when, func(t *testing.T) {
				f, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA, configMapPatch))
				f.live[configMapPath] = liveConfigMap
				pv := answered[Preview](t, h, "preview", nil)
				arrange(f)
				got := answered[ApproveResponse](t, h, "approve", confirmingAll(approvalOf(pv)))
				if got.Result != ResultChanged || !slices.Equal(reasons(got.Refusals), []string{tc.reason}) || got.Preview == nil || f.p.Status.Approval != nil {
					t.Fatalf("approve = %+v, status.approval %+v", got, f.p.Status.Approval)
				}
				if got := answered[ApproveResponse](t, h, "approve", confirmingAll(approvalOf(*got.Preview))); got.Result != ResultApproved {
					t.Errorf("approving the new preview = %+v", got)
				}
			})
		}
	}
}

func TestApproveNeedsTheRowsTheViewerSaw(t *testing.T) {
	const deployment = "/apis/apps/v1/namespaces/prod/deployments/api"
	f, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA, mergePatch("deployments", "api", `{"spec":{"replicas":0,"paused":true}}`)))
	scaled := func(replicas string) {
		f.live[deployment] = `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"api","namespace":"prod"},"spec":{"replicas":` + replicas + `}}`
	}
	scaled("0")
	pv := answered[Preview](t, h, "preview", nil)
	if want := []FieldChange{field("spec.paused", "", "true")}; !reflect.DeepEqual(pv.Git.Requests[0].Diff, want) {
		t.Fatalf("diff %s, want %s", encodeValue(pv.Git.Requests[0].Diff), encodeValue(want))
	}

	scaled("5")
	got := answered[ApproveResponse](t, h, "approve", confirmingAll(approvalOf(pv)))
	if got.Result != ResultChanged || got.Preview == nil || f.p.Status.Approval != nil {
		t.Fatalf("approve = %+v, status.approval %+v, want a new preview and nothing written", got, f.p.Status.Approval)
	}
	if want := []FieldChange{field("spec.paused", "", "true"), field("spec.replicas", "5", "0")}; !reflect.DeepEqual(got.Preview.Git.Requests[0].Diff, want) {
		t.Errorf("the new diff %s, want %s", encodeValue(got.Preview.Git.Requests[0].Diff), encodeValue(want))
	}
	if got := answered[ApproveResponse](t, h, "approve", confirmingAll(approvalOf(*got.Preview))); got.Result != ResultApproved {
		t.Errorf("approving the new preview = %+v", got)
	}
}

func TestGT40_TwoDecisionsNeverBothWin(t *testing.T) {
	for route, other := range map[string]v1alpha1.ApprovalPhase{"approve": v1alpha1.ApprovalPhaseDismissed, "dismiss": v1alpha1.ApprovalPhaseReadyForPR} {
		f, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA))
		pv := answered[Preview](t, h, "preview", nil)
		f.beforeWrite = func() {
			f.write(func(s *v1alpha1.SREProposalStatus) {
				s.Approval = &v1alpha1.ApprovalStatus{Phase: other, ActedBy: "bob"}
			})
		}
		got := answered[ApproveResponse](t, h, route, approvalOf(pv))
		if got.Result != ResultRefused || f.p.Status.Approval.ActedBy != "bob" || f.p.Status.Approval.Phase != other {
			t.Errorf("%s after bob's %s: %+v, status.approval %+v", route, other, got, f.p.Status.Approval)
		}
	}
}

func TestGT41_ADismissalSurvivesARenderInBetween(t *testing.T) {
	f, _, h := reviewing(nil)
	f.beforeWrite = func() {
		f.write(func(s *v1alpha1.SREProposalStatus) { s.Render = rendered(v1alpha1.RenderPhaseRendered, treeB) })
	}
	got := answered[DismissResponse](t, h, "dismiss", DismissRequest{UID: "uid-1"})
	if got.Result != ResultDismissed || f.p.Status.Approval == nil || f.p.Status.Render == nil || f.p.Status.Render.HeadTreeSHA != treeB {
		t.Errorf("dismiss = %+v, status %+v", got, f.p.Status)
	}
}

func TestGT39_NeitherActionIsOfferedOnTheOtherTypeOfProposal(t *testing.T) {
	_, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA, configMapPatch))
	if got := answered[ExecuteResponse](t, h, "execute", ExecuteRequest{UID: "uid-1", ResourceVersion: "11", PreviewHash: "x", ConfirmHighRisk: true}); got.Result != ResultRefused || !slices.Equal(reasons(got.Refusals), []string{ReasonGitProposal}) {
		t.Errorf("execute of a Git proposal = %+v", got)
	}
	f, h := managedCluster(t, "", patchConfigMap)
	if got := answered[ApproveResponse](t, h, "approve", ApproveRequest{UID: "uid-1", PreviewHash: "x"}); got.Result != ResultRefused || !slices.Equal(reasons(got.Refusals), []string{ReasonNotGit}) {
		t.Errorf("approve of an Api proposal = %+v", got)
	}
	if slices.ContainsFunc(f.calls, func(c string) bool { return strings.HasPrefix(c, "PATCH ") || strings.HasPrefix(c, "PUT ") }) {
		t.Errorf("calls %q, want no write and no dry run", f.calls)
	}
}

func TestUT30_ApproveNeedsWhatTheViewerSaw(t *testing.T) {
	_, _, h := reviewing(rendered(v1alpha1.RenderPhaseRendered, treeA))
	for _, req := range []ApproveRequest{{}, {UID: "uid-1"}, {PreviewHash: "x"}} {
		if code, b := post(t, h, "/api/proposals/prop/approve", req); code != http.StatusBadRequest {
			t.Errorf("%+v: %d %s", req, code, b)
		}
	}
	if code, b := post(t, h, "/api/proposals/prop/approve", ApproveRequest{UID: "another", PreviewHash: "x"}); code != http.StatusNotFound {
		t.Errorf("another uid: %d %s", code, b)
	}
}
