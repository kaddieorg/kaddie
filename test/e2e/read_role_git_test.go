//go:build e2e

package e2e

import (
	"io/fs"
	"os"
	"slices"
	"strings"
	"testing"
	"time"

	authorizationv1 "k8s.io/api/authorization/v1"
	rbacv1 "k8s.io/api/rbac/v1"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
)

// TestT48_GT33_AReadRoleInGitIsExtendedThroughGit registers a repository that
// holds this chart, and marks kaddie-agent-read as Flux does.
func TestT48_GT33_AReadRoleInGitIsExtendedThroughGit(t *testing.T) {
	const (
		repo    = "install"
		chart   = "charts/kaddie"
		values  = chart + "/install.yaml"
		helpers = chart + "/templates/_rbac_rules.tpl"
		none    = "extraResources: []"
		certs   = "extraResources: [{group: cert-manager.io, resource: certificates}]"
		secrets = `extraResources: [{group: "", resource: secrets}]`
	)
	files := []gitFile{newFile(values, "tls: {mode: existing}\nagentRead:\n  "+none+"\n")}
	tree := os.DirFS(chartPath())
	if err := fs.WalkDir(tree, ".", func(name string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() {
			return err
		}
		content, err := fs.ReadFile(tree, name)
		files = append(files, newFile(chart+"/"+name, string(content)))
		return err
	}); err != nil {
		t.Fatal(err)
	}

	g := startGitea(t)
	base := g.repository(t, repo, files...)
	g.token = g.bot(t, repo)
	g.giveCredentials(t)
	st := installUIStack(t, stackOption{helm: gitAdapterValues(t, g), rollouts: []string{gitAdapter}})
	registerRepositories(t, g.entry(repo, v1.DeployPath{Name: "kaddie", Path: chart, Tool: "Helm", Namespace: systemNamespace,
		ExtraArgs: []string{"--name-template=" + releaseName, "--values=install.yaml"}}))
	t.Cleanup(func() { resetAgentRead(t) })
	kubectl(t, "label", "clusterrole", proposal.AgentReadRole, "helm.toolkit.fluxcd.io/name="+releaseName, "helm.toolkit.fluxcd.io/namespace=flux-system")

	tools := &repoTools{toolsCaller: newToolsCaller(t, st.caPEM)}
	reviewer, _ := st.viewerToken(t, "e2e-read-role",
		rbacv1.PolicyRule{APIGroups: []string{"kaddie.org"}, Resources: []string{"sreproposals", "sreconfigs"}, Verbs: []string{"get", "list"}},
		rbacv1.PolicyRule{APIGroups: []string{"kaddie.org"}, Resources: []string{"sreproposals/status"}, Verbs: []string{"update"}})

	t.Run("propose_read is refused", func(t *testing.T) {
		if !can(t, saClientset(t, "kaddie-tools"), authorizationv1.ResourceAttributes{Verb: "get", Group: rbacv1.GroupName, Resource: "clusterroles", Name: proposal.AgentReadRole}) {
			t.Skip("NOT TESTED: kaddie-tools needs get on the ClusterRole " + proposal.AgentReadRole + " to see its reconciler, and the chart doesn't grant it")
		}
		before := len(proposalsOf(t, func(v1.SREProposal) bool { return true }))
		_, e := tools.try(t, "propose_read", map[string]any{"group": "cert-manager.io", "resource": "certificates", "justification": "e2e: a certificate expired"})
		if e == nil || e.Reason != api.ReasonReconcilerManaged || !strings.Contains(e.Message, "agentRead.extraResources") {
			t.Errorf("propose_read: %v, want ReconcilerManaged naming the chart's value", e)
		}
		if after := len(proposalsOf(t, func(v1.SREProposal) bool { return true })); after != before {
			t.Errorf("%d proposals, want %d", after, before)
		}
	})

	t.Run("the entry in git renders to a patch that the rule allows", func(t *testing.T) {
		name := createdBy(t, tools.must(t, "propose_git", map[string]any{"repository": repo, "baseSHA": base,
			"edits": []v1.GitEdit{fileEdit(values, none, certs)}, "justification": "e2e: a certificate expired"}))
		p := storedProposal(t, name)
		got := waitRender(t, p)
		expectRender(t, got, v1.RenderPhaseRendered, "")
		if len(got.Requests) != 1 || got.Requests[0].Verb != v1.RequestVerbPatch || got.Requests[0].Resource != "clusterroles" || got.Requests[0].Name != proposal.AgentReadRole {
			t.Fatalf("requests %+v, want one patch of %s", got.Requests, proposal.AgentReadRole)
		}
		pv := st.preview(t, reviewer, name)
		if pv.HighRisk {
			t.Fatalf("high risk for %+v", pv.Reasons)
		}
		approval := approvalOf(pv, false)
		approval.ConfirmLiveDiffers = true
		if resp := st.approve(t, reviewer, approval, name); resp.Result != uiexec.ResultApproved {
			t.Fatalf("approve = %+v", resp)
		}
		if s := waitPushed(t, p, 2*time.Minute); s.PR == nil || s.PR.State != v1.PRStateOpen {
			t.Errorf("status.pr %+v, status.pushFailure %+v", s.PR, s.PushFailure)
		}
	})

	t.Run("a chart that would grant Secrets is flagged", func(t *testing.T) {
		refused := waitRender(t, proposeEdits(t, repo, base, fileEdit(values, none, secrets)))
		if refused.Phase != v1.RenderPhaseUnrenderable || !strings.Contains(refused.DeployPaths[0].Reason, "read-role rule") {
			t.Errorf("Secrets in the values: %+v, want the chart to refuse", refused)
		}
		p := proposeEdits(t, repo, base, fileEdit(values, none, secrets), fileEdit(helpers, `(list "secrets" `, `(list `))
		expectRender(t, waitRender(t, p), v1.RenderPhaseRendered, "")
		pv := st.preview(t, reviewer, p.Name)
		if !pv.HighRisk || !slices.ContainsFunc(pv.Reasons, func(f uiexec.StaticFinding) bool { return f.Reason == proposal.ReadRoleRule }) {
			t.Errorf("highRisk %v, reasons %+v, want %s", pv.HighRisk, pv.Reasons, proposal.ReadRoleRule)
		}
	})
}
