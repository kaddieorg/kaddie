package renderstep

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/prometheus/client_golang/prometheus/testutil"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/types"
	"k8s.io/apimachinery/pkg/version"
	"k8s.io/client-go/discovery"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/source"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/render"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

type fixedMode v1alpha1.Mode

func (m *fixedMode) Mode(context.Context) (v1alpha1.Mode, error) { return v1alpha1.Mode(*m), nil }

type fakeDiscovery struct{ err error }

func (fakeDiscovery) ServerVersionWithContext(context.Context) (*version.Info, error) {
	return &version.Info{GitVersion: "v1.31.4"}, nil
}

func (d fakeDiscovery) ServerGroupsAndResourcesWithContext(context.Context) ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	return nil, []*metav1.APIResourceList{{GroupVersion: "v1", APIResources: []metav1.APIResource{{Name: "configmaps", Kind: "ConfigMap", Namespaced: true}}}}, d.err
}

// inProcess renders without a sandbox, which is enough for Plain. before, if
// set, can fail a render.
type inProcess struct {
	before func() error
	// scripted are answers by tree and deploy path, such as "head prod".
	scripted map[string]answer
	// calls are the renders asked for, named the same way.
	calls []string
}

type answer struct {
	sandbox.Rendered
	err error
}

func (s *inProcess) Render(_ context.Context, req sandbox.Request) (sandbox.Rendered, error) {
	call := filepath.Base(req.Tree) + " " + req.DeployPath.Name
	s.calls = append(s.calls, call)
	if a, ok := s.scripted[call]; ok {
		return a.Rendered, a.err
	}
	if s.before != nil {
		if err := s.before(); err != nil {
			return sandbox.Rendered{}, err
		}
	}
	rendered, err := render.Render(filepath.Join(req.Tree, req.DeployPath.Path), req.DeployPath, req.Capabilities, render.Limits{OutputBytes: req.Limits.OutputBytes, Objects: req.Limits.Objects})
	if errors.Is(err, fs.ErrNotExist) {
		return sandbox.Rendered{}, nil
	}
	return sandbox.Rendered{Objects: rendered.Objects}, err
}

type rig struct {
	*Step
	t       *testing.T
	host    *githost.Host
	repo    githost.Repo
	mode    fixedMode
	sandbox inProcess
	logs    bytes.Buffer
}

// newRig is a step whose SREConfig registers the repository infra with the
// Plain deploy path app.
func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, host: githost.New(t), mode: fixedMode(v1alpha1.ModeEnabled)}
	r.host.Gitea = true
	r.repo = r.host.Repo(t, "acme/infra.git")
	r.repo.ServeAnyCommit()
	credentials := t.TempDir()
	if err := os.WriteFile(filepath.Join(credentials, "127.0.0.1"), []byte(githost.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.SREProposal{}).WithObjects(&v1alpha1.SREConfig{
		ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.SREConfigName},
		Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeEnabled, Repositories: []v1alpha1.Repository{{
			Name: "infra", URL: r.host.URL + "/acme/infra.git", TargetBranch: "main",
			DeployPaths: []v1alpha1.DeployPath{{Name: "app", Path: "app", Tool: "Plain", Namespace: "shop"}},
		}}},
	}).Build()
	r.Step = New(Config{
		Settings: Settings{
			Limits:    sandbox.Limits{Timeout: time.Minute, MemoryBytes: 512 << 20, OutputBytes: 10 << 20, Objects: 5000},
			RepoBytes: 1 << 20, RepoFiles: 100, Status: preview.Limits{Requests: 200, Bytes: 512 << 10}, RerenderOnConfigChange: true,
		},
		Cached: kube, Live: kube, Mode: &r.mode, Discovery: fakeDiscovery{}, Sandbox: &r.sandbox,
		Hosts: source.NewHosts(gitrepo.NewCredentials(credentials, "kaddie-git-credentials"), func(u *url.URL) (*egress.Client, error) {
			return egress.New(egress.Config{URL: u, CA: r.host.CA(), AllowLoopback: true})
		}, 1<<20),
		WorkDir: filepath.Join(t.TempDir(), "render"), Metrics: NewMetrics(), Log: slog.New(slog.NewJSONHandler(&r.logs, nil)),
	})
	return r
}

const configMap = "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {a: one}\n"

var toTwo = change("app/a.yaml", "one", "two")

func change(path, oldText, newText string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationEdit, OldText: &oldText, NewText: &newText}
}

func create(path, content string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationCreate, Content: &content}
}

func deleted(path string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationDelete}
}

var key = types.NamespacedName{Namespace: "kaddie-system", Name: "p"}

func (r *rig) propose(base plumbing.Hash, edits ...v1alpha1.GitEdit) {
	r.t.Helper()
	if err := r.Live.Create(r.t.Context(), &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace, UID: "u1", CreationTimestamp: metav1.Now()},
		Spec: v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeGit, SessionID: "ses-1", Git: &v1alpha1.GitProposal{
			Repository: "infra", BaseSHA: base.String(), Edits: edits,
		}},
	}); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) stored() *v1alpha1.SREProposal {
	r.t.Helper()
	var p v1alpha1.SREProposal
	if err := r.Live.Get(r.t.Context(), key, &p); err != nil {
		r.t.Fatal(err)
	}
	return &p
}

func (r *rig) setStatus(mutate func(*v1alpha1.SREProposalStatus)) {
	r.t.Helper()
	p := r.stored()
	mutate(&p.Status)
	if err := r.Live.Status().Update(r.t.Context(), p); err != nil {
		r.t.Fatal(err)
	}
}

// rendered reconciles once and returns what is recorded.
func (r *rig) rendered() *v1alpha1.RenderStatus {
	r.t.Helper()
	if err := r.Reconcile(r.t.Context(), key); err != nil {
		r.t.Fatalf("Reconcile: %v\n%s", err, r.logs.String())
	}
	return r.stored().Status.Render
}

// retries reconciles once and fails unless nothing is recorded, for reason.
func (r *rig) retries(reason string) {
	r.t.Helper()
	before := testutil.ToFloat64(r.Metrics.renders.WithLabelValues(phaseRetried, reason))
	if err := r.Reconcile(r.t.Context(), key); err == nil || r.stored().Status.Render != nil {
		r.t.Fatalf("got %v and recorded %+v, want a retry", err, r.stored().Status.Render)
	}
	if after := testutil.ToFloat64(r.Metrics.renders.WithLabelValues(phaseRetried, reason)); after != before+1 {
		r.t.Fatalf("the retry isn't counted as %s:\n%s", reason, r.logs.String())
	}
}

func expect(t *testing.T, got *v1alpha1.RenderStatus, phase v1alpha1.RenderPhase, reason string) {
	t.Helper()
	if got == nil || got.Phase != phase || got.Reason != reason {
		t.Fatalf("recorded %+v, want %s %q", got, phase, reason)
	}
}

func TestGT13_TheAgeOfTheBaseCommit(t *testing.T) {
	for name, tc := range map[string]struct {
		answers map[string]string // by the commit counted from
		reason  string
	}{
		"500 commits behind":   {map[string]string{"base": "0", "tip": "500"}, ""},
		"501 commits behind":   {map[string]string{"base": "0", "tip": "501"}, reasonBaseTooOld},
		"not an ancestor":      {map[string]string{"base": "1", "tip": "1"}, reasonBaseTooOld},
		"no answer that helps": {map[string]string{"base": "many"}, source.GitHost},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			base := r.repo.Commit("app/a.yaml", configMap)
			tip := r.repo.Commit("b.yaml", "b: 1\n")
			r.host.Intercept = func(w http.ResponseWriter, req *http.Request) bool {
				if !strings.HasPrefix(req.URL.Path, "/api/") {
					return false
				}
				from := map[string]string{base.String(): "base", tip.String(): "tip"}[req.URL.Query().Get("sha")]
				w.Header().Set("X-Total-Count", tc.answers[from])
				return true
			}
			r.propose(base, toTwo)
			switch tc.reason {
			case source.GitHost:
				r.retries(tc.reason)
			case "":
				expect(t, r.rendered(), v1alpha1.RenderPhaseRendered, "")
			default:
				expect(t, r.rendered(), v1alpha1.RenderPhaseFailed, tc.reason)
			}
		})
	}
}

func TestABaseTheHostDoesNotHaveIsTooOld(t *testing.T) {
	r := newRig(t)
	r.repo.Commit("app/a.yaml", configMap)
	r.propose(plumbing.NewHash(strings.Repeat("ab", 20)), toTwo)
	expect(t, r.rendered(), v1alpha1.RenderPhaseFailed, reasonBaseTooOld)
}

func TestATreeOverTheCapsIsTooLarge(t *testing.T) {
	for name, set := range map[string]func(*Settings){
		"files": func(s *Settings) { s.RepoFiles = 1 },
		"bytes": func(s *Settings) { s.RepoBytes = 100 },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			set(&r.Settings)
			r.propose(r.repo.Commit("app/a.yaml", configMap, "b.yaml", strings.Repeat("b", 50)), toTwo)
			expect(t, r.rendered(), v1alpha1.RenderPhaseFailed, preview.ReasonTooLarge)
		})
	}
}

func TestATreeThatCannotBeCheckedOutIsMalformed(t *testing.T) {
	r := newRig(t)
	r.repo.Commit("app/a.yaml", configMap)
	blob := r.repo.Git("rev-parse", "HEAD:app/a.yaml")
	r.repo.Git("config", "core.protectNTFS", "false")
	r.repo.Git("update-index", "--add", "--cacheinfo", `100644,`+blob+`,a\b.yaml`)
	r.repo.Git("commit", "-q", "-m", "c")
	r.propose(plumbing.NewHash(r.repo.Git("rev-parse", "HEAD")), toTwo)
	got := r.rendered()
	expect(t, got, v1alpha1.RenderPhaseFailed, reasonMalformedTree)
	if got.HeadTreeSHA == "" {
		t.Error("no headTreeSHA, though the edits applied")
	}
}

func TestARiskFindingStopsNoRender(t *testing.T) {
	r := newRig(t)
	r.repo.Commit("app/a.yaml", configMap)
	r.propose(plumbing.NewHash(r.repo.Git("rev-parse", "HEAD")), create("app/cafe\u0301.yaml", strings.Replace(configMap, "name: a", "name: b", 1)))
	got := r.rendered()
	expect(t, got, v1alpha1.RenderPhaseRendered, string(gitproposal.NonCanonicalPath))
	if len(got.Requests) != 1 {
		t.Errorf("requests %+v", got.Requests)
	}
}

func TestASandboxThatKeepsDyingIsAMemoryLimit(t *testing.T) {
	r := newRig(t)
	r.propose(r.repo.Commit("app/a.yaml", configMap), toTwo)
	r.sandbox.before = func() error { return sandbox.ErrInterrupted }
	r.retries(reasonInterrupted)
	r.sandbox.before = func() error { return errors.New("connect: SECRET") }
	r.retries(reasonSandbox)
	r.sandbox.before = func() error { return sandbox.ErrInterrupted }
	r.retries(reasonInterrupted)
	got := r.rendered()
	expect(t, got, v1alpha1.RenderPhaseFailed, "SandboxLimit")
	if d := got.DeployPaths; len(d) != 1 || !strings.Contains(d[0].Reason, "memory") {
		t.Errorf("deploy paths %+v, want the memory limit", d)
	}
	if strings.Contains(r.logs.String(), "SECRET") {
		t.Errorf("the log quotes the sandbox:\n%s", r.logs.String())
	}
}

func TestAnUnreadAPIGroupIsNotAnUnservedKind(t *testing.T) {
	r := newRig(t)
	r.propose(r.repo.Commit("app/a.yaml", configMap), create("app/b.yaml", "{apiVersion: example.com/v1, kind: Widget, metadata: {name: w}}"))
	r.Discovery = fakeDiscovery{&discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Group: "example.com", Version: "v1"}: errors.New("down")}}}
	r.retries(reasonDiscovery)
	r.Discovery = fakeDiscovery{&discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Group: "metrics.k8s.io", Version: "v1"}: errors.New("down")}}}
	expect(t, r.rendered(), v1alpha1.RenderPhaseUnrenderable, "")
}

// registerPaths replaces the deploy paths of infra.
func (r *rig) registerPaths(paths ...v1alpha1.DeployPath) {
	r.t.Helper()
	var cfg v1alpha1.SREConfig
	if err := r.Live.Get(r.t.Context(), client.ObjectKey{Name: v1alpha1.SREConfigName}, &cfg); err != nil {
		r.t.Fatal(err)
	}
	cfg.Spec.Repositories[0].DeployPaths = paths
	if err := r.Live.Update(r.t.Context(), &cfg); err != nil {
		r.t.Fatal(err)
	}
}

var app = v1alpha1.DeployPath{Name: "app", Path: "app", Tool: "Plain", Namespace: "shop"}

// overlay is a deploy path whose tool can read files outside it.
func overlay(name string) v1alpha1.DeployPath {
	return v1alpha1.DeployPath{Name: name, Path: "overlays/" + name, Tool: "Kustomize", Namespace: "shop"}
}

// answered is a render of one ConfigMap that holds data and read files.
func answered(data string, files ...string) answer {
	return answer{Rendered: sandbox.Rendered{Read: files, Objects: []unstructured.Unstructured{{Object: map[string]any{
		"apiVersion": "v1", "kind": "ConfigMap", "metadata": map[string]any{"name": "a"}, "data": map[string]any{"a": data},
	}}}}}
}

func pathNames(s *v1alpha1.RenderStatus) []string {
	var out []string
	for _, d := range s.DeployPaths {
		out = append(out, d.Name)
	}
	return out
}

func TestGT11_AnOutsideEditCountsInTheTreeWhereItMatters(t *testing.T) {
	for name, tc := range map[string]struct {
		edit       v1alpha1.GitEdit
		base, head bool // whether the render of each tree reads the file
		want       bool
	}{
		"a created file read in head": {create("base/new.yaml", "a: 1\n"), false, true, true},
		"a created file read nowhere": {create("base/new.yaml", "a: 1\n"), false, false, false},
		"an edited file read in both": {change("base/a.yaml", "one", "two"), true, true, true},
		"an edited file read in head": {change("base/a.yaml", "one", "two"), false, true, true},
		"an edited file read in base": {change("base/a.yaml", "one", "two"), true, false, false},
		"an edited file read nowhere": {change("base/a.yaml", "one", "two"), false, false, false},
		"a deleted file read in base": {deleted("base/a.yaml"), true, false, true},
		"a deleted file read nowhere": {deleted("base/a.yaml"), false, false, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.registerPaths(overlay("prod"))
			answers := map[string]answer{"base prod": answered("one"), "head prod": answered("two")}
			if tc.base {
				answers["base prod"] = answered("one", tc.edit.Path)
			}
			if tc.head {
				answers["head prod"] = answered("two", tc.edit.Path)
			}
			r.sandbox.scripted = answers
			r.propose(r.repo.Commit("base/a.yaml", configMap), tc.edit)
			got := r.rendered()
			if !tc.want {
				expect(t, got, v1alpha1.RenderPhaseFailed, string(gitproposal.UnconsumedPath))
				if len(got.Requests) != 0 {
					t.Errorf("requests %+v", got.Requests)
				}
				return
			}
			expect(t, got, v1alpha1.RenderPhaseRendered, "")
			if len(got.Requests) != 1 || !slices.Equal(pathNames(got), []string{"prod"}) {
				t.Errorf("recorded %+v, want the change of prod", got)
			}
		})
	}
}

func TestGT11_EveryOutsideEditMustBeRead(t *testing.T) {
	r := newRig(t)
	r.registerPaths(overlay("prod"), overlay("dev"))
	r.sandbox.scripted = map[string]answer{
		"base prod": answered("one", "base/a.yaml"), "head prod": answered("two", "base/a.yaml"),
		"base dev": answered("one"), "head dev": answered("one"),
	}
	r.propose(r.repo.Commit("base/a.yaml", configMap, "README.md", "one\n"), change("base/a.yaml", "one", "two"), change("README.md", "one", "two"))
	expect(t, r.rendered(), v1alpha1.RenderPhaseFailed, string(gitproposal.UnconsumedPath))
}

func TestEditsUnderDeployPathsRenderOnlyThose(t *testing.T) {
	r := newRig(t)
	r.registerPaths(overlay("prod"), app)
	r.propose(r.repo.Commit("app/a.yaml", configMap), toTwo)
	expect(t, r.rendered(), v1alpha1.RenderPhaseRendered, "")
	if want := []string{"base app", "head app"}; !slices.Equal(r.sandbox.calls, want) {
		t.Errorf("rendered %q, want %q", r.sandbox.calls, want)
	}
}

func TestADeployPathThatReadsNoEditedFileIsNotShown(t *testing.T) {
	r := newRig(t)
	r.registerPaths(overlay("random"), overlay("prod"), app)
	r.sandbox.scripted = map[string]answer{
		"base random": answered("x7"), "head random": answered("k2"),
		"base prod": answered("one", "base/a.yaml"), "head prod": answered("two", "base/a.yaml"),
	}
	r.propose(r.repo.Commit("base/a.yaml", configMap), change("base/a.yaml", "one", "two"))
	got := r.rendered()
	expect(t, got, v1alpha1.RenderPhaseRendered, "")
	if !slices.Equal(pathNames(got), []string{"prod"}) || len(got.Requests) != 1 {
		t.Errorf("recorded %+v, want prod alone", got)
	}
	if slices.Contains(r.sandbox.calls, "base app") {
		t.Errorf("rendered %q, though a Plain path reads nothing outside it", r.sandbox.calls)
	}
}

func TestADeployPathThatCannotRenderMayReadTheEditedFile(t *testing.T) {
	broken := answer{err: &render.UnrenderableError{Message: "no such file"}}
	for name, tc := range map[string]struct {
		paths  []v1alpha1.DeployPath
		phase  v1alpha1.RenderPhase
		reason string
	}{
		"beside one that read it": {[]v1alpha1.DeployPath{overlay("broken"), overlay("prod")}, v1alpha1.RenderPhaseUnrenderable, ""},
		"alone":                   {[]v1alpha1.DeployPath{overlay("broken")}, v1alpha1.RenderPhaseFailed, string(gitproposal.UnconsumedPath)},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.registerPaths(tc.paths...)
			r.sandbox.scripted = map[string]answer{
				"base broken": answered("one", "base/a.yaml"), "head broken": broken,
				"base prod": answered("one", "base/a.yaml"), "head prod": answered("two", "base/a.yaml"),
			}
			r.propose(r.repo.Commit("base/a.yaml", configMap), change("base/a.yaml", "one", "two"))
			got := r.rendered()
			expect(t, got, tc.phase, tc.reason)
			if d := got.DeployPaths; len(d) != len(tc.paths) || d[0].Rendered == nil || *d[0].Rendered || d[0].Reason != "no such file" {
				t.Errorf("deploy paths %+v, want the error of broken", d)
			}
		})
	}
}

func TestALimitStopsTheSearchForReaders(t *testing.T) {
	r := newRig(t)
	r.registerPaths(overlay("slow"), overlay("prod"), app)
	r.sandbox.scripted = map[string]answer{"base slow": {err: &render.LimitError{Limit: render.LimitTimeout}}}
	r.propose(r.repo.Commit("base/a.yaml", configMap, "app/a.yaml", configMap), change("base/a.yaml", "one", "two"), toTwo)
	got := r.rendered()
	expect(t, got, v1alpha1.RenderPhaseFailed, "SandboxLimit")
	if !slices.Equal(pathNames(got), []string{"slow", "app"}) || !slices.Equal(r.sandbox.calls, []string{"base slow"}) {
		t.Errorf("deploy paths %q after the renders %q", pathNames(got), r.sandbox.calls)
	}
}

func TestMoreDeployPathsThanAStatusHoldsAreNotRendered(t *testing.T) {
	r := newRig(t)
	var paths []v1alpha1.DeployPath
	for i := range preview.MaxDeployPaths + 1 {
		paths = append(paths, overlay(fmt.Sprint(i)))
	}
	r.registerPaths(paths...)
	r.propose(r.repo.Commit("base/a.yaml", configMap), change("base/a.yaml", "one", "two"))
	expect(t, r.rendered(), v1alpha1.RenderPhaseFailed, preview.ReasonTooLarge)
	if len(r.sandbox.calls) != 0 {
		t.Errorf("rendered %q", r.sandbox.calls)
	}
}

func TestAChangedReaderRendersTheProposalAgain(t *testing.T) {
	r := newRig(t)
	prod := overlay("prod")
	r.registerPaths(prod, app)
	r.sandbox.scripted = map[string]answer{"base prod": answered("one"), "head prod": answered("one")}
	r.propose(r.repo.Commit("base/a.yaml", configMap), change("base/a.yaml", "one", "two"))
	expect(t, r.rendered(), v1alpha1.RenderPhaseFailed, string(gitproposal.UnconsumedPath))

	// A path that can't read the file changes nothing.
	other := app
	other.Namespace = "other"
	r.registerPaths(prod, other)
	r.rendered()
	if len(r.sandbox.calls) != 2 {
		t.Fatalf("rendered %q", r.sandbox.calls)
	}

	prod.ExtraArgs = []string{"--load-restrictor=LoadRestrictionsNone"}
	r.registerPaths(prod, other)
	r.sandbox.scripted = map[string]answer{"base prod": answered("one", "base/a.yaml"), "head prod": answered("two", "base/a.yaml")}
	expect(t, r.rendered(), v1alpha1.RenderPhaseRendered, "")
}

func TestWhatHappensDuringARender(t *testing.T) {
	approve := func(s *v1alpha1.SREProposalStatus) {
		s.Approval = &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseReadyForPR, ActedBy: "alice"}
	}
	for name, tc := range map[string]struct {
		during func(*rig)
		want   bool
	}{
		"an approval":              {func(r *rig) { r.setStatus(approve) }, false},
		"a halt":                   {func(r *rig) { r.mode = fixedMode(v1alpha1.ModeHalted) }, false},
		"another write":            {func(r *rig) { r.label() }, true},
		"a change of the registry": {func(r *rig) { r.setNamespace("other") }, false},
		"a deletion": {func(r *rig) {
			if err := r.Live.Delete(r.t.Context(), r.stored()); err != nil {
				r.t.Fatal(err)
			}
			r.propose(plumbing.ZeroHash, toTwo)
			p := r.stored()
			p.UID = "u2"
			if err := r.Live.Update(r.t.Context(), p); err != nil {
				r.t.Fatal(err)
			}
		}, false},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.propose(r.repo.Commit("app/a.yaml", configMap), toTwo)
			// Read as a cache does, which is behind.
			old := r.stored()
			r.Cached = staleReader{r.Cached, old}
			happened := false
			r.sandbox.before = func() error {
				if !happened {
					happened = true
					tc.during(r)
				}
				return nil
			}
			if got := r.rendered(); !happened || (got != nil) != tc.want {
				t.Errorf("recorded %+v\n%s", got, r.logs.String())
			}
		})
	}
}

// staleReader returns proposal as it was.
type staleReader struct {
	client.Reader
	proposal *v1alpha1.SREProposal
}

func (s staleReader) Get(ctx context.Context, key client.ObjectKey, o client.Object, opts ...client.GetOption) error {
	if p, ok := o.(*v1alpha1.SREProposal); ok {
		s.proposal.DeepCopyInto(p)
		return nil
	}
	return s.Reader.Get(ctx, key, o, opts...)
}

func (r *rig) label() {
	r.t.Helper()
	p := r.stored()
	p.Labels = map[string]string{"a": "b"}
	if err := r.Live.Update(r.t.Context(), p); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) setNamespace(namespace string) {
	r.t.Helper()
	var cfg v1alpha1.SREConfig
	if err := r.Live.Get(r.t.Context(), client.ObjectKey{Name: v1alpha1.SREConfigName}, &cfg); err != nil {
		r.t.Fatal(err)
	}
	cfg.Spec.Repositories[0].DeployPaths[0].Namespace = namespace
	if err := r.Live.Update(r.t.Context(), &cfg); err != nil {
		r.t.Fatal(err)
	}
}

func TestRerenderOnConfigChangeCanBeOff(t *testing.T) {
	for _, on := range []bool{true, false} {
		r := newRig(t)
		r.RerenderOnConfigChange = on
		r.propose(r.repo.Commit("app/a.yaml", configMap), toTwo)
		if got := r.rendered(); got.Requests[0].Namespace != "shop" {
			t.Fatalf("recorded %+v", got)
		}
		r.setNamespace("other")
		want := map[bool]string{true: "other", false: "shop"}[on]
		if got := r.rendered(); got.Requests[0].Namespace != want {
			t.Errorf("rerenderOnConfigChange %t: namespace %s, want %s", on, got.Requests[0].Namespace, want)
		}
	}
}

func TestProposalsThatAreNotRendered(t *testing.T) {
	number := int64(3)
	for name, set := range map[string]func(*v1alpha1.SREProposal){
		"dismissed": func(p *v1alpha1.SREProposal) {
			p.Status.Approval = &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseDismissed}
		},
		"with a PR":   func(p *v1alpha1.SREProposal) { p.Status.PR = &v1alpha1.PRStatus{Number: &number} },
		"not pushed":  func(p *v1alpha1.SREProposal) { p.Status.PushFailure = &v1alpha1.PushFailure{} },
		"expired":     func(p *v1alpha1.SREProposal) { p.CreationTimestamp = metav1.NewTime(time.Now().Add(-2 * time.Hour)) },
		"an Api one":  func(p *v1alpha1.SREProposal) { p.Spec.Type, p.Spec.Git = v1alpha1.ProposalTypeAPI, nil },
		"other entry": func(p *v1alpha1.SREProposal) { p.Spec.Git.Repository = "gone" },
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.Expiry = time.Hour
			r.propose(r.repo.Commit("app/a.yaml", configMap), toTwo)
			p := r.stored()
			set(p)
			r.Cached = staleReader{r.Cached, p}
			if got := r.rendered(); got != nil || len(r.host.Requests()) != 0 {
				t.Errorf("recorded %+v after %d requests to the host", got, len(r.host.Requests()))
			}
		})
	}
}

func TestTheWorkDirIsLeftEmpty(t *testing.T) {
	r := newRig(t)
	if err := os.MkdirAll(filepath.Join(r.WorkDir, "base", "app"), 0o750); err != nil {
		t.Fatal(err)
	}
	r.propose(r.repo.Commit("app/a.yaml", configMap), toTwo)
	expect(t, r.rendered(), v1alpha1.RenderPhaseRendered, "")
	if left, err := os.ReadDir(r.WorkDir); err != nil || len(left) != 0 {
		t.Errorf("left %v, %v", left, err)
	}
}

func TestWriteChanges(t *testing.T) {
	dir := t.TempDir()
	for _, name := range []string{"gone/deep/a", "stays/a", "stays/b", "edited", "was-a-file"} {
		file := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(file), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(file, []byte("a longer old content"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	made := func(e v1alpha1.GitEdit) gitproposal.Change {
		c := gitproposal.Change{Path: e.Path, Operation: e.Operation, After: "new"}
		return c
	}
	if err := writeChanges(dir, []gitproposal.Change{
		made(create("was-a-file/a", "")), made(deleted("was-a-file")), made(change("edited", "", "")),
		made(deleted("gone/deep/a")), made(deleted("stays/a")), made(create("made/deep/a", "")),
	}); err != nil {
		t.Fatal(err)
	}
	var got []string
	if err := filepath.WalkDir(dir, func(path string, _ fs.DirEntry, err error) error {
		name, _ := filepath.Rel(dir, path)
		got = append(got, filepath.ToSlash(name))
		return err
	}); err != nil {
		t.Fatal(err)
	}
	if want := []string{".", "edited", "made", "made/deep", "made/deep/a", "stays", "stays/b", "was-a-file", "was-a-file/a"}; !slices.Equal(got, want) {
		t.Errorf("got %v, want %v", got, want)
	}
	if content, err := os.ReadFile(filepath.Join(dir, "edited")); string(content) != "new" {
		t.Errorf("edited holds %q, %v", content, err)
	}
}

func TestRendererVersion(t *testing.T) {
	const tools = "helm 4.3.3, kustomize 5.8.2"
	if got := rendererVersion("v1.4.0", tools); got != "1.4.0 (helm 4.3.3, kustomize 5.8.2)" {
		t.Errorf("got %q", got)
	}
	if got := rendererVersion("v1.4.0-"+strings.Repeat("x", 80), tools); len(got) != 63 || !strings.HasSuffix(got, " ("+tools+")") {
		t.Errorf("a long version: %q", got)
	}
}
