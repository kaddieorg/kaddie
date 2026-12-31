//go:build envtest

package envtest

import (
	"encoding/json"
	"net/http"
	"reflect"
	"slices"
	"strings"
	"testing"

	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/intstr"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
)

const (
	renderedTree   = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	rerenderedTree = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
)

// reviewerRules let a viewer decide on a Git proposal and read its targets,
// and write none of them.
func reviewerRules() []rbacv1.PolicyRule {
	return []rbacv1.PolicyRule{
		rule("kaddie.org", []string{"get", "list"}, "sreproposals"),
		rule("kaddie.org", []string{"update"}, "sreproposals/status"),
		rule("kaddie.org", []string{"get"}, "sreconfigs"),
		rule("", []string{"get"}, "configmaps"),
		rule("apps", []string{"get"}, "deployments"),
	}
}

func writeRender(t *testing.T, name, tree string, requests ...v1.APIRequest) {
	t.Helper()
	p := getProposal(t, name)
	p.Status.Render = &v1.RenderStatus{Phase: v1.RenderPhaseRendered, HeadTreeSHA: tree, RendererVersion: "test"}
	for _, r := range requests {
		p.Status.Render.Requests = append(p.Status.Render.Requests, v1.RenderedRequest(r))
	}
	if err := k8s.Status().Update(ctx, p); err != nil {
		t.Fatal(err)
	}
}

func renderedProposal(t *testing.T, requests ...v1.APIRequest) *v1.SREProposal {
	t.Helper()
	p := gitProposal(createEdit("values.yaml", "a: 1\n"))
	if err := k8s.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = k8s.Delete(ctx, &v1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: p.Name, Namespace: systemNamespace}})
	})
	writeRender(t, p.Name, renderedTree, requests...)
	return p
}

func (r *uiRig) approve(t *testing.T, token string, pv uiexec.Preview, confirm bool) uiexec.ApproveResponse {
	t.Helper()
	status, b := r.call(t, token, "/api/proposals/"+pv.Name+"/approve", uiexec.ApproveRequest{UID: pv.UID, PreviewHash: pv.PreviewHash,
		HeadTreeSHA: pv.Git.Render.HeadTreeSHA, ConfirmHighRisk: confirm, ConfirmLiveDiffers: confirm})
	var resp uiexec.ApproveResponse
	if err := json.Unmarshal(b, &resp); err != nil || status != http.StatusOK {
		t.Fatalf("approve: status %d: %s", status, b)
	}
	return resp
}

func TestGT39_GT41_UT29_UT30_AViewerWithoutWriteAccessReviewsAndApproves(t *testing.T) {
	rig := newUIRig(t, "git-review", nil)
	token, user := uiOperator(t, "git-review", reviewerRules()...)
	mustCreateCM(t, rig.ns, "live", "1")
	deployment := labelledDeployment("api", rig.ns, "git-review", "example.com/api:1", 1)
	deployment.Spec.Template.Spec.Containers[0].Args = []string{"--hotfix"}
	if err := k8s.Create(ctx, deployment); err != nil {
		t.Fatal(err)
	}
	image := v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "apps/v1", Resource: "deployments", Namespace: rig.ns, Name: "api",
		PatchType: v1.PatchTypeMergePatch, Body: `{"spec":{"template":{"spec":{"containers":[{"name":"c","image":"example.com/api:2","args":["--verbose"]}]}}}}`}}
	named := cmCreate(rig.ns, "live", "2")
	named.Name = "live"
	requests := []v1.APIRequest{image, named, cmPatch(rig.ns, "gone", "2"), cmPatch(rig.ns, "live", "2")}
	p := renderedProposal(t, requests...)
	resourceVersion := getProposal(t, p.Name).ResourceVersion

	mark := rig.rec.mark()
	pv := rig.preview(t, token, p.Name)
	for _, c := range rig.rec.since(mark) {
		if c.dryRun() || c.liveWrite() {
			t.Errorf("the preview sent %s", c)
		}
	}
	if len(pv.CanAct) != 0 || !pv.HighRisk || pv.Git == nil || len(pv.Git.Requests) != len(requests) || len(pv.Requests) != 0 {
		t.Fatalf("preview = %+v", pv)
	}
	if got := getProposal(t, p.Name).ResourceVersion; got != resourceVersion {
		t.Errorf("the preview changed the proposal from %s to %s", resourceVersion, got)
	}

	// The one other finding is that no repository is registered.
	api := rig.preview(t, token, createProposal(t, requests...).Name)
	if len(pv.Static) < 2 || pv.Static[0].Reason != "UnregisteredRepository" || !reflect.DeepEqual(pv.Static[1:], api.Static) {
		t.Errorf("static findings %+v, of an equivalent Api proposal %+v", pv.Static, api.Static)
	}
	if got := rig.execute(t, token, p.Name, confirmed(pv, true)); got.Result != uiexec.ResultRefused || !slices.Equal(reasonsOf(got.Refusals), []string{uiexec.ReasonGitProposal}) {
		t.Errorf("execute = %+v", got)
	}

	live := func(i int) uiexec.LiveComparison { return pv.Git.Requests[i].Live }
	if got := live(0).LiveOnly; len(got) != 1 || got[0].List != "args" || got[0].Name != "--hotfix" {
		t.Errorf("entries only the cluster has: %+v, want the argument --hotfix", got)
	}
	if live(1).State != uiexec.LiveAlreadyExists || live(2).State != uiexec.LiveMissing || live(3).Differs() || pv.Git.LiveDiffers != 3 {
		t.Errorf("live comparisons %+v, %+v, %+v, %d differ", live(1), live(2), live(3), pv.Git.LiveDiffers)
	}

	if got := rig.approve(t, token, pv, false); got.Result != uiexec.ResultRefused || !slices.Equal(reasonsOf(got.Refusals), []string{uiexec.ReasonNeedsConfirmation, uiexec.ReasonNeedsLiveConfirmation}) {
		t.Errorf("unconfirmed = %+v", got)
	}
	mark = rig.rec.mark()
	if got := rig.approve(t, token, pv, true); got.Result != uiexec.ResultApproved {
		t.Fatalf("approve = %+v", got)
	}
	writes := slices.DeleteFunc(rig.rec.since(mark), func(c kubeCall) bool { return !c.liveWrite() && !c.dryRun() })
	if len(writes) != 1 || !writes[0].statusWrite() || !strings.HasSuffix(writes[0].UserAgent, "kaddie-proposal/"+pv.UID) || writes[0].Impersonating {
		t.Errorf("approving wrote %v, want status.approval alone", writes)
	}
	a := getProposal(t, p.Name).Status.Approval
	if a == nil || a.Phase != v1.ApprovalPhaseReadyForPR || a.ActedBy != user || a.HeadTreeSHA != renderedTree || a.ActedAt == nil {
		t.Errorf("status.approval = %+v, want ReadyForPR by %s for %s", a, user, renderedTree)
	}
}

func TestUT29_TheDiffLeavesOutWhatTheAPIServerDefaults(t *testing.T) {
	rig := newUIRig(t, "git-diff", nil)
	token, _ := uiOperator(t, "git-diff", reviewerRules()...)
	d := labelledDeployment("api", rig.ns, "", "example.com/api:1", 1)
	spec := &d.Spec.Template.Spec
	c := &spec.Containers[0]
	get := corev1.ProbeHandler{HTTPGet: &corev1.HTTPGetAction{Port: intstr.FromInt32(8080)}}
	c.Ports = []corev1.ContainerPort{{ContainerPort: 8080}}
	c.LivenessProbe, c.ReadinessProbe, c.StartupProbe = &corev1.Probe{ProbeHandler: get}, &corev1.Probe{ProbeHandler: get}, &corev1.Probe{ProbeHandler: get}
	c.Env = []corev1.EnvVar{
		{Name: "NODE", ValueFrom: &corev1.EnvVarSource{FieldRef: &corev1.ObjectFieldSelector{FieldPath: "spec.nodeName"}}},
		{Name: "CPU", ValueFrom: &corev1.EnvVarSource{ResourceFieldRef: &corev1.ResourceFieldSelector{Resource: "limits.cpu"}}},
	}
	spec.InitContainers = []corev1.Container{{Name: "init", Image: "example.com/init"}}
	named := corev1.LocalObjectReference{Name: "a"}
	spec.Volumes = []corev1.Volume{
		{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: named}}},
		{Name: "secret", VolumeSource: corev1.VolumeSource{Secret: &corev1.SecretVolumeSource{SecretName: "a"}}},
		{Name: "host", VolumeSource: corev1.VolumeSource{HostPath: &corev1.HostPathVolumeSource{Path: "/a"}}},
		{Name: "pod", VolumeSource: corev1.VolumeSource{DownwardAPI: &corev1.DownwardAPIVolumeSource{}}},
		{Name: "token", VolumeSource: corev1.VolumeSource{Projected: &corev1.ProjectedVolumeSource{Sources: []corev1.VolumeProjection{
			{ServiceAccountToken: &corev1.ServiceAccountTokenProjection{Path: "token"}}}}}},
	}
	inGit := d.DeepCopy().Spec.Template.Spec
	if err := k8s.Create(ctx, d); err != nil {
		t.Fatal(err)
	}
	inGit.Containers[0].Image = "example.com/api:2"
	lists, err := json.Marshal(map[string]any{"containers": inGit.Containers, "initContainers": inGit.InitContainers, "volumes": inGit.Volumes})
	if err != nil {
		t.Fatal(err)
	}
	p := renderedProposal(t, v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "apps/v1", Resource: "deployments", Namespace: rig.ns, Name: "api",
		PatchType: v1.PatchTypeMergePatch, Body: `{"spec":{"template":{"spec":` + string(lists) + `}}}`}})
	got := rig.preview(t, token, p.Name).Git.Requests[0].Diff
	if len(got) != 1 || got[0].Path != "spec.template.spec.containers[c].image" || string(got[0].Before) != `"example.com/api:1"` || string(got[0].After) != `"example.com/api:2"` {
		b, _ := json.Marshal(got)
		t.Errorf("diff = %s, want the image alone", b)
	}
}

func TestGT41_UT30_ApproveNeedsUpdateOnTheStatusAndTheEnabledMode(t *testing.T) {
	rig := newUIRig(t, "git-gate", nil)
	reader, _ := uiOperator(t, "git-reader", slices.DeleteFunc(reviewerRules(), func(r rbacv1.PolicyRule) bool { return r.Resources[0] == "sreproposals/status" })...)
	reviewer, _ := uiOperator(t, "git-gate", reviewerRules()...)
	p := renderedProposal(t)

	refused := func(t *testing.T, token, reason string) {
		t.Helper()
		pv := rig.preview(t, token, p.Name)
		if !slices.Equal(reasonsOf(pv.CanAct), []string{reason}) || !slices.Equal(reasonsOf(pv.Git.CanDismiss), []string{reason}) {
			t.Errorf("canAct %+v, canDismiss %+v, want %s", pv.CanAct, pv.Git.CanDismiss, reason)
		}
		if got := rig.approve(t, token, pv, true); got.Result != uiexec.ResultRefused || !slices.Equal(reasonsOf(got.Refusals), []string{reason}) {
			t.Errorf("approve = %+v, want %s", got, reason)
		}
		if status, got := rig.dismiss(t, token, p.Name, pv.UID); status != http.StatusOK || got.Result != uiexec.ResultRefused || !slices.Equal(reasonsOf(got.Refusals), []string{reason}) {
			t.Errorf("dismiss = %d %+v, want %s", status, got, reason)
		}
		if a := getProposal(t, p.Name).Status.Approval; a != nil {
			t.Errorf("a refused decision recorded %+v", a)
		}
	}
	t.Run("a viewer who can't update the status", func(t *testing.T) { refused(t, reader, uiexec.ReasonNotPermitted) })
	t.Run("ExecutionPaused", func(t *testing.T) { setMode(t, v1.ModeExecutionPaused); refused(t, reviewer, "ExecutionPaused") })
	t.Run("Halted", func(t *testing.T) { setMode(t, v1.ModeHalted); refused(t, reviewer, "Halted") })
	setMode(t, v1.ModeEnabled)

	if status, got := rig.dismiss(t, reviewer, p.Name, string(p.UID)); status != http.StatusOK || got.Result != uiexec.ResultDismissed {
		t.Fatalf("dismiss = %d %+v", status, got)
	}
	if a := getProposal(t, p.Name).Status.Approval; a == nil || a.Phase != v1.ApprovalPhaseDismissed {
		t.Errorf("status.approval = %+v, want Dismissed", a)
	}
}

func TestGT41_UT30_ARerenderDuringTheApprovalWins(t *testing.T) {
	rig := newUIRig(t, "git-race", nil)
	token, _ := uiOperator(t, "git-race", reviewerRules()...)
	p := renderedProposal(t)
	pv := rig.preview(t, token, p.Name)
	raced := false
	rig.rec.setBefore(func(req *http.Request) {
		if req.Method == http.MethodPut && !raced {
			raced = true
			writeRender(t, p.Name, rerenderedTree)
		}
	})
	got := rig.approve(t, token, pv, true)
	if !raced || got.Result != uiexec.ResultChanged || !slices.Equal(reasonsOf(got.Refusals), []string{uiexec.ReasonRenderChanged}) || got.Preview == nil {
		t.Fatalf("approve = %+v, want the new render back", got)
	}
	if a := getProposal(t, p.Name).Status.Approval; a != nil {
		t.Fatalf("status.approval = %+v for a render nobody saw", a)
	}
	if got := rig.approve(t, token, *got.Preview, true); got.Result != uiexec.ResultApproved || got.Approval.HeadTreeSHA != rerenderedTree {
		t.Errorf("approving the new render = %+v", got)
	}
}
