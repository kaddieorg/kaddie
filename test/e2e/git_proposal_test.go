//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/http"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"testing"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
)

func fileCreate(path, content string) v1.GitEdit {
	return v1.GitEdit{Path: path, Operation: v1.EditOperationCreate, Content: &content}
}

func fileEdit(path, oldText, newText string) v1.GitEdit {
	return v1.GitEdit{Path: path, Operation: v1.EditOperationEdit, OldText: &oldText, NewText: &newText}
}

// TestGT7_APIServerRejectsBrokenGitProposals creates each proposal straight
// against the API server, with no other component running.
func TestGT7_APIServerRejectsBrokenGitProposals(t *testing.T) {
	restoreChart(t)
	const free = 2
	installChart(t, "--set", "proposals.quota="+strconv.Itoa(len(existing(t))+free))
	waitQuotaCountsAll(t)

	const (
		fieldsRule = "an edit carries only the fields its operation uses"
		pathRule   = "path must be relative"
	)
	tooLong := strings.Repeat("x", 65537)
	var tooMany []v1.GitEdit
	for i := range 21 {
		tooMany = append(tooMany, fileCreate(fmt.Sprintf("%d.yaml", i), "a: 1\n"))
	}
	with := func(e v1.GitEdit, change func(*v1.GitEdit)) []v1.GitEdit {
		change(&e)
		return []v1.GitEdit{e}
	}
	create, edit, remove := fileCreate("a.yaml", "a: 1\n"), fileEdit("a.yaml", "a: 1", "a: 2"), v1.GitEdit{Path: "a.yaml", Operation: v1.EditOperationDelete}
	at := func(path string) []v1.GitEdit { return []v1.GitEdit{fileCreate(path, "a: 1\n")} }

	for name, tc := range map[string]struct {
		edits   []v1.GitEdit
		baseSHA string
		says    string
	}{
		"21 edits":               {edits: tooMany, says: "Too many"},
		"no edits":               {edits: []v1.GitEdit{}, says: "should have at least 1 items"},
		"an unknown operation":   {edits: with(create, func(e *v1.GitEdit) { e.Operation = "Rename" }), says: "Unsupported value"},
		"Create without content": {edits: with(create, func(e *v1.GitEdit) { e.Content = nil }), says: "Create requires content"},
		"Create with newText":    {edits: with(create, func(e *v1.GitEdit) { e.NewText = ptrOf("b") }), says: fieldsRule},
		"Edit without oldText":   {edits: with(edit, func(e *v1.GitEdit) { e.OldText = nil }), says: "Edit requires oldText and newText"},
		"Edit without newText":   {edits: with(edit, func(e *v1.GitEdit) { e.NewText = nil }), says: "Edit requires oldText and newText"},
		"Edit with content":      {edits: with(edit, func(e *v1.GitEdit) { e.Content = ptrOf("b") }), says: fieldsRule},
		"Delete with content":    {edits: with(remove, func(e *v1.GitEdit) { e.Content = ptrOf("b") }), says: fieldsRule},
		"content over 64 KiB":    {edits: with(create, func(e *v1.GitEdit) { e.Content = &tooLong }), says: "Too long"},
		"newText over 64 KiB":    {edits: with(edit, func(e *v1.GitEdit) { e.NewText = &tooLong }), says: "Too long"},
		"oldText over 64 KiB":    {edits: with(edit, func(e *v1.GitEdit) { e.OldText = &tooLong }), says: "Too long"},
		"a .. segment":           {edits: at("apps/../a.yaml"), says: pathRule},
		"a . segment":            {edits: at("./a.yaml"), says: pathRule},
		"an empty segment":       {edits: at("apps//a.yaml"), says: pathRule},
		"an absolute path":       {edits: at("/a.yaml"), says: pathRule},
		"a backslash":            {edits: at(`apps\a.yaml`), says: pathRule},
		"a control character":    {edits: at("a\x01.yaml"), says: pathRule},
		"duplicate paths":        {edits: []v1.GitEdit{create, edit}, says: "no two edits may target the same path"},
		"a short baseSHA":        {edits: []v1.GitEdit{create}, baseSHA: "3f9c2e1", says: "should match"},
		"a branch as baseSHA":    {edits: []v1.GitEdit{create}, baseSHA: "main", says: "should match"},
	} {
		t.Run(name, func(t *testing.T) {
			p := newGitProposal()
			p.Spec.Git.Edits = tc.edits
			if tc.baseSHA != "" {
				p.Spec.Git.BaseSHA = tc.baseSHA
			}
			err := admin.Create(ctx, p)
			if err == nil {
				deleteIfPresent(t, p)
			}
			if !apierrors.IsInvalid(err) || !strings.Contains(err.Error(), tc.says) {
				t.Errorf("create = %v, want it Invalid with %q", err, tc.says)
			}
		})
	}

	for range free {
		p := newGitProposal()
		if err := admin.Create(ctx, p); err != nil {
			t.Fatalf("a well-formed proposal within the quota: %v", err)
		}
		t.Cleanup(func() { deleteIfPresent(t, p) })
	}
	p := newGitProposal()
	err := admin.Create(ctx, p)
	if err == nil {
		deleteIfPresent(t, p)
	}
	if !apierrors.IsForbidden(err) || !strings.Contains(err.Error(), "exceeded quota") {
		t.Errorf("a create past the quota = %v, want a quota rejection", err)
	}
}

// gitProposals is a stack whose kaddie-tools and kaddie-ui see the registered
// repository infra.
type gitProposals struct {
	st       *uiStack
	tools    *repoTools
	operator string
	base     string
}

func installGitProposals(t *testing.T, files ...gitFile) *gitProposals {
	t.Helper()
	g := startGitea(t)
	base := g.repository(t, "infra", files...)
	g.giveCredentials(t)
	st := installUIStack(t)
	registerRepositories(t, g.entry("infra", v1.DeployPath{Name: "app", Path: ".", Tool: "Plain", Namespace: "payments"}))
	return &gitProposals{st: st, tools: &repoTools{toolsCaller: newToolsCaller(t, st.caPEM)}, operator: st.operatorToken(t), base: base}
}

func (g *gitProposals) args(repository, explanation string, edit v1.GitEdit) map[string]any {
	return map[string]any{"repository": repository, "baseSHA": g.base, "edits": []v1.GitEdit{edit},
		"justification": "e2e: the api needs it", "riskExplanation": explanation}
}

// needsExplanation checks that propose_git refuses the edit until a
// riskExplanation names reason, and then creates the proposal.
func (g *gitProposals) needsExplanation(t *testing.T, reason string, edit v1.GitEdit) *v1.SREProposal {
	t.Helper()
	_, e := g.tools.try(t, "propose_git", g.args("infra", "", edit))
	if e == nil || e.Reason != api.ReasonRiskExplanationRequired || !reflect.DeepEqual(e.Details["unaddressed"], []any{reason}) {
		t.Fatalf("without an explanation: %v, want RiskExplanationRequired for %s alone", e, reason)
	}
	content := g.tools.must(t, "propose_git", g.args("infra", reason+": the api can't be fixed without it.", edit))
	var created api.ProposalCreated
	if err := json.Unmarshal([]byte(content), &created); err != nil {
		t.Fatalf("%v\n%s", err, content)
	}
	t.Cleanup(func() {
		deleteIfPresent(t, &v1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: created.Name, Namespace: systemNamespace}})
	})
	if created.HighRiskReason != reason {
		t.Errorf("highRiskReason = %q, want %s", created.HighRiskReason, reason)
	}
	return storedProposal(t, created.Name)
}

// flagged checks that kaddie-ui flags the proposal for reason alone, in the
// list, in the detail and in the preview, which waits only for a render.
func (g *gitProposals) flagged(t *testing.T, name, reason string) []uiexec.StaticFinding {
	t.Helper()
	get := func(path string, out any) {
		t.Helper()
		code, b, _ := g.st.call(t, g.operator, http.MethodGet, path, nil)
		if err := json.Unmarshal(b, out); code != http.StatusOK || err != nil {
			t.Fatalf("GET %s: %d %v\n%s", path, code, err, b)
		}
	}
	var one uiexec.ProposalView
	get("/api/proposals/"+name, &one)
	var list uiexec.ProposalListResponse
	get("/api/proposals?limit=500", &list)
	i := slices.IndexFunc(list.Items, func(v uiexec.ProposalView) bool { return v.Proposal.Name == name })
	if i < 0 {
		t.Fatalf("the list has no %s", name)
	}
	if listed := list.Items[i]; listed.HighRisk != one.HighRisk || !reflect.DeepEqual(listed.Static, one.Static) {
		t.Errorf("the list says %v %+v, the detail %v %+v", listed.HighRisk, listed.Static, one.HighRisk, one.Static)
	}
	other := func(f uiexec.StaticFinding) bool {
		return string(f.Reason) != reason || f.Edit == nil || *f.Edit != 0 || f.Explanation == ""
	}
	if !one.HighRisk || len(one.Static) == 0 || slices.ContainsFunc(one.Static, other) {
		t.Errorf("%s: highRisk %v with %+v, want %s on edit 0", name, one.HighRisk, one.Static, reason)
	}
	if pv := g.st.preview(t, g.operator, name); !pv.HighRisk || !reflect.DeepEqual(pv.Static, one.Static) || !slices.Equal(reasonsOf(pv.CanAct), []string{uiexec.ReasonNotRendered}) {
		t.Errorf("preview: highRisk %v, findings %+v, refusals %+v, want the detail's findings and only that there is no render", pv.HighRisk, pv.Static, pv.CanAct)
	}
	return one.Static
}

// explainedAndFlagged also creates the edit directly, as kubectl does, and
// checks that kaddie-ui finds the same without kaddie-tools or an explanation.
func (g *gitProposals) explainedAndFlagged(t *testing.T, reason string, edit v1.GitEdit) []uiexec.StaticFinding {
	t.Helper()
	proposed := g.needsExplanation(t, reason, edit)
	findings := g.flagged(t, proposed.Name, reason)

	direct := newGitProposal()
	direct.Spec.Git = proposed.Spec.Git
	if err := admin.Create(ctx, direct); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteIfPresent(t, direct) })
	if got := g.flagged(t, direct.Name, reason); !reflect.DeepEqual(got, findings) {
		t.Errorf("created directly: %+v, through kaddie-tools: %+v", got, findings)
	}
	return findings
}

func TestGT7_PathAndTextRisksNeedAnExplanationAndAreFlagged(t *testing.T) {
	g := installGitProposals(t, newFile("app.yaml", "replicas: 2\n"))

	g.tools.refused(t, "propose_git", g.args("other", "UnregisteredRepository", fileCreate("b.yaml", "b: 1\n")), api.ReasonRepositoryNotRegistered)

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
		t.Run(name, func(t *testing.T) { g.explainedAndFlagged(t, tc.reason, tc.edit) })
	}
}

const e2eDeployment = "apiVersion: apps/v1\nkind: Deployment\nmetadata:\n  name: api\n  namespace: payments\nspec:\n  replicas: 3\n  template:\n    spec:\n      serviceAccountName: api\n      containers:\n        - name: api\n          image: api:1\n"

// TestGT9_DeclaredObjectsNeedAnExplanationAndAreFlagged has no
// kaddie-git-adapter. kaddie-ui has no base commit, so what an Edit changes in
// a manifest is flagged from the rendered requests, in
// TestGT9_GT39_GT41_UT29_UT30_ReviewOfARenderedGitProposal.
func TestGT9_DeclaredObjectsNeedAnExplanationAndAreFlagged(t *testing.T) {
	g := installGitProposals(t, newFile("api.yaml", e2eDeployment))
	object := func(apiVersion, kind string) v1.GitEdit {
		return fileCreate(strings.ToLower(kind)+".yaml", "apiVersion: "+apiVersion+"\nkind: "+kind+"\nmetadata:\n  name: x\n  namespace: payments\n")
	}
	for name, tc := range map[string]struct {
		reason proposal.Reason
		edit   v1.GitEdit
		fields []string
	}{
		"a ClusterRoleBinding":   {proposal.RBAC, object("rbac.authorization.k8s.io/v1", "ClusterRoleBinding"), nil},
		"a Secret":               {proposal.Secret, object("v1", "Secret"), nil},
		"an ExternalSecret":      {proposal.SecretDeliveryKind, object("external-secrets.io/v1", "ExternalSecret"), nil},
		"an Argo CD Application": {proposal.ReconcilerKind, object("argoproj.io/v1alpha1", "Application"), nil},
		"a Deployment": {proposal.WorkloadField, fileCreate("new.yaml", strings.Replace(e2eDeployment, "name: api", "name: new", 1)),
			[]string{"image", "serviceAccountName"}},
	} {
		t.Run(name, func(t *testing.T) {
			findings := g.explainedAndFlagged(t, string(tc.reason), tc.edit)
			if slices.ContainsFunc(findings, func(f uiexec.StaticFinding) bool { return f.Document == nil || *f.Document != 0 }) {
				t.Errorf("findings = %+v, want them on document 0", findings)
			}
			for _, field := range tc.fields {
				if !slices.ContainsFunc(findings, func(f uiexec.StaticFinding) bool { return strings.HasSuffix(f.Changed, field) }) {
					t.Errorf("findings = %+v, want one for %s", findings, field)
				}
			}
		})
	}
	for name, edit := range map[string]v1.GitEdit{
		"a changed image":              fileEdit("api.yaml", "image: api:1", "image: api:2"),
		"a changed serviceAccountName": fileEdit("api.yaml", "serviceAccountName: api", "serviceAccountName: admin"),
	} {
		t.Run(name, func(t *testing.T) { g.needsExplanation(t, string(proposal.WorkloadField), edit) })
	}
}
