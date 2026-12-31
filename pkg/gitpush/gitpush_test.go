package gitpush_test

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/ProtonMail/go-crypto/openpgp"
	"github.com/ProtonMail/go-crypto/openpgp/armor"
	"github.com/ProtonMail/go-crypto/openpgp/packet"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/google/go-cmp/cmp"
	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitadapter/source"
	hostapi "github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitpush"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

const (
	uid    = "0b5c2c9e-6a5e-4f5b-9d0b-1f2e3d4c5b6a"
	branch = "kaddie/" + uid

	checksPassed = "Paths and file types checked. The edits apply to the base commit and give the approved tree."
)

var (
	key        = types.NamespacedName{Namespace: "kaddie-system", Name: "p"}
	approvedAt = metav1.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC)
)

type rig struct {
	t           *testing.T
	config      gitpush.Config
	registry    *prometheus.Registry
	host        *githost.Host
	repo        githost.Repo
	kube        client.Client
	credentials string
	logs        bytes.Buffer
	// patchStatus, if set, can fail a write of the status.
	patchStatus func() error
}

// newRig is a step whose SREConfig registers the repository infra.
func newRig(t *testing.T) *rig {
	t.Helper()
	r := &rig{t: t, host: githost.New(t), credentials: t.TempDir(), registry: prometheus.NewRegistry()}
	r.host.Gitea = true
	r.repo = r.host.Repo(t, "acme/infra.git")
	r.repo.ServeAnyCommit()
	if err := os.WriteFile(filepath.Join(r.credentials, "127.0.0.1"), []byte(githost.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	r.kube = fake.NewClientBuilder().WithScheme(scheme).WithStatusSubresource(&v1alpha1.SREProposal{}).WithObjects(&v1alpha1.SREConfig{
		ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.SREConfigName},
		Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeEnabled, Repositories: []v1alpha1.Repository{{
			Name: "infra", URL: r.host.URL + "/acme/infra.git", TargetBranch: "main",
		}}},
	}).WithInterceptorFuncs(interceptor.Funcs{
		SubResourcePatch: func(ctx context.Context, c client.Client, sub string, o client.Object, p client.Patch, opts ...client.SubResourcePatchOption) error {
			if r.patchStatus != nil {
				if err := r.patchStatus(); err != nil {
					return err
				}
			}
			return c.SubResource(sub).Patch(ctx, o, p, opts...)
		},
	}).Build()
	kinds, err := hostapi.NewKinds(map[string]string{"127.0.0.1": "gitea"})
	if err != nil {
		t.Fatal(err)
	}
	metrics := gitpush.NewMetrics()
	if err := metrics.Register(r.registry); err != nil {
		t.Fatal(err)
	}
	r.config = gitpush.Config{
		RepoBytes: 1 << 20, RepoFiles: 100, RecheckInterval: time.Hour, Cached: r.kube, Live: r.kube,
		Hosts: source.NewHosts(gitrepo.NewCredentials(r.credentials, "kaddie-git-credentials"), kinds, func(u *url.URL) (*egress.Client, error) {
			return egress.New(egress.Config{URL: u, CA: r.host.CA(), AllowLoopback: true})
		}, 1<<20),
		WorkDir: filepath.Join(t.TempDir(), "push"), Metrics: metrics, Log: slog.New(slog.NewJSONHandler(&r.logs, nil)),
	}
	return r
}

func replace(path, oldText, newText string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationEdit, OldText: &oldText, NewText: &newText}
}

func create(path, content string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationCreate, Content: &content}
}

func deleted(path string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationDelete}
}

// approve stores a proposal that alice approved with the tree headTree.
func (r *rig) approve(base, headTree string, edits ...v1alpha1.GitEdit) {
	r.t.Helper()
	p := &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{Name: key.Name, Namespace: key.Namespace, UID: uid, CreationTimestamp: metav1.Now()},
		Spec: v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeGit, SessionID: "ses-1", Git: &v1alpha1.GitProposal{
			Repository: "infra", BaseSHA: base, Edits: edits,
		}},
	}
	if err := r.kube.Create(r.t.Context(), p); err != nil {
		r.t.Fatal(err)
	}
	r.setStatus(func(s *v1alpha1.SREProposalStatus) {
		s.Approval = &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseReadyForPR, ActedBy: "alice@example.com", ActedAt: &approvedAt, HeadTreeSHA: headTree}
	})
}

// approveScale commits a manifest and stores an approved proposal that scales
// it. It returns the base commit.
func (r *rig) approveScale() string {
	r.t.Helper()
	base := r.repo.Commit("app/web.yaml", "replicas: 2\n")
	r.repo.Commit("app/web.yaml", "replicas: 3\n")
	tree := r.repo.Git("rev-parse", "HEAD^{tree}")
	r.repo.Git("reset", "-q", "--hard", base.String())
	r.approve(base.String(), tree, replace("app/web.yaml", "2", "3"))
	return base.String()
}

func (r *rig) stored() *v1alpha1.SREProposal {
	r.t.Helper()
	var p v1alpha1.SREProposal
	if err := r.kube.Get(r.t.Context(), key, &p); err != nil {
		r.t.Fatal(err)
	}
	return &p
}

func (r *rig) setProposal(mutate func(*v1alpha1.SREProposal)) {
	r.t.Helper()
	p := r.stored()
	mutate(p)
	if err := r.kube.Update(r.t.Context(), p); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) setStatus(mutate func(*v1alpha1.SREProposalStatus)) {
	r.t.Helper()
	p := r.stored()
	mutate(&p.Status)
	if err := r.kube.Status().Update(r.t.Context(), p); err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) setConfig(mutate func(*v1alpha1.SREConfigSpec)) {
	r.t.Helper()
	var cfg v1alpha1.SREConfig
	if err := r.kube.Get(r.t.Context(), client.ObjectKey{Name: v1alpha1.SREConfigName}, &cfg); err != nil {
		r.t.Fatal(err)
	}
	mutate(&cfg.Spec)
	if err := r.kube.Update(r.t.Context(), &cfg); err != nil {
		r.t.Fatal(err)
	}
}

// reconcile runs the step once, as a new process would.
func (r *rig) reconcile() error {
	return gitpush.New(r.config).Reconcile(r.t.Context(), key)
}

// pushed reconciles once and returns the status.pr recorded.
func (r *rig) pushed() *v1alpha1.PRStatus {
	r.t.Helper()
	if err := r.reconcile(); err != nil {
		r.t.Fatalf("Reconcile: %v\n%s", err, r.logs.String())
	}
	status := r.stored().Status
	if status.PR == nil || status.PushFailure != nil {
		r.t.Fatalf("status.pr %+v, status.pushFailure %+v\n%s", status.PR, status.PushFailure, r.logs.String())
	}
	return status.PR
}

// retries reconciles once and fails unless the attempt ends with reason,
// counted, and records nothing.
func (r *rig) retries(reason string) {
	r.t.Helper()
	before, failures := r.stored(), r.failures(reason)
	err := r.reconcile()
	if err == nil || err.Error() != reason {
		r.t.Fatalf("Reconcile: %v, want %s\n%s", err, reason, r.logs.String())
	}
	if diff := cmp.Diff(before, r.stored()); diff != "" {
		r.t.Errorf("the proposal changed:\n%s", diff)
	}
	if got := r.failures(reason); got != failures+1 {
		r.t.Errorf("%v failures counted as %s, want %v", got, reason, failures+1)
	}
	if !strings.Contains(r.logs.String(), `"reason":"`+reason+`"`) {
		r.t.Errorf("the log doesn't name %s:\n%s", reason, r.logs.String())
	}
}

// fails reconciles once and fails unless the proposal ends with reason,
// counted, and gets no other attempt.
func (r *rig) fails(reason string) {
	r.t.Helper()
	step := gitpush.New(r.config)
	r.ok(step)
	if got := r.stored().Status; got.PushFailure == nil || got.PushFailure.Reason != reason || got.PushFailure.At == nil || got.PR != nil {
		r.t.Fatalf("status.pushFailure %+v, status.pr %+v, want %s\n%s", got.PushFailure, got.PR, reason, r.logs.String())
	}
	if got := r.failures(reason); got != 1 {
		r.t.Errorf("%v failures counted as %s, want 1", got, reason)
	}
	r.expectIdle(step)
}

func (r *rig) failures(reason string) float64 {
	return r.count("kaddie_git_adapter_push_failures_total", reason)
}

func (r *rig) count(metric, label string) float64 {
	r.t.Helper()
	return r.metric(metric, label).GetCounter().GetValue()
}

// metric is the one of the family name whose label has the value label, if it
// has labels.
func (r *rig) metric(name, label string) *dto.Metric {
	r.t.Helper()
	families, err := r.registry.Gather()
	if err != nil {
		r.t.Fatal(err)
	}
	for _, f := range families {
		for _, m := range f.GetMetric() {
			if l := m.GetLabel(); f.GetName() == name && (len(l) == 0 || l[0].GetValue() == label) {
				return m
			}
		}
	}
	return nil
}

// branches are the names of the repository's branches but main.
func (r *rig) branches() []string {
	r.t.Helper()
	return strings.Fields(strings.TrimPrefix(r.repo.Git("for-each-ref", "--sort=-refname", "--format=%(refname:short)", "refs/heads"), "main"))
}

func (r *rig) expectNothingPushed() {
	r.t.Helper()
	if got := r.branches(); len(got) != 0 {
		r.t.Errorf("branches %q were pushed", got)
	}
	if got := r.host.PullRequests(); len(got) != 0 {
		r.t.Errorf("pull requests %+v were opened", got)
	}
}

// on runs do once, before the host answers the first request that match takes.
func (r *rig) on(match func(*http.Request) bool, do func(http.ResponseWriter) bool) {
	done := false
	r.host.Intercept = func(w http.ResponseWriter, q *http.Request) bool {
		if done || !match(q) {
			return false
		}
		done = true
		return do(w)
	}
}

func fetches(q *http.Request) bool {
	return q.Method == http.MethodPost && strings.HasSuffix(q.URL.Path, "/git-upload-pack")
}

func opensPullRequest(q *http.Request) bool {
	return q.Method == http.MethodPost && strings.HasSuffix(q.URL.Path, "/pulls")
}

func TestGT10_GT16_GT17_AnApprovedProposalBecomesOneCommitAndOnePullRequest(t *testing.T) {
	r := newRig(t)
	base := r.repo.Commit("app/web.yaml", "replicas: 2\n", "app/old.yaml", "a: b\n", "README.md", "infra\n").String()
	// What git itself makes of the same change.
	r.repo.Git("rm", "-q", "app/old.yaml")
	r.repo.Commit("app/web.yaml", "replicas: 3\n", ".github/workflows/ci.yaml", "on: push\n")
	tree := r.repo.Git("rev-parse", "HEAD^{tree}")
	r.repo.Git("reset", "-q", "--hard", base)
	tip := r.repo.Commit("README.md", "newer\n").String()
	r.approve(base, tree, replace("app/web.yaml", "2", "3"), create(".github/workflows/ci.yaml", "on: push\n"), deleted("app/old.yaml"))
	r.setStatus(func(s *v1alpha1.SREProposalStatus) {
		s.Render = &v1alpha1.RenderStatus{Phase: v1alpha1.RenderPhaseUnrenderable, DeployPaths: []v1alpha1.RenderedDeployPath{
			{Name: "app", Tool: "Plain", Namespace: "shop"}, {Name: "cluster", Tool: "Helm", Reason: "helm: bad"},
		}}
	})

	pr := r.pushed()

	head := r.repo.Git("rev-parse", branch)
	number := int64(1)
	if diff := cmp.Diff(&v1alpha1.PRStatus{
		URL: r.host.URL + "/acme/infra/pulls/1", Number: &number, Branch: branch,
		HeadSHA: head, BaseSHA: base, HeadTreeSHA: tree, State: v1alpha1.PRStateOpen,
		DeployPaths: []v1alpha1.PRDeployPath{{Name: "app", Namespace: "shop"}, {Name: "cluster"}},
	}, pr); diff != "" {
		t.Errorf("status.pr (-want +got):\n%s", diff)
	}
	if got := r.branches(); len(got) != 1 || r.repo.Git("rev-parse", "main") != tip {
		t.Errorf("branches %q, want one new branch, and main where it was", got)
	}
	// Raw dates, because git versions differ in how they write a UTC ISO date.
	at := strconv.FormatInt(approvedAt.Unix(), 10) + " +0000"
	want := strings.Join([]string{
		base, tree, at, at,
		"[kaddie-agent] infra: 3 file(s) (proposal 0b5c2c9e)", "",
		"Kaddie-Proposal: " + uid, "Kaddie-Session: ses-1", "Kaddie-Base: " + base, "Kaddie-Approved-By: alice@example.com",
	}, "\n")
	if diff := cmp.Diff(want, r.repo.Git("show", "-s", "--date=raw", "--format=%P%n%T%n%ad%n%cd%n%B", head)); diff != "" {
		t.Errorf("the commit (-want +got):\n%s", diff)
	}
	if got := strings.Fields(r.repo.Git("show", "-s", "--format=%(trailers:key=Kaddie-Approved-By,valueonly)", head)); len(got) != 1 || got[0] != "alice@example.com" {
		t.Errorf("git reads the approver %q", got)
	}

	opened := r.host.PullRequests()
	if len(opened) != 1 || opened[0].Head != branch || opened[0].Base != "main" {
		t.Fatalf("pull requests %+v, want one from %s to main", opened, branch)
	}
	_, risks, _ := strings.Cut(opened[0].Body, "## High risk\n")
	risks, files, _ := strings.Cut(risks, "## Files changed\n")
	if !strings.Contains(risks, "`.github/workflows/ci.yaml` (HighRiskPath)") || strings.Contains(risks, "web.yaml") {
		t.Errorf("the High risk section is %q", risks)
	}
	for _, line := range []string{"- Edit `app/web.yaml`", "- Create `.github/workflows/ci.yaml`", "- Delete `app/old.yaml`"} {
		if !strings.Contains(files, line) {
			t.Errorf("the file list lacks %q:\n%s", line, files)
		}
	}
	if got := opened[0].Labels; len(got) != 1 || got[0] != "kaddie-generated" {
		t.Errorf("the labels are %q", got)
	}
	if diff := cmp.Diff([]githost.Status{{SHA: head, Context: "kaddie/static-checks", State: "success", Description: checksPassed + " 1 risk finding(s), see High risk."}}, r.host.Statuses()); diff != "" {
		t.Errorf("the commit status (-want +got):\n%s", diff)
	}
	if !strings.Contains(opened[0].Body, "`alice@example.com` approved it") {
		t.Errorf("the body doesn't name the approver:\n%s", opened[0].Body)
	}
	if r.count("kaddie_git_adapter_prs_total", "opened") != 1 || r.count("kaddie_git_adapter_risk_findings_total", "HighRiskPath") != 1 {
		t.Error("the pull request or its finding isn't counted")
	}

	if entries, err := os.ReadDir(r.config.WorkDir); err != nil || len(entries) != 0 {
		t.Errorf("the work directory holds %v (%v)", entries, err)
	}
}

func TestGT7_GT9_RisksAreListedAndDontStopThePullRequest(t *testing.T) {
	const binding = "{apiVersion: rbac.authorization.k8s.io/v1, kind: ClusterRoleBinding, metadata: {name: admins}, roleRef: {apiGroup: rbac.authorization.k8s.io, kind: ClusterRole, name: cluster-admin}}\n"
	edits := []v1alpha1.GitEdit{
		create("app/binding.yaml", binding),
		create("app/cafe\u0301.txt", "a\n"),
		create("app/secret.txt", "<redacted:generic-secret:sha256=00000000>\n"),
		create("app/bidi.txt", "a\u202eb\n"),
		create("app/broken.yaml", "a: [\n"),
	}
	r := newRig(t)
	base := r.repo.Commit("README.md", "infra\n")
	r.repo.Git("config", "core.precomposeunicode", "false")
	var files []string
	for _, e := range edits {
		files = append(files, e.Path, *e.Content)
	}
	r.repo.Commit(files...)
	tree := r.repo.Git("rev-parse", "HEAD^{tree}")
	r.repo.Git("reset", "-q", "--hard", base.String())
	r.approve(base.String(), tree, edits...)

	r.pushed()
	_, risks, _ := strings.Cut(r.host.PullRequests()[0].Body, "## High risk\n")
	risks, _, _ = strings.Cut(risks, "## Files changed\n")
	for _, want := range []string{
		"`app/cafe\u0301.txt` (NonCanonicalPath)", "`app/secret.txt` (RedactedPlaceholder)",
		"`app/bidi.txt` (InvisibleCharacter)", "`app/broken.yaml` (InvalidYAML)",
	} {
		if !strings.Contains(risks, want) {
			t.Errorf("the High risk section lacks %s:\n%s", want, risks)
		}
	}
}

func TestGT16_OnlyWhatMayBePushedIsPushed(t *testing.T) {
	status := func(mutate func(*v1alpha1.SREProposalStatus)) func(*rig) {
		return func(r *rig) { r.setStatus(mutate) }
	}
	for name, change := range map[string]func(*rig){
		"not approved": status(func(s *v1alpha1.SREProposalStatus) { s.Approval = nil }),
		"dismissed":    status(func(s *v1alpha1.SREProposalStatus) { s.Approval.Phase = v1alpha1.ApprovalPhaseDismissed }),
		"no operator":  status(func(s *v1alpha1.SREProposalStatus) { s.Approval.ActedBy = "" }),
		"has a PR":     status(func(s *v1alpha1.SREProposalStatus) { s.PR = &v1alpha1.PRStatus{State: v1alpha1.PRStateClosed} }),
		"push failed":  status(func(s *v1alpha1.SREProposalStatus) { s.PushFailure = &v1alpha1.PushFailure{Reason: "TooLarge"} }),
		"expired":      func(r *rig) { r.config.Expiry = time.Nanosecond },
		"another type": func(r *rig) {
			r.setProposal(func(p *v1alpha1.SREProposal) { p.Spec.Type = v1alpha1.ProposalTypeAPI })
		},
		"paused":       func(r *rig) { r.setConfig(func(s *v1alpha1.SREConfigSpec) { s.Mode = v1alpha1.ModeExecutionPaused }) },
		"halted":       func(r *rig) { r.setConfig(func(s *v1alpha1.SREConfigSpec) { s.Mode = v1alpha1.ModeHalted }) },
		"unregistered": func(r *rig) { r.setConfig(func(s *v1alpha1.SREConfigSpec) { s.Repositories = nil }) },
		"no SREConfig": func(r *rig) {
			if err := r.kube.Delete(r.t.Context(), &v1alpha1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.SREConfigName}}); err != nil {
				r.t.Fatal(err)
			}
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.approveScale()
			change(r)
			before := r.stored()
			if err := r.reconcile(); err != nil {
				t.Fatal(err)
			}
			if diff := cmp.Diff(before, r.stored()); diff != "" {
				t.Errorf("the proposal changed:\n%s", diff)
			}
			r.expectNothingPushed()
		})
	}
}

func TestGT13_GT42_AFailedPreconditionIsRecordedAndNothingIsPushed(t *testing.T) {
	edit := int64(1)
	web := replace("app/web.yaml", "2", "3")
	for name, tc := range map[string]struct {
		arrange func(r *rig, base, tree string)
		want    v1alpha1.PushFailure
	}{
		"another tree approved": {
			func(r *rig, base, _ string) { r.approve(base, strings.Repeat("a", 40), web) },
			v1alpha1.PushFailure{Reason: "TreeMismatch"},
		},
		"no tree approved": {
			func(r *rig, base, _ string) { r.approve(base, "", web) },
			v1alpha1.PushFailure{Reason: "TreeMismatch"},
		},
		"unrelated base": {
			func(r *rig, _, tree string) {
				r.repo.Git("checkout", "-q", "--orphan", "elsewhere")
				unrelated := r.repo.Commit("other.md", "unrelated\n")
				r.repo.Git("checkout", "-q", "main")
				r.repo.Git("branch", "-q", "-D", "elsewhere")
				r.approve(unrelated.String(), tree, web)
			},
			v1alpha1.PushFailure{Reason: "BaseTooOld"},
		},
		"base over 500 commits behind": {
			func(r *rig, base, tree string) {
				r.approve(base, tree, web)
				r.repo.Commit("README.md", "newer\n")
				r.host.Intercept = func(w http.ResponseWriter, q *http.Request) bool {
					if !strings.HasSuffix(q.URL.Path, "/commits") {
						return false
					}
					w.Header().Set("X-Total-Count", map[bool]string{true: "0", false: "501"}[q.URL.Query().Get("sha") == base])
					_, _ = w.Write([]byte("[]"))
					return true
				}
			},
			v1alpha1.PushFailure{Reason: "BaseTooOld"},
		},
		"an edit doesn't match": {
			func(r *rig, base, tree string) { r.approve(base, tree, web, replace("README.md", "gone", "x")) },
			v1alpha1.PushFailure{Reason: "EditsDontApply", Details: []v1alpha1.PushFailureDetail{{Edit: &edit, Check: "NoMatch"}}},
		},
		"too many files": {
			func(r *rig, base, tree string) { r.approve(base, tree, web); r.config.RepoFiles = 1 },
			v1alpha1.PushFailure{Reason: "TooLarge"},
		},
		"too many bytes": {
			func(r *rig, base, tree string) { r.approve(base, tree, web); r.config.RepoBytes = 100 },
			v1alpha1.PushFailure{Reason: "TooLarge"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			base := r.repo.Commit("app/web.yaml", "replicas: 2\n", "README.md", "infra\n")
			r.repo.Commit("app/web.yaml", "replicas: 3\n")
			tree := r.repo.Git("rev-parse", "HEAD^{tree}")
			r.repo.Git("reset", "-q", "--hard", base.String())
			tc.arrange(r, base.String(), tree)

			if err := r.reconcile(); err != nil {
				t.Fatal(err)
			}
			got := r.stored().Status
			if got.PushFailure == nil || got.PushFailure.At == nil || got.PR != nil {
				t.Fatalf("status.pushFailure %+v, status.pr %+v\n%s", got.PushFailure, got.PR, r.logs.String())
			}
			got.PushFailure.At = nil
			if diff := cmp.Diff(&tc.want, got.PushFailure); diff != "" {
				t.Errorf("status.pushFailure (-want +got):\n%s", diff)
			}
			r.expectNothingPushed()
			if r.failures(tc.want.Reason) != 1 {
				t.Errorf("no failure is counted as %s", tc.want.Reason)
			}
		})
	}
}

func TestGT13_AChangeBetweenCheckAndPushStartsOver(t *testing.T) {
	r := newRig(t)
	base := r.approveScale()
	r.repo.Git("branch", "release")
	r.on(fetches, func(http.ResponseWriter) bool {
		r.setConfig(func(s *v1alpha1.SREConfigSpec) { s.Repositories[0].TargetBranch = "release" })
		return false
	})
	if pr := r.pushed(); pr.BaseSHA != base {
		t.Errorf("status.pr is %+v", pr)
	}
	if got := r.host.PullRequests(); len(got) != 1 || got[0].Base != "release" {
		t.Errorf("pull requests %+v, want one to the new target branch", got)
	}

	for name, change := range map[string]func(*rig){
		"halted": func(r *rig) { r.setConfig(func(s *v1alpha1.SREConfigSpec) { s.Mode = v1alpha1.ModeHalted }) },
		"approval withdrawn": func(r *rig) {
			r.setStatus(func(s *v1alpha1.SREProposalStatus) { s.Approval.Phase = v1alpha1.ApprovalPhaseDismissed })
		},
		"base rewritten away": func(r *rig) {
			r.repo.Git("checkout", "-q", "--orphan", "new")
			r.repo.Commit("other.md", "unrelated\n")
			r.repo.Git("branch", "-q", "-M", "new", "main")
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.approveScale()
			r.on(fetches, func(http.ResponseWriter) bool { change(r); return false })
			if err := r.reconcile(); err != nil {
				t.Fatal(err)
			}
			r.expectNothingPushed()
			failure := r.stored().Status.PushFailure
			if name == "base rewritten away" {
				if failure == nil || failure.Reason != "BaseTooOld" {
					t.Errorf("status.pushFailure is %+v, want BaseTooOld from the second check", failure)
				}
			} else if failure != nil {
				t.Errorf("status.pushFailure is %+v", failure)
			}
		})
	}
}

func TestGT17_ARetryConvergesOnOneCommitAndOnePullRequest(t *testing.T) {
	for name, tc := range map[string]struct {
		interrupt func(*rig)
		reason    string
	}{
		"stopped before the pull request": {func(r *rig) {
			r.on(opensPullRequest, func(w http.ResponseWriter) bool {
				w.WriteHeader(http.StatusInternalServerError)
				return true
			})
		}, source.GitHost},
		"stopped before the commit status": {func(r *rig) {
			r.on(func(q *http.Request) bool { return strings.Contains(q.URL.Path, "/statuses/") }, func(w http.ResponseWriter) bool {
				w.WriteHeader(http.StatusInternalServerError)
				return true
			})
		}, source.GitHost},
		"stopped before status.pr": {func(r *rig) {
			failed := false
			r.patchStatus = func() error {
				if failed {
					return nil
				}
				failed = true
				return errors.New("the API server went away")
			}
		}, source.APIServer},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.approveScale()
			tc.interrupt(r)
			r.retries(tc.reason)
			head := r.repo.Git("rev-parse", branch)

			r.repo.Commit("README.md", "the target branch moved on\n")
			// The body can differ from the first attempt's, as after an upgrade.
			r.setStatus(func(s *v1alpha1.SREProposalStatus) { s.Render = &v1alpha1.RenderStatus{RendererVersion: "9.9.9"} })
			if pr := r.pushed(); pr.HeadSHA != head || *pr.Number != 1 {
				t.Errorf("status.pr is %+v, want pull request 1 at %s", pr, head)
			}
			if branches, prs := r.branches(), r.host.PullRequests(); len(branches) != 1 || len(prs) != 1 || r.repo.Git("rev-parse", branch) != head {
				t.Errorf("branches %q and pull requests %+v, want one of each at the first commit", branches, prs)
			}
			if body := r.host.PullRequests()[0].Body; !strings.Contains(body, "9.9.9") {
				t.Errorf("the body is the first attempt's:\n%s", body)
			}
			statuses := r.host.Statuses()
			for _, s := range statuses {
				if s != (githost.Status{SHA: head, Context: "kaddie/static-checks", State: "success", Description: checksPassed}) {
					t.Errorf("a commit status is %+v", s)
				}
			}
			if len(statuses) == 0 {
				t.Error("the commit has no status")
			}
		})
	}
}

func TestGT17_ABranchWithAnotherCommitIsLeftAlone(t *testing.T) {
	r := newRig(t)
	base := r.approveScale()
	r.repo.Git("branch", branch, base)
	r.fails("ForeignBranch")
	if got := r.repo.Git("rev-parse", branch); got != base {
		t.Errorf("the branch moved to %s", got)
	}
	if got := r.host.PullRequests(); len(got) != 0 {
		t.Errorf("pull requests %+v were opened", got)
	}
}

func TestGT17_APushThatARuleRefusesIsRecorded(t *testing.T) {
	r := newRig(t)
	r.approveScale()
	r.repo.Hook("pre-receive", "echo a-secret-rule >&2; exit 1")
	r.fails("PushRejected")
	r.expectNothingPushed()
	if strings.Contains(r.logs.String(), "a-secret-rule") {
		t.Errorf("the log quotes the git host:\n%s", r.logs.String())
	}
}

func TestGT17_APushThatFailsWithoutARuleIsTriedAgain(t *testing.T) {
	r := newRig(t)
	r.approveScale()
	remove := r.repo.Hook("pre-receive", "echo 'error: Internal Server Connection Error' >&2; exit 1")
	r.retries("BranchNotMade")
	r.expectNothingPushed()
	remove()
	r.pushed()
}

func TestGT17_AnApprovalWithdrawnDuringARefusedPushRecordsNoFailure(t *testing.T) {
	r := newRig(t)
	r.approveScale()
	r.repo.Hook("pre-receive", "echo no >&2; exit 1")
	r.on(func(q *http.Request) bool { return strings.HasSuffix(q.URL.Path, "/git-receive-pack") }, func(http.ResponseWriter) bool {
		r.setStatus(func(s *v1alpha1.SREProposalStatus) { s.Approval.Phase = v1alpha1.ApprovalPhaseDismissed })
		return false
	})
	if err := r.reconcile(); err != nil {
		t.Fatal(err)
	}
	if got := r.stored().Status.PushFailure; got != nil {
		t.Errorf("status.pushFailure is %+v", got)
	}
}

func TestGT23_AnApprovedProposalWaitsForTheGitCredential(t *testing.T) {
	r := newRig(t)
	r.approveScale()
	path := filepath.Join(r.credentials, "127.0.0.1")
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	r.retries("NoGitCredential")
	if got := r.host.Requests(); len(got) != 0 {
		t.Errorf("%d requests went to the git host", len(got))
	}
	if !strings.Contains(r.logs.String(), "the Secret kaddie-git-credentials has no key 127.0.0.1") {
		t.Errorf("the log doesn't say what is missing:\n%s", r.logs.String())
	}
	if err := os.WriteFile(path, []byte(githost.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	r.pushed()
}

func TestAProposalThatWillNotBePushedDoesntWaitForTheCredential(t *testing.T) {
	for name, stop := range map[string]func(*rig){
		"expired": func(r *rig) { r.config.Expiry = time.Nanosecond },
		"halted":  func(r *rig) { r.setConfig(func(s *v1alpha1.SREConfigSpec) { s.Mode = v1alpha1.ModeHalted }) },
		"paused":  func(r *rig) { r.setConfig(func(s *v1alpha1.SREConfigSpec) { s.Mode = v1alpha1.ModeExecutionPaused }) },
		"paused, at an ssh URL": func(r *rig) {
			r.setConfig(func(s *v1alpha1.SREConfigSpec) {
				s.Mode, s.Repositories[0].URL = v1alpha1.ModeExecutionPaused, "ssh://git@git.example.com/acme/infra.git"
			})
		},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.approveScale()
			if err := os.Remove(filepath.Join(r.credentials, "127.0.0.1")); err != nil {
				t.Fatal(err)
			}
			stop(r)
			step := gitpush.New(r.config)
			if err := step.Reconcile(t.Context(), key); err != nil {
				t.Errorf("Reconcile: %v, want nothing to try again", err)
			}
			if got, next := r.failures("NoGitCredential"), step.Next(key); got != 0 || next != 0 {
				t.Errorf("%v failures counted, next look in %s, want none", got, next)
			}
			if got := r.host.Requests(); len(got) != 0 {
				t.Errorf("%d requests went to the git host", len(got))
			}
		})
	}
}

func TestAHostWithAnotherAPIGetsNoPushAndNoCredential(t *testing.T) {
	r := newRig(t)
	r.host.Gitea = false
	r.approveScale()
	r.fails("HostNotSupported")
	r.expectNothingPushed()
	for _, q := range r.host.Requests() {
		if q.Authenticated {
			t.Errorf("%s %s carried the credential", q.Method, q.URI)
		}
	}
}

func TestAHostWithNoKindIsSentNothing(t *testing.T) {
	r := newRig(t)
	r.config.Hosts = source.NewHosts(gitrepo.NewCredentials(r.credentials, "kaddie-git-credentials"), hostapi.Kinds{}, func(u *url.URL) (*egress.Client, error) {
		return egress.New(egress.Config{URL: u, CA: r.host.CA(), AllowLoopback: true})
	}, 1<<20)
	r.approveScale()
	r.fails("HostNotSupported")
	if got := r.host.Requests(); len(got) != 0 {
		t.Errorf("%d requests went to the git host", len(got))
	}
}

func TestGT17_ACommitIsSignedWithTheConfiguredKey(t *testing.T) {
	entity, err := openpgp.NewEntity("kaddie", "", "noreply@kaddie.org", &packet.Config{Algorithm: packet.PubKeyAlgoEdDSA})
	if err != nil {
		t.Fatal(err)
	}
	encode := func(kind string, serialize func(*bytes.Buffer) error) string {
		var raw, out bytes.Buffer
		if err := serialize(&raw); err != nil {
			t.Fatal(err)
		}
		w, err := armor.Encode(&out, kind, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := w.Write(raw.Bytes()); err != nil {
			t.Fatal(err)
		}
		if err := w.Close(); err != nil {
			t.Fatal(err)
		}
		return out.String()
	}
	private := encode(openpgp.PrivateKeyType, func(b *bytes.Buffer) error { return entity.SerializePrivate(b, nil) })
	public := encode(openpgp.PublicKeyType, func(b *bytes.Buffer) error { return entity.Serialize(b) })

	r := newRig(t)
	if r.config.Signer, err = gitpush.NewSigner(private); err != nil {
		t.Fatal(err)
	}
	r.approveScale()
	r.on(opensPullRequest, func(w http.ResponseWriter) bool {
		w.WriteHeader(http.StatusInternalServerError)
		return true
	})
	r.retries(source.GitHost)
	head := r.pushed().HeadSHA

	encoded := &plumbing.MemoryObject{}
	encoded.SetType(plumbing.CommitObject)
	if _, err := encoded.Write([]byte(r.repo.Git("cat-file", "commit", head) + "\n")); err != nil {
		t.Fatal(err)
	}
	var commit object.Commit
	if err := commit.Decode(encoded); err != nil {
		t.Fatal(err)
	}
	if _, err := commit.Verify(public); err != nil {
		t.Errorf("the signature doesn't verify: %v", err)
	}
	commit.Message += "x"
	if _, err := commit.Verify(public); err == nil {
		t.Error("the signature also verifies for another commit")
	}
}
