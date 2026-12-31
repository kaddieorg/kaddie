package propose_test

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/git"
	"github.com/kaddieorg/kaddie/pkg/tools/propose"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

// gitSource is a git source that reads from host, with its credential, the
// repositories that the SREConfig in r registers.
func gitSource(t *testing.T, host *githost.Host, r *rig) *git.Service {
	t.Helper()
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, "127.0.0.1"), []byte(githost.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	return git.NewService(git.Deps{
		Repositories: func(ctx context.Context) ([]v1alpha1.Repository, error) {
			var cfg v1alpha1.SREConfig
			err := r.c.Get(ctx, client.ObjectKey{Name: v1alpha1.SREConfigName}, &cfg)
			return cfg.Spec.Repositories, err
		},
		Credentials: gitrepo.NewCredentials(creds, "kaddie-git-credentials"),
		NewClient: func(u *url.URL) (*egress.Client, error) {
			c, err := egress.New(egress.Config{URL: u, ClusterDomain: "cluster.local", CA: host.CA(), AllowLoopback: true})
			if err == nil {
				t.Cleanup(c.CloseIdleConnections)
			}
			return c, err
		},
		Halted:   func(context.Context) bool { return false },
		CacheDir: t.TempDir(), CacheBytes: 16 << 20,
		Log: slog.New(slog.NewJSONHandler(io.Discard, nil)),
	})
}

// newGitRig registers host's repository app.git as app.
func newGitRig(t *testing.T, host *githost.Host, opts ...option) *rig {
	t.Helper()
	registered := v1alpha1.Repository{Name: "app", URL: host.URL + "/app.git", TargetBranch: "main",
		DeployPaths: []v1alpha1.DeployPath{{Name: "kaddie", Path: "install", Tool: "Plain", Namespace: "kaddie-system"}}}
	noKey := v1alpha1.Repository{Name: "nokey", URL: strings.Replace(host.URL, "127.0.0.1", "localhost", 1) + "/app.git", TargetBranch: "main"}
	r := newRig(t, append(opts, func(c *rigConfig) { c.repos = []v1alpha1.Repository{registered, noKey} })...)
	r.d.Git = gitSource(t, host, r)
	for _, b := range propose.Tools(r.d) {
		r.tools[b.Def.WireName] = b
	}
	return r
}

func createFile(path, content string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationCreate, Content: &content}
}

func editFile(path, oldText, newText string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationEdit, OldText: &oldText, NewText: &newText}
}

func deleteFile(path string) v1alpha1.GitEdit {
	return v1alpha1.GitEdit{Path: path, Operation: v1alpha1.EditOperationDelete}
}

func (r *rig) proposeGit(repository, baseSHA, explanation string, edits ...v1alpha1.GitEdit) (api.ProposalCreated, *api.Error) {
	r.t.Helper()
	args, err := json.Marshal(map[string]any{
		"repository": repository, "baseSHA": baseSHA, "edits": edits, "justification": "scale the api", "riskExplanation": explanation,
	})
	if err != nil {
		r.t.Fatal(err)
	}
	res, e := r.call("propose_git", string(args))
	if e != nil {
		return api.ProposalCreated{}, e
	}
	var pc api.ProposalCreated
	if err := json.Unmarshal([]byte(res.Content), &pc); err != nil || res.ContentType != api.ContentTypeProposalCreated {
		r.t.Fatalf("not a ProposalCreated: %v, %s\n%s", err, res.ContentType, res.Content)
	}
	return pc, nil
}

func (r *rig) mustProposeGit(baseSHA, explanation string, edits ...v1alpha1.GitEdit) api.ProposalCreated {
	r.t.Helper()
	pc, e := r.proposeGit("app", baseSHA, explanation, edits...)
	if e != nil {
		r.t.Fatalf("propose_git: %v", e)
	}
	return pc
}

const values = "# scale\nreplicas: 3\n"

func TestProposeGit_CreatesTheProposal(t *testing.T) {
	host := githost.New(t)
	tip := host.Repo(t, "app.git").Commit("api/values.yaml", values).String()
	r := newGitRig(t, host)

	pc := r.mustProposeGit(tip, "", editFile("api/values.yaml", "replicas: 3", "replicas: 6"))
	stored := r.stored()
	if len(stored) != 1 || stored[0].Name != pc.Name {
		t.Fatalf("stored = %+v", stored)
	}
	spec := stored[0].Spec
	if spec.Type != v1alpha1.ProposalTypeGit || spec.API != nil || spec.Git.Repository != "app" || spec.Git.BaseSHA != tip ||
		len(spec.Git.Edits) != 1 || *spec.Git.Edits[0].NewText != "replicas: 6" ||
		spec.Justification != "scale the api" || spec.SessionID != "ses_hdr" || spec.RunID != "run_hdr" {
		t.Errorf("spec = %+v", spec)
	}
	if pc.HighRiskReason != "" || strings.Contains(pc.Message, "high risk") || !strings.Contains(pc.Message, "pull request") {
		t.Errorf("result = %+v", pc)
	}
}

func TestProposeGit_Refusals(t *testing.T) {
	host := githost.New(t)
	repo := host.Repo(t, "app.git")
	old := repo.Commit("values.yaml", "zebra: 1\nzebra2: 1\n").String()
	tip := repo.Commit("other.yaml", "a: 1\n").String()
	r := newGitRig(t, host)
	ok := createFile("new.yaml", "a: 1\n")
	invalid := v1alpha1.GitEdit{Path: "new.yaml", Operation: v1alpha1.EditOperationCreate}

	for name, tc := range map[string]struct {
		repository, base string
		edit             v1alpha1.GitEdit
		reason, message  string
	}{
		"an unregistered repository":   {"other", tip, ok, api.ReasonRepositoryNotRegistered, "not registered"},
		"a host with no credential":    {"nokey", tip, ok, api.ReasonNoGitCredential, "kaddie-git-credentials"},
		"a short base":                 {"app", tip[:7], ok, api.ReasonInvalidArguments, "commit ID"},
		"a field missing":              {"app", tip, invalid, api.ReasonInvalidArguments, "edit 0"},
		"a base that is not the tip":   {"app", old, ok, api.ReasonEditsDontApply, tip},
		"a text that is not there":     {"app", tip, editFile("values.yaml", "yak: 1", "yak: 2"), api.ReasonEditsDontApply, "edit 0: NoMatch"},
		"a text that is there twice":   {"app", tip, editFile("values.yaml", ": 1", ": 2"), api.ReasonEditsDontApply, "edit 0: SeveralMatches"},
		"a file that exists":           {"app", tip, createFile("values.yaml", "a: 1\n"), api.ReasonEditsDontApply, "edit 0: FileExists"},
		"a path out of the repository": {"app", tip, createFile("../x.yaml", "a: 1\n"), api.ReasonEditsDontApply, "edit 0: InvalidPath"},
	} {
		// No explanation gets past a refusal.
		_, e := r.proposeGit(tc.repository, tc.base, "Malformed NoMatch NonCanonicalPath", tc.edit)
		if e == nil || e.Reason != tc.reason || !strings.Contains(e.Message, tc.message) {
			t.Errorf("%s: %v, want %s naming %q", name, e, tc.reason, tc.message)
			continue
		}
		if strings.Contains(e.Message, "zebra") || strings.Contains(e.Message, "yak") {
			t.Errorf("%s: the refusal quotes a file or an edit: %s", name, e.Message)
		}
	}
	r.wantNothingCreated()

	halted := newGitRig(t, host, withMode(v1alpha1.ModeHalted))
	if _, e := halted.proposeGit("app", tip, "", ok); e == nil || e.Reason != api.ReasonHalted {
		t.Errorf("halted: %v", e)
	}
	halted.wantNothingCreated()
}

func TestProposeGit_RisksNeedAnExplanation(t *testing.T) {
	const object = "apiVersion: v1\nkind: ConfigMap\nmetadata:\n  name: x\n"
	host := githost.New(t)
	repo := host.Repo(t, "app.git")
	repo.AddLinks()
	tip := repo.Commit("kustomization.yaml", "resources: [a.yaml]\n").String()
	r := newGitRig(t, host)

	for name, tc := range map[string]struct {
		edit   v1alpha1.GitEdit
		reason string
	}{
		"a path":                              {createFile(".github/workflows/x.yaml", "a: 1\n"), "HighRiskPath"},
		"the text":                            {createFile("a.yaml", "a: <redacted:x:00000000>\n"), "RedactedPlaceholder"},
		"what the edit adds to a file":        {editFile("kustomization.yaml", "[a.yaml]", "[a.yaml, 'https://example.com/x']"), "ExternalSource"},
		"what the base has at the path":       {deleteFile("link"), "NonRegularFile"},
		"a declared object":                   {createFile("s.yaml", strings.Replace(object, "ConfigMap", "Secret", 1)), "Secret"},
		"the namespace the deploy path gives": {createFile("install/c.yaml", object), "KaddieNamespace"},
	} {
		_, e := r.proposeGit("app", tip, "", tc.edit)
		if e == nil || e.Reason != api.ReasonRiskExplanationRequired || !strings.Contains(e.Message, tc.reason+" (edit 0") {
			t.Errorf("%s: %v, want RiskExplanationRequired naming %s", name, e, tc.reason)
			continue
		}
		r.wantNothingCreated()
		pc := r.mustProposeGit(tip, tc.reason+": it can't be avoided.", tc.edit)
		if pc.HighRiskReason != tc.reason || !strings.Contains(pc.Message, "flagged high risk") {
			t.Errorf("%s: created as %+v, want it flagged %s", name, pc, tc.reason)
		}
		if err := r.c.DeleteAllOf(context.Background(), &v1alpha1.SREProposal{}, client.InNamespace(ns)); err != nil {
			t.Fatal(err)
		}
	}
	if pc := r.mustProposeGit(tip, "", createFile("elsewhere/c.yaml", object)); pc.HighRiskReason != "" {
		t.Errorf("a file no deploy path consumes is flagged %s", pc.HighRiskReason)
	}
}

func TestProposeGit_Duplicates(t *testing.T) {
	host := githost.New(t)
	repo := host.Repo(t, "app.git")
	tip := repo.Commit("values.yaml", values).String()
	first, second := editFile("values.yaml", "replicas: 3", "replicas: 6"), createFile("b.yaml", "b: 1\n")
	approved := &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseReadyForPR, ActedBy: "alice@example.com"}

	for name, tc := range map[string]struct {
		status v1alpha1.SREProposalStatus
		// state is the state named in the refusal, or "" when the edits are
		// accepted again.
		state string
	}{
		"open":             {v1alpha1.SREProposalStatus{}, "Open"},
		"dismissed":        {v1alpha1.SREProposalStatus{Approval: &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseDismissed, ActedBy: "alice@example.com"}}, "Dismissed"},
		"reviewer-closed":  {v1alpha1.SREProposalStatus{Approval: approved, PR: &v1alpha1.PRStatus{State: v1alpha1.PRStateClosed, ClosedReason: "ClosedByReviewer"}}, "ReviewerClosed"},
		"closed by kaddie": {v1alpha1.SREProposalStatus{Approval: approved, PR: &v1alpha1.PRStatus{State: v1alpha1.PRStateClosed, ClosedReason: "Halted"}}, ""},
		"push failed":      {v1alpha1.SREProposalStatus{Approval: approved, PushFailure: &v1alpha1.PushFailure{Reason: "TreeMismatch"}}, ""},
	} {
		r := newGitRig(t, host)
		pc := r.mustProposeGit(tip, "", first, second)
		p := r.stored()[0]
		p.Status = tc.status
		if err := r.c.Update(context.Background(), &p); err != nil {
			t.Fatal(err)
		}
		_, e := r.proposeGit("app", tip, "", second, first)
		if tc.state == "" {
			if e != nil {
				t.Errorf("%s: %v, want the edits accepted again", name, e)
			}
			continue
		}
		if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != pc.Name || e.Details["state"] != tc.state {
			t.Errorf("%s: %v, want Duplicate of %s, %s", name, e, pc.Name, tc.state)
		}
	}

	r := newGitRig(t, host)
	r.mustProposeGit(tip, "", first)
	moved := repo.Commit("other.yaml", "a: 1\n").String()
	if _, e := r.proposeGit("app", moved, "", first); e != nil {
		t.Errorf("the same edits on a newer tip: %v", e)
	}
}

func TestGetProposal_GitShowsTheOutcomeBeforeTheEdits(t *testing.T) {
	content := "a: 1\n"
	rendered := true
	p := &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{Name: "proposal-git", Namespace: ns},
		Spec: v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeGit, Justification: "j", Git: &v1alpha1.GitProposal{
			Repository: "app", BaseSHA: strings.Repeat("a", 40), Edits: []v1alpha1.GitEdit{createFile("a.yaml", content)}}},
		Status: v1alpha1.SREProposalStatus{
			Render: &v1alpha1.RenderStatus{
				Phase: "Rendered",
				DeployPaths: []v1alpha1.RenderedDeployPath{
					{Name: "api", Tool: "Helm", Namespace: "payments", Rendered: &rendered, RequestIndexes: []int64{0, 1}},
					{Name: "web", Tool: "Plain", Reason: "hunter2"},
				},
				Requests: []v1alpha1.RenderedRequest{{RequestFields: v1alpha1.RequestFields{Body: "rendered-body"}}, {}},
			},
			Approval:    &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseReadyForPR, ActedBy: "alice@example.com"},
			PushFailure: &v1alpha1.PushFailure{Reason: "TreeMismatch"},
		},
	}
	r := newRig(t, withObjects(p))
	res, e := r.call("get_proposal", `{"name":"proposal-git"}`)
	if e != nil {
		t.Fatal(e)
	}
	var out struct {
		Outcome string
		Status  struct {
			Render struct {
				Phase       string
				DeployPaths []struct {
					Name     string
					Reason   string
					Requests *int
				}
			}
			Approval    v1alpha1.ApprovalStatus
			PushFailure v1alpha1.PushFailure
		}
		Proposal struct{ Spec v1alpha1.SREProposalSpec }
	}
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatal(err)
	}
	paths := out.Status.Render.DeployPaths
	if out.Outcome != "PushFailed" || out.Status.Render.Phase != "Rendered" || out.Status.Approval.Phase != "ReadyForPR" ||
		out.Status.PushFailure.Reason != "TreeMismatch" || len(paths) != 2 || paths[0].Requests == nil || *paths[0].Requests != 2 ||
		paths[1].Requests == nil || *paths[1].Requests != 0 || paths[1].Reason != "<redacted:x:00000000>" {
		t.Errorf("result = %s", res.Content)
	}
	if strings.Contains(res.Content, "rendered-body") {
		t.Error("the rendered requests are returned")
	}
	if *out.Proposal.Spec.Git.Edits[0].Content != content || strings.Index(res.Content, "TreeMismatch") > strings.Index(res.Content, `"edits"`) {
		t.Errorf("the status doesn't come before the edits: %s", res.Content)
	}
}

func TestProposeGit_InputSchema(t *testing.T) {
	cat, err := catalog.New(propose.Tools(newRig(t).d), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := cat.Entry("propose_git")
	valid := `{"repository":"app","baseSHA":"` + strings.Repeat("a", 40) + `","justification":"j","edits":[{"path":"a","operation":"Delete"}]}`
	if err := entry.Schema.Validate(json.RawMessage(valid), 0); err != nil {
		t.Errorf("a valid call: %v", err)
	}
	for name, change := range map[string][2]string{
		"a branch name for a base": {strings.Repeat("a", 40), "main"},
		"an unknown operation":     {"Delete", "Move"},
		"a session of its own":     {`"justification"`, `"sessionId":"s","justification"`},
	} {
		if err := entry.Schema.Validate(json.RawMessage(strings.Replace(valid, change[0], change[1], 1)), 0); err == nil {
			t.Errorf("%s is accepted", name)
		}
	}
	for _, path := range []string{".github/**", "CODEOWNERS"} {
		if !slices.Contains(strings.FieldsFunc(entry.Def.Description, func(r rune) bool { return r == ' ' || r == ',' }), path) {
			t.Errorf("the description doesn't name the high-risk path %s", path)
		}
	}
}
