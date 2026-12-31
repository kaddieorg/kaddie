//go:build envtest

package envtest

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/renderstep"
	hostapi "github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/render"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/test/internal/testutil"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

const gitAdapter = "kaddie-git-adapter"

// adapterRig is a kaddie-git-adapter, with the rights of the sample
// ClusterRole and no others, whose SREConfig registers the repository infra.
type adapterRig struct {
	host        *githost.Host
	repo        githost.Repo
	credentials string
	config      gitadapter.Config
	logs        *syncBuffer

	app  *gitadapter.App
	stop func()
}

var infraDeployPaths = []v1.DeployPath{
	{Name: "plain", Path: "plain", Tool: "Plain", Namespace: "shop"},
	{Name: "helm", Path: "helm", Tool: "Helm", Namespace: "shop", ExtraArgs: []string{"--name-template=web", "--values=values-prod.yaml"}},
	{Name: "kustomize", Path: "kustomize/prod", Tool: "Kustomize", Namespace: "shop"},
}

func infraFiles() []string {
	return []string{
		"README.md", "infra\n",
		"plain/web.yaml", "{apiVersion: v1, kind: Service, metadata: {name: web}, spec: {type: ClusterIP}}\n",
		"plain/old.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: old}}\n",
		"helm/Chart.yaml", "apiVersion: v2\nname: web\nversion: 0.1.0\n",
		"helm/templates/web.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: {{ .Release.Name }}}\nspec: {replicas: {{ .Values.replicas }}}\n",
		"helm/values-prod.yaml", "replicas: 3\n",
		"kustomize/base/kustomization.yaml", "resources: [web.yaml]\n",
		"kustomize/base/web.yaml", "{apiVersion: apps/v1, kind: Deployment, metadata: {name: web}, spec: {replicas: 1}}\n",
		"kustomize/prod/kustomization.yaml", "resources: [../base]\nnamePrefix: prod-\nreplicas: [{name: web, count: 3}]\n",
	}
}

func newAdapterRig(t *testing.T) *adapterRig {
	t.Helper()
	deleteSREConfig(t)
	grantSampleRole(t)
	r := &adapterRig{host: githost.New(t), credentials: t.TempDir(), logs: &syncBuffer{}}
	r.host.Gitea = true
	r.repo = r.host.Repo(t, "acme/infra.git")
	r.repo.ServeAnyCommit()
	r.setCredential(t)

	rc := rest.CopyConfig(cfg)
	rc.Impersonate = rest.ImpersonationConfig{
		UserName: "system:serviceaccount:" + systemNamespace + ":" + gitAdapter,
		Groups:   []string{"system:serviceaccounts", "system:serviceaccounts:" + systemNamespace, "system:authenticated"},
	}
	kinds, err := hostapi.NewKinds(map[string]string{"127.0.0.1": "gitea"})
	if err != nil {
		t.Fatal(err)
	}
	r.config = gitadapter.Config{
		Rest: rc,
		Render: renderstep.Settings{
			Limits:    sandbox.Limits{Timeout: time.Minute, MemoryBytes: 512 << 20, OutputBytes: 10 << 20, Objects: 5000},
			RepoBytes: 16 << 20, RepoFiles: 1000, Status: preview.Limits{Requests: 200, Bytes: 512 << 10}, RerenderOnConfigChange: true,
		},
		RecheckInterval: time.Hour, HostKinds: kinds,
		SandboxSocket: serveSandbox(t), GitCredentialsDir: r.credentials, GitCredentialsSecret: "kaddie-git-credentials",
		RenderDir: filepath.Join(t.TempDir(), "render"), PushDir: filepath.Join(t.TempDir(), "push"),
		GitClient: func(u *url.URL) (*egress.Client, error) {
			return egress.New(egress.Config{URL: u, CA: r.host.CA(), AllowLoopback: true})
		},
		LeaseName: "kaddie-git-adapter-leader", Identity: t.Name(), Log: slog.New(slog.NewJSONHandler(r.logs, nil)),
	}
	setMode(t, v1.ModeEnabled)
	r.setDeployPaths(t, infraDeployPaths)
	return r
}

// grantSampleRole gives the ServiceAccount exactly the sample's rules.
func grantSampleRole(t *testing.T) {
	t.Helper()
	var role rbacv1.ClusterRole
	sample := readSample(t, testutil.Path("test", "fixtures", "yaml-samples", "roles", "clusterrole-kaddie-git-adapter.yaml"))
	if err := runtime.DefaultUnstructuredConverter.FromUnstructured(sample.Object, &role); err != nil {
		t.Fatal(err)
	}
	upsert(t, &role, nil)
	upsert(t, &rbacv1.ClusterRoleBinding{
		ObjectMeta: metav1.ObjectMeta{Name: gitAdapter},
		RoleRef:    rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
		Subjects:   []rbacv1.Subject{{Kind: "ServiceAccount", Name: gitAdapter, Namespace: systemNamespace}},
	}, nil)
}

// buildAdapter builds the component. This test binary can't be the sandbox
// itself: the envtest package needs an environment, and a render has none.
var buildAdapter = sync.OnceValues(func() (string, error) {
	binary := testutil.Path("bin", "envtest", gitAdapter)
	if goruntime.GOOS == "windows" {
		binary += ".exe"
	}
	build := exec.Command("go", "build", "-o", binary, "./cmd/"+gitAdapter)
	build.Dir = testutil.RepoRoot()
	if out, err := build.CombinedOutput(); err != nil {
		return "", fmt.Errorf("build %s: %w\n%s", gitAdapter, err, out)
	}
	return binary, nil
})

// serveSandbox runs the render-sandbox entry point until the test ends. The
// controller waits for its socket, as it does in the pod.
func serveSandbox(t *testing.T) string {
	t.Helper()
	binary, err := buildAdapter()
	if err != nil {
		t.Fatal(err)
	}
	// t.TempDir can be too long for a socket.
	dir, err := os.MkdirTemp("", "sb")
	if err != nil {
		t.Fatal(err)
	}
	socket := filepath.Join(dir, "sock")
	serve := exec.Command(binary, "render-sandbox", "--socket="+socket, "--no-network", "--no-plugins")
	if err := serve.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = serve.Process.Kill()
		_ = serve.Wait()
		_ = os.RemoveAll(dir)
	})
	return socket
}

func (r *adapterRig) setCredential(t *testing.T) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(r.credentials, "127.0.0.1"), []byte(githost.Token), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (r *adapterRig) setDeployPaths(t *testing.T, paths []v1.DeployPath) {
	t.Helper()
	var cfg v1.SREConfig
	if err := k8s.Get(ctx, client.ObjectKey{Name: v1.SREConfigName}, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Spec.Repositories = []v1.Repository{{Name: "infra", URL: r.host.URL + "/acme/infra.git", TargetBranch: "main", DeployPaths: paths}}
	if err := k8s.Update(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
}

// start runs a new process of kaddie-git-adapter until stop, or the test's end.
func (r *adapterRig) start(t *testing.T) {
	t.Helper()
	app, err := gitadapter.New(r.config)
	if err != nil {
		t.Fatal(err)
	}
	running, cancel := context.WithCancel(ctx)
	done := make(chan error, 1)
	go func() { done <- app.Run(running) }()
	stopped := false
	r.app, r.stop = app, func() {
		if stopped {
			return
		}
		stopped = true
		cancel()
		if err := <-done; err != nil {
			t.Errorf("kaddie-git-adapter: %v", err)
		}
	}
	t.Cleanup(r.stop)
	eventually(t, "readyz", func() error {
		rec := httptest.NewRecorder()
		app.Handler().ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/readyz", nil))
		if rec.Code != http.StatusOK {
			return errors.New(rec.Body.String())
		}
		return nil
	})
}

func (r *adapterRig) propose(t *testing.T, base string, edits ...v1.GitEdit) *v1.SREProposal {
	t.Helper()
	p := gitProposal(edits...)
	p.Labels = map[string]string{"example.com/kept": "yes"}
	p.Spec.Git.Repository, p.Spec.Git.BaseSHA = "infra", base
	p.Spec.SessionID, p.Spec.RunID = "ses-render", "run-render"
	expectAdmitted(t, p)
	return p
}

func stored(t *testing.T, p *v1.SREProposal) *v1.SREProposal {
	t.Helper()
	var got v1.SREProposal
	if err := k8s.Get(ctx, client.ObjectKeyFromObject(p), &got); err != nil {
		t.Fatal(err)
	}
	return &got
}

// waitRender waits until status.render of p is one that accept takes.
func (r *adapterRig) waitRender(t *testing.T, p *v1.SREProposal, accept func(*v1.RenderStatus) bool) *v1.SREProposal {
	t.Helper()
	var got *v1.SREProposal
	eventually(t, "status.render", func() error {
		if got = stored(t, p); got.Status.Render == nil || !accept(got.Status.Render) {
			return fmt.Errorf("status.render is %+v\n%s", got.Status.Render, r.logs.String())
		}
		return nil
	})
	return got
}

func anyRender(s *v1.RenderStatus) bool { return s.Phase != v1.RenderPhaseWaiting }

// renders counts the renders this process finished.
func (r *adapterRig) renders(t *testing.T) (n float64) {
	t.Helper()
	families, err := r.app.Registry.Gather()
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range families {
		if f.GetName() == "kaddie_git_adapter_requests_per_render" {
			n = float64(f.GetMetric()[0].GetHistogram().GetSampleCount())
		}
	}
	return n
}

func expectRender(t *testing.T, p *v1.SREProposal, phase v1.RenderPhase, reason string) {
	t.Helper()
	if got := p.Status.Render; got.Phase != phase || got.Reason != reason {
		t.Fatalf("status.render is %+v, want %s %q", got, phase, reason)
	}
}

func fileDelete(path string) v1.GitEdit {
	return v1.GitEdit{Path: path, Operation: v1.EditOperationDelete}
}

func describe(r *v1.RenderStatus) []string {
	var out []string
	for _, d := range r.DeployPaths {
		for _, i := range d.RequestIndexes {
			q := r.Requests[i]
			out = append(out, strings.TrimSpace(fmt.Sprintf("%d %s %s %s %s %s/%s %s", i, d.Name, q.Verb, q.APIVersion, q.Resource, q.Namespace, q.Name, q.Body)))
		}
	}
	return out
}

func TestGT35_GitProposalsOfEveryToolGetTheirRequests(t *testing.T) {
	r := newAdapterRig(t)
	base := r.repo.Commit(infraFiles()...).String()
	p := r.propose(t, base,
		fileEdit("plain/web.yaml", "ClusterIP", "LoadBalancer"),
		fileCreate("plain/new.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: new}, data: {a: <b>}}\n"),
		fileDelete("plain/old.yaml"),
		fileEdit("helm/values-prod.yaml", "replicas: 3", "replicas: 7"),
		fileEdit("kustomize/prod/kustomization.yaml", "count: 3", "count: 9"),
	)
	r.start(t)
	got := r.waitRender(t, p, anyRender)
	expectRender(t, got, v1.RenderPhaseRendered, "")

	recorded := got.Status.Render
	want := []string{
		`0 plain create v1 configmaps shop/new {"apiVersion":"v1","data":{"a":"<b>"},"kind":"ConfigMap","metadata":{"name":"new"}}`,
		`1 plain patch v1 services shop/web {"spec":{"type":"LoadBalancer"}}`,
		`2 plain delete v1 configmaps shop/old`,
		`3 helm patch apps/v1 deployments shop/web {"spec":{"replicas":7}}`,
		`4 kustomize patch apps/v1 deployments shop/prod-web {"spec":{"replicas":9}}`,
	}
	if diff := cmp.Diff(want, describe(recorded)); diff != "" {
		t.Errorf("requests by deploy path (-want +got):\n%s", diff)
	}
	if len(recorded.Requests) != len(want) {
		t.Errorf("%d requests, want each in one deploy path", len(recorded.Requests))
	}
	if !strings.HasSuffix(recorded.RendererVersion, " ("+render.ToolVersions()+")") || recorded.RenderedAt == nil {
		t.Errorf("rendererVersion %q, renderedAt %v", recorded.RendererVersion, recorded.RenderedAt)
	}

	asRequests := make([]v1.APIRequest, len(recorded.Requests))
	for i, q := range recorded.Requests {
		asRequests[i].RequestFields = q.RequestFields
	}
	expectAdmitted(t, apiProposal(asRequests...))

	r.repo.Git("rm", "-q", "plain/old.yaml")
	files := infraFiles()
	content := func(path, oldText, newText string) string {
		return strings.Replace(files[slices.Index(files, path)+1], oldText, newText, 1)
	}
	r.repo.Commit(
		"plain/web.yaml", content("plain/web.yaml", "ClusterIP", "LoadBalancer"),
		"plain/new.yaml", *p.Spec.Git.Edits[1].Content,
		"helm/values-prod.yaml", content("helm/values-prod.yaml", "3", "7"),
		"kustomize/prod/kustomization.yaml", content("kustomize/prod/kustomization.yaml", "count: 3", "count: 9"),
	)
	if tree := r.repo.Git("rev-parse", "HEAD^{tree}"); recorded.HeadTreeSHA != tree {
		t.Errorf("headTreeSHA %s, git makes %s", recorded.HeadTreeSHA, tree)
	}

	got.Status.Render = nil
	got.ResourceVersion, got.ManagedFields = p.ResourceVersion, p.ManagedFields
	if diff := cmp.Diff(p, got); diff != "" {
		t.Errorf("more than status.render changed (-before +after):\n%s", diff)
	}
}

func TestGT11_AnEditNoDeployPathConsumesIsUnrenderable(t *testing.T) {
	r := newAdapterRig(t)
	base := r.repo.Commit(infraFiles()...).String()
	p := r.propose(t, base, fileEdit("README.md", "infra", "Infra"), fileEdit("helm/values-prod.yaml", "3", "7"))
	r.start(t)
	got := r.waitRender(t, p, anyRender)
	expectRender(t, got, v1.RenderPhaseUnrenderable, "UnconsumedPath")
	s := got.Status.Render
	if want := []string{`0 helm patch apps/v1 deployments shop/web {"spec":{"replicas":7}}`}; !slices.Equal(describe(s), want) {
		t.Errorf("requests %q, want %q", describe(s), want)
	}
	if s.HeadTreeSHA == "" || len(s.DeployPaths) != 1 || s.DeployPaths[0].Rendered == nil || !*s.DeployPaths[0].Rendered {
		t.Errorf("status.render is %+v, want a headTreeSHA and the affected deploy path as rendered", s)
	}
}

func TestGT11_GT35_AFileThatARenderReadsIsConsumed(t *testing.T) {
	r := newAdapterRig(t)
	r.setDeployPaths(t, []v1.DeployPath{
		{Name: "prod", Path: "overlays/prod", Tool: "Kustomize", Namespace: "shop"},
		{Name: "chart", Path: "chart", Tool: "Helm", Namespace: "shop", ExtraArgs: []string{"--name-template=api", "--values=../values/prod.yaml"}},
	})
	base := r.repo.Commit(
		"base/kustomization.yaml", "resources: [web.yaml, old.yaml]\n",
		"base/web.yaml", "{apiVersion: apps/v1, kind: Deployment, metadata: {name: web}, spec: {replicas: 1}}\n",
		"base/old.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: old}}\n",
		"overlays/prod/kustomization.yaml", "resources: [../../base]\nnamePrefix: prod-\n",
		"chart/Chart.yaml", "apiVersion: v2\nname: api\nversion: 0.1.0\n",
		"chart/templates/api.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: {{ .Release.Name }}}\nspec: {replicas: {{ .Values.replicas }}}\n",
		"values/prod.yaml", "replicas: 3\n",
	).String()
	cases := map[string]struct {
		p    *v1.SREProposal
		path string
		want string
	}{
		"an edited file of the base": {r.propose(t, base, fileEdit("base/web.yaml", "replicas: 1", "replicas: 2")),
			"prod", `0 prod patch apps/v1 deployments shop/prod-web {"spec":{"replicas":2}}`},
		"a file created in the base": {r.propose(t, base,
			fileCreate("base/new.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: new}}\n"),
			fileEdit("base/kustomization.yaml", "old.yaml]", "old.yaml, new.yaml]")),
			"prod", `0 prod create v1 configmaps shop/prod-new {"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"prod-new"}}`},
		"a file deleted from the base": {r.propose(t, base, fileDelete("base/old.yaml"), fileEdit("base/kustomization.yaml", ", old.yaml]", "]")),
			"prod", `0 prod delete v1 configmaps shop/prod-old`},
		"a values file beside the chart": {r.propose(t, base, fileEdit("values/prod.yaml", "3", "7")),
			"chart", `0 chart patch apps/v1 deployments shop/api {"spec":{"replicas":7}}`},
	}
	r.start(t)
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got := r.waitRender(t, tc.p, anyRender)
			expectRender(t, got, v1.RenderPhaseRendered, "")
			s := got.Status.Render
			if !slices.Equal(describe(s), []string{tc.want}) || len(s.DeployPaths) != 1 || s.DeployPaths[0].Name != tc.path {
				t.Errorf("requests %q of deploy paths %+v, want %q of %s alone", describe(s), s.DeployPaths, tc.want, tc.path)
			}
		})
	}
}

func TestGT37_ADeployPathThatFailsLeavesTheOthersTheirRequests(t *testing.T) {
	r := newAdapterRig(t)
	paths := slices.Clone(infraDeployPaths)
	paths[1].ExtraArgs = []string{"--values=missing-values.yaml"}
	r.setDeployPaths(t, paths)
	base := r.repo.Commit(infraFiles()...).String()
	p := r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "NodePort"), fileEdit("helm/values-prod.yaml", "3", "7"))
	r.start(t)
	got := r.waitRender(t, p, anyRender)
	expectRender(t, got, v1.RenderPhaseUnrenderable, "")
	s := got.Status.Render
	if want := []string{`0 plain patch v1 services shop/web {"spec":{"type":"NodePort"}}`}; !slices.Equal(describe(s), want) {
		t.Errorf("requests %q, want %q", describe(s), want)
	}
	if d := s.DeployPaths[1]; d.Rendered == nil || *d.Rendered || !strings.Contains(d.Reason, "missing-values.yaml") {
		t.Errorf("deploy path %+v, want Helm's error", d)
	}
	if logs := r.logs.String(); strings.Contains(logs, "missing-values.yaml") || !strings.Contains(logs, "ses-render") {
		t.Errorf("the log holds Helm's error, or no session:\n%s", logs)
	}
}

func TestGT13_TheBaseMustBeRecentAndTheEditsMustApply(t *testing.T) {
	r := newAdapterRig(t)
	base := r.repo.Commit(infraFiles()...).String()
	r.repo.Commit("README.md", "newer\n")
	r.repo.Git("checkout", "-q", "--orphan", "elsewhere")
	unrelated := r.repo.Commit("README.md", "unrelated\n").String()
	r.repo.Git("checkout", "-q", "main")
	good := fileEdit("helm/values-prod.yaml", "3", "7")

	proposals := map[string]*v1.SREProposal{
		"":               r.propose(t, base, good),
		"BaseTooOld":     r.propose(t, unrelated, good),
		"NoMatch":        r.propose(t, base, fileEdit("helm/values-prod.yaml", "4", "7")),
		"SeveralMatches": r.propose(t, base, fileEdit("plain/web.yaml", "a", "b")),
	}
	r.start(t)
	for reason, p := range proposals {
		got := r.waitRender(t, p, anyRender)
		if reason == "" {
			expectRender(t, got, v1.RenderPhaseRendered, "")
			continue
		}
		expectRender(t, got, v1.RenderPhaseFailed, reason)
	}
}

func TestGT15_ContentOverTheParserLimitsLeavesTheNextRenderAlone(t *testing.T) {
	r := newAdapterRig(t)
	base := r.repo.Commit(infraFiles()...).String()
	bomb := "a0: &a0 [x, x, x, x, x, x, x, x, x, x]\n"
	for i := 1; i < 10; i++ {
		bomb += fmt.Sprintf("a%d: &a%d [%s*a%d]\n", i, i, strings.Repeat(fmt.Sprintf("*a%d, ", i-1), 9), i-1)
	}
	hostile := []*v1.SREProposal{
		r.propose(t, base, fileCreate("plain/bomb.yaml", bomb)),
		r.propose(t, base, fileCreate("plain/deep.yaml", strings.Repeat("[", 10000)+strings.Repeat("]", 10000))),
	}
	r.start(t)
	for _, p := range hostile {
		if got := r.waitRender(t, p, anyRender).Status.Render; got.Phase == v1.RenderPhaseRendered || len(got.Requests) != 0 {
			t.Errorf("status.render is %+v, want no requests", got)
		}
	}
	good := r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "NodePort"))
	expectRender(t, r.waitRender(t, good, anyRender), v1.RenderPhaseRendered, "")
}

func TestGT26_GT27_OnlyHaltedStopsRendering(t *testing.T) {
	r := newAdapterRig(t)
	setMode(t, v1.ModeHalted)
	p := r.propose(t, r.repo.Commit(infraFiles()...).String(), fileEdit("helm/values-prod.yaml", "3", "7"))
	r.start(t)
	eventually(t, "leading", func() error {
		if !strings.Contains(r.logs.String(), `"msg":"leading"`) {
			return errors.New("not yet")
		}
		return nil
	})
	time.Sleep(time.Second)
	if got := stored(t, p).Status.Render; got != nil || len(r.host.Requests()) != 0 {
		t.Fatalf("while Halted: status.render %+v after %d requests to the git host", got, len(r.host.Requests()))
	}
	setMode(t, v1.ModeExecutionPaused)
	expectRender(t, r.waitRender(t, p, anyRender), v1.RenderPhaseRendered, "")
}

func TestARenderFollowsTheDeployPathUntilTheApproval(t *testing.T) {
	r := newAdapterRig(t)
	base := r.repo.Commit(infraFiles()...).String()
	approved := r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "NodePort"))
	open := r.propose(t, base, fileEdit("plain/web.yaml", "ClusterIP", "LoadBalancer"))
	other := r.propose(t, base, fileEdit("helm/values-prod.yaml", "3", "7"))
	r.start(t)
	for _, p := range []*v1.SREProposal{open, other} {
		r.waitRender(t, p, anyRender)
	}
	approved = r.waitRender(t, approved, anyRender)
	approveTree(t, approved, approved.Status.Render.HeadTreeSHA)
	approved = r.waitOutcome(t, approved)
	other = stored(t, other)

	paths := slices.Clone(infraDeployPaths)
	paths[0].Namespace = "store"
	r.setDeployPaths(t, paths)
	open = r.waitRender(t, open, func(s *v1.RenderStatus) bool { return s.DeployPaths[0].Namespace == "store" })
	if got := open.Status.Render.Requests[0].Namespace; got != "store" {
		t.Errorf("the request is for namespace %s, want store", got)
	}

	r.stop()
	r.start(t)
	eventually(t, "the renders of the new process", func() error {
		if n := r.renders(t); n != 2 {
			return fmt.Errorf("%v renders, want one of each open proposal", n)
		}
		return nil
	})
	for name, before := range map[string]*v1.SREProposal{"approved": approved, "open": open, "other": other} {
		if after := stored(t, before); after.ResourceVersion != before.ResourceVersion {
			t.Errorf("the %s proposal was written again:\n%s", name, cmp.Diff(before, after))
		}
	}
}

func TestGT23_ARenderWaitsForTheGitCredential(t *testing.T) {
	r := newAdapterRig(t)
	if err := os.Remove(filepath.Join(r.credentials, "127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	p := r.propose(t, r.repo.Commit(infraFiles()...).String(), fileEdit("plain/web.yaml", "ClusterIP", "NodePort"))
	r.start(t)
	eventually(t, "NoGitCredential", func() error {
		if logs := r.logs.String(); !strings.Contains(logs, `"reason":"NoGitCredential"`) || !strings.Contains(logs, "the Secret kaddie-git-credentials has no key 127.0.0.1") {
			return errors.New(r.logs.String())
		}
		return nil
	})
	waiting := r.waitRender(t, p, func(s *v1.RenderStatus) bool { return s.Phase == v1.RenderPhaseWaiting })
	want := &v1.RenderStatus{Phase: v1.RenderPhaseWaiting, Reason: "NoGitCredential", Message: "The Secret kaddie-git-credentials has no key 127.0.0.1."}
	if diff := cmp.Diff(want, waiting.Status.Render); diff != "" {
		t.Fatalf("status.render without a credential (-want +got):\n%s", diff)
	}
	attempts := strings.Count(r.logs.String(), `"reason":"NoGitCredential"`)
	eventually(t, "two more attempts", func() error {
		if n := strings.Count(r.logs.String(), `"reason":"NoGitCredential"`); n < attempts+2 {
			return fmt.Errorf("%d attempts, had %d", n, attempts)
		}
		return nil
	})
	if now := stored(t, p); now.ResourceVersion != waiting.ResourceVersion {
		t.Errorf("the proposal was written again:\n%s", cmp.Diff(waiting, now))
	}
	r.setCredential(t)
	got := r.waitRender(t, p, anyRender)
	expectRender(t, got, v1.RenderPhaseRendered, "")
	if got.Status.Render.Message != "" {
		t.Errorf("status.render keeps the message %q", got.Status.Render.Message)
	}
}
