//go:build envtest

package envtest

import (
	"encoding/json"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/app"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

// gitProposeRig is a running kaddie-tools whose SREConfig registers the
// repository infra on a fake git host.
type gitProposeRig struct {
	*proposeRig
	repo githost.Repo
}

func newGitProposeRig(t *testing.T, tag string) *gitProposeRig {
	t.Helper()
	deleteSREConfig(t)
	grantPropose(t)
	host := githost.New(t)
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, "127.0.0.1"), []byte(githost.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &gitProposeRig{repo: host.Repo(t, "infra.git")}
	r.proposeRig = &proposeRig{ids: api.IDs{Session: "ses-" + tag, Run: "run-" + tag}, toolsRig: newToolsRig(t, func(c *app.Config) {
		c.GitCredentialsDir, c.GitCredentialsSecret, c.GitCacheDir, c.GitCacheBytes = creds, "kaddie-git-credentials", t.TempDir(), 16<<20
		c.GitClient = func(u *url.URL) (*egress.Client, error) {
			return egress.New(egress.Config{URL: u, ClusterDomain: "cluster.local", CA: host.CA(), AllowLoopback: true})
		}
	})}
	t.Cleanup(func() {
		for _, p := range r.mine(t) {
			_ = k8s.Delete(ctx, &p)
		}
	})
	var cfg v1.SREConfig
	if err := k8s.Get(ctx, client.ObjectKey{Name: v1.SREConfigName}, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Spec.Repositories = []v1.Repository{{Name: "infra", URL: host.URL + "/infra.git", TargetBranch: "main"}}
	if err := k8s.Update(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
	return r
}

func fileCreate(path, content string) v1.GitEdit {
	return v1.GitEdit{Path: path, Operation: v1.EditOperationCreate, Content: &content}
}

func fileEdit(path, oldText, newText string) v1.GitEdit {
	return v1.GitEdit{Path: path, Operation: v1.EditOperationEdit, OldText: &oldText, NewText: &newText}
}

func (r *gitProposeRig) proposeGit(t *testing.T, repository, base, explanation string, edits ...v1.GitEdit) (api.ProposalCreated, *api.Error) {
	t.Helper()
	args, err := json.Marshal(map[string]any{
		"repository": repository, "baseSHA": base, "edits": edits, "justification": "the api needs it", "riskExplanation": explanation,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, e := r.call("propose_git", string(args))
	if e != nil {
		return api.ProposalCreated{}, e
	}
	var pc api.ProposalCreated
	if err := json.Unmarshal([]byte(res.Content), &pc); err != nil || res.ContentType != api.ContentTypeProposalCreated {
		t.Fatalf("not a ProposalCreated: %v, %s\n%s", err, res.ContentType, res.Content)
	}
	return pc, nil
}

func (r *gitProposeRig) stored(t *testing.T, name string) *v1.SREProposal {
	t.Helper()
	var p v1.SREProposal
	if err := k8s.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: name}, &p); err != nil {
		t.Fatal(err)
	}
	return &p
}

// setStatus writes a status as kaddie-ui and kaddie-git-adapter would.
func (r *gitProposeRig) setStatus(t *testing.T, name string, status v1.SREProposalStatus) {
	t.Helper()
	p := r.stored(t, name)
	p.Status = status
	if err := k8s.Status().Update(ctx, p); err != nil {
		t.Fatal(err)
	}
}

// needsExplanation fails unless the edit is refused without a riskExplanation
// and created, flagged, with one.
func (r *gitProposeRig) needsExplanation(t *testing.T, base, reason string, edit v1.GitEdit) {
	t.Helper()
	before := len(r.mine(t))
	_, e := r.proposeGit(t, "infra", base, "", edit)
	if e == nil || e.Reason != api.ReasonRiskExplanationRequired || !strings.Contains(e.Message, reason+" (edit 0") {
		t.Fatalf("without an explanation: %v, want RiskExplanationRequired naming %s", e, reason)
	}
	if n := len(r.mine(t)); n != before {
		t.Fatal("a proposal was created without an explanation")
	}
	explanation := reason + ": the api can't be fixed without it."
	pc, e := r.proposeGit(t, "infra", base, explanation, edit)
	if e != nil {
		t.Fatalf("with an explanation: %v", e)
	}
	if pc.HighRiskReason != reason || !strings.Contains(pc.Message, "flagged high risk") {
		t.Errorf("result = %+v, want it flagged %s", pc, reason)
	}
	if p := r.stored(t, pc.Name); p.Spec.RiskExplanation != explanation || p.Spec.Git.Edits[0].Path != edit.Path {
		t.Errorf("stored = %+v", p.Spec)
	}
}

const envtestDeployment = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: api\n  namespace: payments\nspec:\n  replicas: 3\n  template:\n    spec:\n      serviceAccountName: api\n      containers:\n        - name: api\n          image: api:1\n"

func TestGT7_ProposeGitNeedsAnExplanationForPathAndTextRisks(t *testing.T) {
	r := newGitProposeRig(t, "gt7")
	base := r.repo.Commit("a.yaml", "a: 1\n").String()

	if _, e := r.proposeGit(t, "other", base, "UnregisteredRepository", fileCreate("b.yaml", "b: 1\n")); e == nil || e.Reason != api.ReasonRepositoryNotRegistered {
		t.Errorf("an unregistered repository: %v", e)
	}
	if n := len(r.mine(t)); n != 0 {
		t.Errorf("%d proposals, want none", n)
	}
	for name, tc := range map[string]struct {
		reason string
		edit   v1.GitEdit
	}{
		"a path not in NFC":      {"NonCanonicalPath", fileCreate("cafe\u0301.yaml", "a: 1\n")},
		"a high-risk path":       {"HighRiskPath", fileCreate(".github/workflows/ci.yaml", "a: 1\n")},
		"a redacted placeholder": {"RedactedPlaceholder", fileCreate("dsn.yaml", "dsn: <redacted:uri-password:ab12cd34>\n")},
		"a bidi character":       {"InvisibleCharacter", fileCreate("bidi.yaml", "a: \"\u202Eb\"\n")},
		"an invisible character": {"InvisibleCharacter", fileCreate("zwsp.yaml", "a: b\u200Bc\n")},
		"invalid YAML":           {"InvalidYAML", fileCreate("bad.yaml", "a: [1\n")},
	} {
		t.Run(name, func(t *testing.T) { r.needsExplanation(t, base, tc.reason, tc.edit) })
	}
}

func TestGT9_ProposeGitNeedsAnExplanationForDeclaredObjects(t *testing.T) {
	r := newGitProposeRig(t, "gt9")
	base := r.repo.Commit("api.yaml", envtestDeployment).String()
	object := func(apiVersion, kind string) v1.GitEdit {
		return fileCreate(strings.ToLower(kind)+".yaml", "apiVersion: "+apiVersion+"\nkind: "+kind+"\nmetadata:\n  name: x\n  namespace: payments\n")
	}
	for name, tc := range map[string]struct {
		reason string
		edit   v1.GitEdit
	}{
		"a ClusterRoleBinding":         {"RBAC", object("rbac.authorization.k8s.io/v1", "ClusterRoleBinding")},
		"a Secret":                     {"Secret", object("v1", "Secret")},
		"an ExternalSecret":            {"SecretDeliveryKind", object("external-secrets.io/v1", "ExternalSecret")},
		"an Argo CD Application":       {"ReconcilerKind", object("argoproj.io/v1alpha1", "Application")},
		"a changed image":              {"WorkloadField", fileEdit("api.yaml", "image: api:1", "image: api:2")},
		"a changed serviceAccountName": {"WorkloadField", fileEdit("api.yaml", "serviceAccountName: api", "serviceAccountName: admin")},
	} {
		t.Run(name, func(t *testing.T) { r.needsExplanation(t, base, tc.reason, tc.edit) })
	}

	pc, e := r.proposeGit(t, "infra", base, "", fileEdit("api.yaml", "replicas: 3", "replicas: 6"))
	if e != nil || pc.HighRiskReason != "" {
		t.Errorf("more replicas: %+v, %v, want no flag", pc, e)
	}
}

func TestGT13_ProposeGitRefusesEditsThatDontApplyToTheTip(t *testing.T) {
	r := newGitProposeRig(t, "gt13")
	old := r.repo.Commit("a.yaml", "a: 1\nb: 1\n").String()
	edit := fileEdit("a.yaml", "a: 1", "a: 2")
	if _, e := r.proposeGit(t, "infra", old, "", fileEdit("a.yaml", "c: 1", "c: 2")); e == nil || e.Reason != api.ReasonEditsDontApply || e.Details["check"] != "NoMatch" {
		t.Errorf("no match: %v", e)
	}
	if _, e := r.proposeGit(t, "infra", old, "", fileEdit("a.yaml", ": 1", ": 2")); e == nil || e.Reason != api.ReasonEditsDontApply || e.Details["check"] != "SeveralMatches" {
		t.Errorf("several matches: %v", e)
	}

	tip := r.repo.Commit("crlf.yaml", "x: 1\r\ny: 1\r\n").String()
	if pc, e := r.proposeGit(t, "infra", tip, "", edit); e != nil {
		t.Errorf("at the new tip: %+v, %v", pc, e)
	}
	_, e := r.proposeGit(t, "infra", old, "", edit)
	if e == nil || e.Reason != api.ReasonEditsDontApply || e.Details["tipSHA"] != tip || !strings.Contains(e.Message, tip) {
		t.Errorf("a base behind the tip: %v, want EditsDontApply naming %s", e, tip)
	}
	if _, e := r.proposeGit(t, "infra", tip, "", fileEdit("crlf.yaml", "x: 1\r\n", "x: 2\r\n")); e != nil {
		t.Errorf("a file with CRLF line endings: %v", e)
	}
	if n := len(r.mine(t)); n != 2 {
		t.Errorf("%d proposals, want 2", n)
	}
}

func TestGT15_ProposeGitNeedsAnExplanationForContentOverTheParserLimits(t *testing.T) {
	r := newGitProposeRig(t, "gt15")
	base := r.repo.Commit("a.yaml", "a: 1\n").String()
	bomb := "a0: &a0 [x, x, x, x, x, x, x, x, x, x]\n"
	for i := 1; i < 10; i++ {
		prev, this := string(rune('0'+i-1)), string(rune('0'+i))
		bomb += "a" + this + ": &a" + this + " [" + strings.TrimSuffix(strings.Repeat("*a"+prev+", ", 10), ", ") + "]\n"
	}
	r.needsExplanation(t, base, "ParserLimit", fileCreate("bomb.yaml", bomb))
	r.needsExplanation(t, base, "ParserLimit", fileCreate("deep.yaml", strings.Repeat("[", 10000)+strings.Repeat("]", 10000)))
}

func TestProposeGit_DuplicatesAndGetProposal(t *testing.T) {
	r := newGitProposeRig(t, "gitdup")
	base := r.repo.Commit("a.yaml", "a: 1\n").String()
	edit := fileEdit("a.yaml", "a: 1", "a: 2")
	tree := strings.Repeat("e2", 20)
	number := int64(123)
	rendered := &v1.RenderStatus{Phase: "Rendered", HeadTreeSHA: tree, DeployPaths: []v1.RenderedDeployPath{{Name: "api-prod", Tool: "Plain", Namespace: "payments", RequestIndexes: []int64{0}}},
		Requests: []v1.RenderedRequest{{RequestFields: v1.RequestFields{Verb: "delete", APIVersion: "v1", Resource: "configmaps", Namespace: "payments", Name: "rendered-name"}}}}
	approved := &v1.ApprovalStatus{Phase: v1.ApprovalPhaseReadyForPR, ActedBy: "alice@example.com", HeadTreeSHA: tree}
	dismissed := &v1.ApprovalStatus{Phase: v1.ApprovalPhaseDismissed, ActedBy: "alice@example.com"}
	editIndex := int64(0)

	type view struct {
		Outcome string `json:"outcome"`
		Status  struct {
			Render *struct {
				Phase, Reason string
				DeployPaths   []struct {
					Name     string
					Requests int
				}
			}
			Approval    *v1.ApprovalStatus
			PR          *v1.PRStatus
			PushFailure *v1.PushFailure
		} `json:"status"`
	}
	get := func(name string) view {
		t.Helper()
		content := r.mustCall(t, "get_proposal", `{"name":"`+name+`"}`).Content
		if strings.Contains(content, "rendered-name") {
			t.Errorf("get_proposal returns the rendered requests: %s", content)
		}
		var v view
		if err := json.Unmarshal([]byte(content), &v); err != nil {
			t.Fatalf("%v\n%s", err, content)
		}
		return v
	}
	create := func(what string) string {
		t.Helper()
		pc, e := r.proposeGit(t, "infra", base, "", edit)
		if e != nil {
			t.Fatalf("%s: %v", what, e)
		}
		return pc.Name
	}
	duplicateOf := func(name, state string) {
		t.Helper()
		_, e := r.proposeGit(t, "infra", base, "", edit)
		if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != name || e.Details["state"] != state {
			t.Errorf("identical edits: %v, want Duplicate of %s, %s", e, name, state)
		}
	}

	first := create("the first proposal")
	duplicateOf(first, "Open")
	if v := get(first); v.Outcome != "Open" || v.Status.Render != nil || v.Status.Approval != nil || v.Status.PR != nil || v.Status.PushFailure != nil {
		t.Errorf("a new proposal: %+v", v)
	}

	r.setStatus(t, first, v1.SREProposalStatus{Render: &v1.RenderStatus{Phase: "Failed", Reason: "UnconsumedPath"}})
	if v := get(first); v.Outcome != "Open" || v.Status.Render == nil || v.Status.Render.Phase != "Failed" || v.Status.Render.Reason != "UnconsumedPath" {
		t.Errorf("a failed render: %+v", v)
	}
	duplicateOf(first, "Open")

	r.setStatus(t, first, v1.SREProposalStatus{Render: rendered, Approval: approved, PushFailure: &v1.PushFailure{
		Reason: "EditsDontApply", Details: []v1.PushFailureDetail{{Edit: &editIndex, Check: "NoMatch"}}}})
	v := get(first)
	if v.Outcome != "PushFailed" || v.Status.Approval == nil || v.Status.Approval.Phase != v1.ApprovalPhaseReadyForPR || v.Status.Approval.HeadTreeSHA != tree || v.Status.PR != nil {
		t.Errorf("a failed push: %+v", v)
	}
	if f := v.Status.PushFailure; f == nil || f.Reason != "EditsDontApply" || len(f.Details) != 1 || f.Details[0].Check != "NoMatch" {
		t.Errorf("push failure = %+v", f)
	}
	if rd := v.Status.Render; rd == nil || rd.Phase != "Rendered" || len(rd.DeployPaths) != 1 || rd.DeployPaths[0].Name != "api-prod" || rd.DeployPaths[0].Requests != 1 {
		t.Errorf("render = %+v", rd)
	}

	second := create("identical edits after a push failure")
	r.setStatus(t, second, v1.SREProposalStatus{Render: rendered, Approval: approved, PR: &v1.PRStatus{
		URL: "https://git.example.com/org/infra/pull/123", Number: &number, State: v1.PRStateClosed, ClosedReason: "ClosedByReviewer"}})
	if v := get(second); v.Outcome != "ReviewerClosed" || v.Status.PR == nil || v.Status.PR.State != v1.PRStateClosed || *v.Status.PR.Number != number {
		t.Errorf("a closed pull request: %+v", v)
	}
	duplicateOf(second, "ReviewerClosed")

	edit = fileEdit("a.yaml", "a: 1", "a: 3")
	third := create("other edits")
	r.setStatus(t, third, v1.SREProposalStatus{Approval: dismissed})
	if v := get(third); v.Outcome != "Dismissed" || v.Status.Approval == nil || v.Status.Approval.ActedBy != "alice@example.com" {
		t.Errorf("a dismissed proposal: %+v", v)
	}
	duplicateOf(third, "Dismissed")
}
