//go:build e2e

package e2e

import (
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/session"
)

// TestUT29_UT30_GT39_GT40_GT41_ReviewOfAGitChangeInTheBrowser has the agent
// draft two changes in one session. People decide on them in the page, and
// kaddie-git-adapter opens the pull request on a real Gitea.
func TestUT29_UT30_GT39_GT40_GT41_ReviewOfAGitChangeInTheBrowser(t *testing.T) {
	const (
		repo   = "shop"
		values = "chart/values.yaml"
		tag    = `tag: "1.36"`
	)
	g := startGitea(t)
	base := g.repository(t, repo,
		newFile("chart/Chart.yaml", "apiVersion: v2\nname: shop\nversion: 0.1.0\n"),
		newFile(values, tag+"\n"),
		newFile("chart/templates/web.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web}\nspec:\n  replicas: 0\n  selector: {matchLabels: {app: web}}\n"+
			"  template:\n    metadata: {labels: {app: web}}\n    spec:\n      containers:\n        - {name: web, image: \"busybox:{{ .Values.tag }}\", args: [sleep, \"3600\"]}\n"))
	g.token = g.bot(t, repo)
	g.giveCredentials(t)
	st := installUIStack(t, stackOption{helm: gitAdapterValues(t, g), rollouts: []string{gitAdapter}})
	ns := uiNamespace(t, "e2e-git-browser")
	entry := g.entry(repo, v1.DeployPath{Name: "chart", Path: "chart", Tool: "Helm", Namespace: ns})
	registerRepositories(t, entry)

	labels := map[string]string{"app": "web"}
	if err := admin.Create(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns}, Spec: appsv1.DeploymentSpec{
		Replicas: ptrOf(int32(0)), Selector: &metav1.LabelSelector{MatchLabels: labels},
		Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{Containers: []corev1.Container{
			{Name: "web", Image: "busybox:1.36", Args: []string{"sleep", "3600", "--hotfix"}}}}}}}); err != nil {
		t.Fatal(err)
	}

	propose := func(callID, newTag string) mockStep {
		return callStep("Drafting a change.", use(callID, "propose_git", map[string]any{"repository": repo, "baseSHA": base,
			"edits": []v1.GitEdit{fileEdit(values, tag, newTag)}, "justification": "e2e: the image is old."}))
	}
	st.mock.push(t, propose("toolu_git_1", `tag: "1.37"`), propose("toolu_git_2", `tag: "1.38"`), textStep("Two changes wait for a person."))
	sid, _ := st.startSession(t, "Update the image of web.")
	view := st.waitRunEnded(t, sid, 3*time.Minute)
	var drafted []*v1.SREProposal
	for _, r := range view.of(session.TypeProposalCreated) {
		p := storedProposal(t, dataOf[session.ProposalCreatedData](t, r).Name)
		t.Cleanup(func() { deleteIfPresent(t, p) })
		drafted = append(drafted, p)
	}
	if len(drafted) != 2 {
		t.Fatalf("%d proposal_created records, want 2 (run: %+v)", len(drafted), view.Summary.LastRun)
	}
	for _, p := range drafted {
		expectRender(t, waitRender(t, p), v1.RenderPhaseRendered, "")
	}
	first, second := drafted[0], drafted[1]

	operatorName := oidcInfo.UsernamePrefix + operatorEmail
	// The pull request is the first in the repository.
	address, path := strings.TrimSuffix(entry.URL, ".git")+"/pulls/1", "/"+giteaUser+"/"+repo+"/pulls/1"
	browse := func(t *testing.T, name string, p *v1.SREProposal, on func(string), more map[string]string) {
		t.Helper()
		env := map[string]string{"session": sid, "proposal": p.Name, "object": ns + "/web", "address": address}
		for k, v := range more {
			env[k] = v
		}
		st.playwrightCase(t, "e2e/git.spec.ts", name, on, caseEnv(t, env))
	}

	t.Run("G1 UT29 UT30 a rendered change is reviewed, confirmed with its reasons and becomes a pull request", func(t *testing.T) {
		browse(t, "G1", first, func(string) {
			waitPushed(t, first, 2*time.Minute)
			s := storedProposal(t, first.Name).Status
			if a := s.Approval; a == nil || a.Phase != v1.ApprovalPhaseReadyForPR || a.ActedBy != operatorName || a.HeadTreeSHA != s.Render.HeadTreeSHA {
				t.Errorf("status.approval = %+v, want ReadyForPR by %s for %s", a, operatorName, s.Render.HeadTreeSHA)
			}
			if s.PR == nil || s.PR.State != v1.PRStateOpen || s.PR.URL != address {
				t.Fatalf("status.pr %+v, status.pushFailure %+v, want an open pull request at %s", s.PR, s.PushFailure, address)
			}
		}, nil)
	})

	t.Run("G2 the address of a pull request is a link only when it is an https page of the registered repository", func(t *testing.T) {
		if storedProposal(t, first.Name).Status.PR == nil {
			t.Fatal("the first change has no pull request")
		}
		addresses := map[string]string{"registered": "https://" + g.host + path, "elsewhere": "https://evil.example" + path}
		browse(t, "G2", first, func(name string) {
			p := storedProposal(t, first.Name)
			p.Status.PR.URL = addresses[strings.TrimPrefix(name, "address-")]
			if err := operator(t).Status().Update(ctx, p); err != nil {
				t.Fatal(err)
			}
		}, addresses)
	})

	t.Run("G3 UT30 someone who may not decide is offered no button, with the permission named", func(t *testing.T) {
		const viewer = "e2e-git-viewer@example.com"
		role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-e2e-git-viewer"}, Rules: []rbacv1.PolicyRule{
			{APIGroups: []string{"kaddie.org"}, Resources: []string{"sresessions", "sreproposals", "sreconfigs"}, Verbs: []string{"get", "list"}},
			{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, Verbs: []string{"get"}},
		}}
		// The issuer puts someone it doesn't know in no group.
		binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: role.Name},
			RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
			Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "User", Name: oidcInfo.UsernamePrefix + viewer}}}
		t.Cleanup(func() { deleteIfPresent(t, binding); deleteIfPresent(t, role) })
		apply(t, role)
		apply(t, binding)
		browse(t, "G3", second, nil, map[string]string{"viewer": viewer})
		if a := storedProposal(t, second.Name).Status.Approval; a != nil {
			t.Errorf("status.approval = %+v, want none", a)
		}
	})

	t.Run("G4 UT30 a change is dismissed from its card", func(t *testing.T) {
		browse(t, "G4", second, nil, nil)
		if s := storedProposal(t, second.Name).Status; s.Approval == nil || s.Approval.Phase != v1.ApprovalPhaseDismissed || s.Approval.ActedBy != operatorName || s.PR != nil {
			t.Errorf("status.approval = %+v, status.pr = %+v, want Dismissed by %s and no pull request", s.Approval, s.PR, operatorName)
		}
	})
}
