//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
)

// viewerToken signs in a viewer who may only do what rules say.
func (s *uiStack) viewerToken(t *testing.T, name string, rules ...rbacv1.PolicyRule) (token, username string) {
	t.Helper()
	role := &rbacv1.ClusterRole{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-" + name}, Rules: rules}
	binding := &rbacv1.ClusterRoleBinding{ObjectMeta: metav1.ObjectMeta{Name: "kaddie-" + name},
		RoleRef:  rbacv1.RoleRef{APIGroup: rbacv1.GroupName, Kind: "ClusterRole", Name: role.Name},
		Subjects: []rbacv1.Subject{{APIGroup: rbacv1.GroupName, Kind: "Group", Name: "oidc:" + name}}}
	t.Cleanup(func() { deleteIfPresent(t, binding); deleteIfPresent(t, role) })
	apply(t, role)
	apply(t, binding)
	email := name + "@example.com"
	return s.signIn(t, email, name).IDToken, oidcInfo.UsernamePrefix + email
}

func (s *uiStack) approve(t *testing.T, token string, req uiexec.ApproveRequest, name string) uiexec.ApproveResponse {
	t.Helper()
	code, b, _ := s.call(t, token, http.MethodPost, "/api/proposals/"+name+"/approve", req)
	var resp uiexec.ApproveResponse
	if err := json.Unmarshal(b, &resp); code != http.StatusOK || err != nil {
		t.Fatalf("approve %s: %d %v\n%s", name, code, err, b)
	}
	return resp
}

func approvalOf(pv uiexec.Preview, confirm bool) uiexec.ApproveRequest {
	return uiexec.ApproveRequest{UID: pv.UID, PreviewHash: pv.PreviewHash, HeadTreeSHA: pv.Git.Render.HeadTreeSHA, ConfirmHighRisk: confirm, ConfirmLiveDiffers: confirm}
}

// TestGT9_GT39_GT41_UT29_UT30_ReviewOfARenderedGitProposal renders proposals
// from Gitea and reviews them as viewers who can write none of the targets.
func TestGT9_GT39_GT41_UT29_UT30_ReviewOfARenderedGitProposal(t *testing.T) {
	g := startGitea(t)
	base := g.repository(t, "shop",
		newFile("chart/Chart.yaml", "apiVersion: v2\nname: shop\nversion: 0.1.0\n"),
		newFile("chart/values.yaml", "tag: \"1.36\"\nextra: false\n"),
		newFile("chart/templates/web.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: web}\nspec:\n  replicas: 0\n  selector: {matchLabels: {app: web}}\n"+
			"  template:\n    metadata: {labels: {app: web}}\n    spec:\n      containers:\n        - {name: web, image: \"busybox:{{ .Values.tag }}\", args: [sleep, \"3600\"]}\n"),
		newFile("chart/templates/extra.yaml", "{{ if .Values.extra }}\napiVersion: v1\nkind: ConfigMap\nmetadata: {name: extra}\ndata: {k: git}\n{{ end }}\n"),
		newFile("plain/api.yaml", "{apiVersion: apps/v1, kind: Deployment, metadata: {name: api}, spec: {template: {spec: {serviceAccountName: api}}}}\n"))
	g.giveCredentials(t)
	st := installUIStack(t, stackOption{helm: gitAdapterValues(t, g), rollouts: []string{gitAdapter}})
	ns := uiNamespace(t, "e2e-git-review")
	registerRepositories(t, g.entry("shop",
		v1.DeployPath{Name: "chart", Path: "chart", Tool: "Helm", Namespace: ns},
		v1.DeployPath{Name: "plain", Path: "plain", Tool: "Plain", Namespace: ns}))

	labels := map[string]string{"app": "web"}
	for _, live := range []func() error{
		func() error {
			return admin.Create(ctx, &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "web", Namespace: ns}, Spec: appsv1.DeploymentSpec{
				Replicas: ptrOf(int32(0)), Selector: &metav1.LabelSelector{MatchLabels: labels},
				Template: corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: labels}, Spec: corev1.PodSpec{Containers: []corev1.Container{
					{Name: "web", Image: "busybox:1.36", Args: []string{"sleep", "3600", "--hotfix"}}}}}}})
		},
		func() error {
			return admin.Create(ctx, &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "extra", Namespace: ns}, Data: map[string]string{"k": "live"}})
		},
	} {
		if err := live(); err != nil {
			t.Fatal(err)
		}
	}

	readable := []rbacv1.PolicyRule{
		{APIGroups: []string{"kaddie.org"}, Resources: []string{"sreproposals", "sreconfigs"}, Verbs: []string{"get", "list"}},
		{APIGroups: []string{""}, Resources: []string{"configmaps"}, Verbs: []string{"get"}},
		{APIGroups: []string{"apps"}, Resources: []string{"deployments"}, Verbs: []string{"get"}},
	}
	reader, readerName := st.viewerToken(t, "e2e-git-reader", readable...)
	reviewer, reviewerName := st.viewerToken(t, "e2e-git-reviewer", append(slices.Clone(readable),
		rbacv1.PolicyRule{APIGroups: []string{"kaddie.org"}, Resources: []string{"sreproposals/status"}, Verbs: []string{"update"}})...)

	values := proposeEdits(t, "shop", base, fileEdit("chart/values.yaml", "tag: \"1.36\"\nextra: false", "tag: \"1.37\"\nextra: true"))
	expectRender(t, waitRender(t, values), v1.RenderPhaseRendered, "")
	pv := st.preview(t, reviewer, values.Name)
	if pv.Git == nil || pv.Git.Render == nil || len(pv.Git.Requests) != 2 || len(pv.CanAct) != 0 || len(pv.Git.CanDismiss) != 0 {
		t.Fatalf("preview = %+v", pv)
	}

	flaggedField := func(pv uiexec.Preview, field string) bool {
		return pv.HighRisk && slices.ContainsFunc(pv.Reasons, func(f uiexec.StaticFinding) bool {
			return f.Reason == proposal.WorkloadField && f.Request >= 0 && f.Edit == nil && strings.HasSuffix(f.Field, field)
		})
	}
	t.Run("a values edit that renders to a new image is flagged", func(t *testing.T) {
		if !flaggedField(pv, "image") {
			t.Errorf("highRisk %v, reasons %+v", pv.HighRisk, pv.Reasons)
		}
	})
	t.Run("an edit of a manifest's serviceAccountName is flagged", func(t *testing.T) {
		p := proposeEdits(t, "shop", base, fileEdit("plain/api.yaml", "serviceAccountName: api", "serviceAccountName: admin"))
		expectRender(t, waitRender(t, p), v1.RenderPhaseRendered, "")
		got := st.preview(t, reviewer, p.Name)
		if !flaggedField(got, "serviceAccountName") || got.Git.Requests[0].Live.State != uiexec.LiveMissing {
			t.Errorf("highRisk %v, reasons %+v, requests %+v", got.HighRisk, got.Reasons, got.Git.Requests)
		}
	})
	t.Run("what differs in the cluster", func(t *testing.T) {
		for i, r := range pv.Git.Requests {
			switch pv.Git.Render.Requests[i].Name {
			case "web":
				if len(r.Live.LiveOnly) != 1 || r.Live.LiveOnly[0].List != "args" || r.Live.LiveOnly[0].Name != "--hotfix" {
					t.Errorf("web: %+v, want the argument --hotfix", r.Live)
				}
				const container = "spec.template.spec.containers[web]"
				if len(r.Diff) != 2 || r.Diff[0].Path != container+".args" || string(r.Diff[0].After) != `["sleep","3600"]` ||
					r.Diff[1].Path != container+".image" || string(r.Diff[1].Before) != `"busybox:1.36"` || string(r.Diff[1].After) != `"busybox:1.37"` {
					t.Errorf("web: diff %+v, want --hotfix removed and the new image", r.Diff)
				}
			case "extra":
				if r.Live.State != uiexec.LiveAlreadyExists {
					t.Errorf("extra: %+v, want AlreadyExists", r.Live)
				}
			}
		}
		if pv.Git.LiveDiffers != 2 {
			t.Errorf("liveDiffers = %d, want 2", pv.Git.LiveDiffers)
		}
	})
	t.Run("a viewer who can't update the status", func(t *testing.T) {
		got := st.preview(t, reader, values.Name)
		if len(got.Git.Requests) != 2 || !slices.Equal(reasonsOf(got.CanAct), []string{uiexec.ReasonNotPermitted}) || !slices.Equal(reasonsOf(got.Git.CanDismiss), []string{uiexec.ReasonNotPermitted}) {
			t.Errorf("canAct %+v, canDismiss %+v", got.CanAct, got.Git.CanDismiss)
		}
		if resp := st.approve(t, reader, approvalOf(got, true), values.Name); resp.Result != uiexec.ResultRefused || !slices.Equal(reasonsOf(resp.Refusals), []string{uiexec.ReasonNotPermitted}) {
			t.Errorf("approve = %+v", resp)
		}
		if resp := st.dismiss(t, reader, values.Name, got.UID); resp.Result != uiexec.ResultRefused {
			t.Errorf("dismiss = %+v", resp)
		}
	})
	t.Run("approve", func(t *testing.T) {
		if resp := st.approve(t, reviewer, approvalOf(pv, false), values.Name); resp.Result != uiexec.ResultRefused || storedProposal(t, values.Name).Status.Approval != nil {
			t.Fatalf("without the confirmations: %+v", resp)
		}
		if resp := st.approve(t, reviewer, approvalOf(pv, true), values.Name); resp.Result != uiexec.ResultApproved {
			t.Fatalf("approve = %+v", resp)
		}
		s := storedProposal(t, values.Name).Status
		if a := s.Approval; a == nil || a.Phase != v1.ApprovalPhaseReadyForPR || a.ActedBy != reviewerName || a.HeadTreeSHA != s.Render.HeadTreeSHA {
			t.Errorf("status.approval = %+v, want ReadyForPR by %s for %s", a, reviewerName, s.Render.HeadTreeSHA)
		}
	})
	t.Run("dismiss", func(t *testing.T) {
		p := proposeEdits(t, "shop", base, fileEdit("chart/values.yaml", "extra: false", "extra: true"))
		expectRender(t, waitRender(t, p), v1.RenderPhaseRendered, "")
		if resp := st.dismiss(t, reviewer, p.Name, string(p.UID)); resp.Result != uiexec.ResultDismissed {
			t.Fatalf("dismiss = %+v", resp)
		}
		if a := storedProposal(t, p.Name).Status.Approval; a == nil || a.Phase != v1.ApprovalPhaseDismissed || a.ActedBy != reviewerName {
			t.Errorf("status.approval = %+v", a)
		}
	})
	t.Run("the audit log", func(t *testing.T) {
		writes := auditEvents(t, func(e auditEvent) bool {
			return statusWritesTo(values.Name)(e) && strings.HasPrefix(e.UserAgent, "kaddie-ui/")
		}, 1)
		if len(writes) != 1 || writes[0].User.Username != reviewerName || writes[0].ImpersonatedUser != nil ||
			!strings.HasSuffix(writes[0].UserAgent, " kaddie-proposal/"+string(values.UID)) || writes[0].ResponseStatus.Code != http.StatusOK {
			t.Errorf("kaddie-ui's status writes = %+v, want the approval by %s", writes, reviewerName)
		}

		// The dry run of an Api proposal shows that the log would have one. The
		// log also holds those of earlier runs.
		control := createAPIProposal(t, v1.APIRequest{RequestFields: v1.RequestFields{Verb: "create", APIVersion: "v1", Resource: "configmaps", Namespace: ns, Body: cmBody(ns, "control", "1")}})
		st.preview(t, reviewer, control.Name)
		sent := auditEvents(t, func(e auditEvent) bool {
			return !e.RequestReceived.Before(values.CreationTimestamp.Time) && e.ObjectRef != nil && e.ObjectRef.Namespace == ns && isWrite(e.Verb) && (e.User.Username == reviewerName || e.User.Username == readerName)
		}, 1)
		if len(sent) != 1 || sent[0].Verb != "create" || !strings.Contains(sent[0].RequestURI, "dryRun=All") {
			t.Errorf("the viewers' writes in %s = %+v, want the Api proposal's dry run alone", ns, sent)
		}
	})
}
