//go:build e2e

package e2e

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/ownership"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	uiexec "github.com/kaddieorg/kaddie/pkg/ui/exec"
)

// createSleeper creates a Deployment of one idle pod with the given marks, and
// returns the name of its pod.
func createSleeper(t *testing.T, ns, name string, annotations, labels map[string]string) string {
	t.Helper()
	app := map[string]string{"app": name}
	apply(t, &appsv1.Deployment{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, Annotations: annotations, Labels: labels},
		Spec: appsv1.DeploymentSpec{
			Selector: &metav1.LabelSelector{MatchLabels: app},
			Template: corev1.PodTemplateSpec{
				ObjectMeta: metav1.ObjectMeta{Labels: app},
				Spec: corev1.PodSpec{TerminationGracePeriodSeconds: ptrOf(int64(0)), Containers: []corev1.Container{{
					Name: "app", Image: "busybox:1.36", ImagePullPolicy: corev1.PullNever, Command: []string{"sleep", "3600"}}}},
			},
		},
	})
	var pods corev1.PodList
	err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(ctx context.Context) (bool, error) {
		err := admin.List(ctx, &pods, client.InNamespace(ns), client.MatchingLabels(app))
		return len(pods.Items) == 1, err
	})
	if err != nil {
		t.Fatalf("the pod of %s: %v", name, err)
	}
	return pods.Items[0].Name
}

func deploymentLabelPatch(ns, name string) v1.APIRequest {
	return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Name: name,
		PatchType: v1.PatchTypeMergePatch, Body: `{"metadata":{"labels":{"e2e":"changed"}}}`}}
}

func proposeAPIArgs(explanation string, reqs ...v1.APIRequest) map[string]any {
	args := map[string]any{"requests": reqs, "justification": "e2e: a change of a live object"}
	if explanation != "" {
		args["riskExplanation"] = explanation
	}
	return args
}

// createdBy returns the name of the proposal a propose tool's result holds, and
// deletes the proposal when the test ends.
func createdBy(t *testing.T, content string) string {
	t.Helper()
	var created api.ProposalCreated
	if err := json.Unmarshal([]byte(content), &created); err != nil {
		t.Fatalf("%v\n%s", err, content)
	}
	t.Cleanup(func() {
		deleteIfPresent(t, &v1.SREProposal{ObjectMeta: metav1.ObjectMeta{Name: created.Name, Namespace: systemNamespace}})
	})
	return created.Name
}

func TestGT14_ChangesOfReconcilerManagedObjectsAreRefusedAndFlagged(t *testing.T) {
	st := installUIStack(t)
	tools := &repoTools{toolsCaller: newToolsCaller(t, st.caPEM)}
	operator := st.operatorToken(t)
	ns := uiNamespace(t, "e2e-gt14")

	managedBy := func(t *testing.T, kind, name string) *ownership.Owner {
		t.Helper()
		var obj struct{ ManagedBy *ownership.Owner }
		content := tools.must(t, "get_resource", map[string]any{"kind": kind, "namespace": ns, "name": name})
		if err := json.Unmarshal([]byte(content), &obj); err != nil {
			t.Fatalf("%v\n%s", err, content)
		}
		return obj.ManagedBy
	}
	podDelete := func(name string) v1.APIRequest {
		return v1.APIRequest{RequestFields: v1.RequestFields{Verb: "delete", APIVersion: "v1", Resource: "pods", Namespace: ns, Name: name}}
	}
	managedReasons := func(pv uiexec.Preview) []uiexec.StaticFinding {
		return slices.DeleteFunc(slices.Clone(pv.Reasons), func(f uiexec.StaticFinding) bool { return f.Reason != proposal.ReconcilerManaged })
	}

	for _, tc := range []struct {
		name                string
		annotations, labels map[string]string
		owner               ownership.Owner
	}{
		{"argo", map[string]string{"argocd.argoproj.io/tracking-id": "shop:apps/Deployment:" + ns + "/argo"}, nil,
			ownership.Owner{Reconciler: "Argo CD", Application: "shop"}},
		{"kustomization", nil, map[string]string{"kustomize.toolkit.fluxcd.io/name": "apps", "kustomize.toolkit.fluxcd.io/namespace": "flux-system"},
			ownership.Owner{Reconciler: "Flux Kustomization", Application: "flux-system/apps"}},
		{"helmrelease", nil, map[string]string{"helm.toolkit.fluxcd.io/name": "shop", "helm.toolkit.fluxcd.io/namespace": "releases"},
			ownership.Owner{Reconciler: "Flux HelmRelease", Application: "releases/shop"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pod := createSleeper(t, ns, tc.name, tc.annotations, tc.labels)
			for kind, name := range map[string]string{"Deployment": tc.name, "Pod": pod} {
				if got := managedBy(t, kind, name); got == nil || *got != tc.owner {
					t.Errorf("get_resource of the %s: managedBy = %+v, want %+v", kind, got, tc.owner)
				}
			}
			patch := deploymentLabelPatch(ns, tc.name)
			for what, req := range map[string]v1.APIRequest{
				"a patch of the object":         patch,
				"a delete of the object":        {RequestFields: v1.RequestFields{Verb: "delete", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns, Name: tc.name}},
				"a delete of an object it owns": podDelete(pod),
			} {
				_, e := tools.try(t, "propose", proposeAPIArgs("", req))
				if e == nil || e.Reason != api.ReasonReconcilerManaged || !strings.Contains(e.Message, tc.owner.String()) {
					t.Errorf("%s: %v, want ReconcilerManaged naming %s", what, e, tc.owner)
				}
			}

			direct := createAPIProposal(t, patch)
			pv := st.preview(t, operator, direct.Name)
			if got := managedReasons(pv); !pv.HighRisk || len(got) != 1 || !strings.Contains(got[0].Explanation, tc.owner.String()) || len(pv.CanAct) != 0 {
				t.Fatalf("preview: highRisk %v, reasons %+v, refusals %+v, want one naming %s and no refusal", pv.HighRisk, pv.Reasons, pv.CanAct, tc.owner)
			}
			if resp := st.execute(t, operator, direct.Name, confirmed(pv, false)); resp.Result == uiexec.ResultExecuted {
				t.Errorf("executed without the confirmation of a high-risk proposal: %+v", resp)
			}
			if resp := st.execute(t, operator, direct.Name, confirmed(pv, true)); resp.Result != uiexec.ResultExecuted || resp.Phase != "Executed" {
				t.Fatalf("execute = %+v", resp)
			}
			var d appsv1.Deployment
			if err := admin.Get(ctx, client.ObjectKey{Namespace: ns, Name: tc.name}, &d); err != nil || d.Labels["e2e"] != "changed" {
				t.Errorf("the Deployment has the labels %v (%v), want the proposal's change", d.Labels, err)
			}
		})
	}

	t.Run("not refused", func(t *testing.T) {
		pod := createSleeper(t, ns, "plain", nil, nil)
		createSleeper(t, ns, "instance", nil, map[string]string{"app.kubernetes.io/instance": "shop"})
		for kind, name := range map[string]string{"Deployment": "instance", "Pod": pod} {
			if got := managedBy(t, kind, name); got != nil {
				t.Errorf("get_resource of the %s %s: managedBy = %+v, want none", kind, name, got)
			}
		}
		for what, req := range map[string]v1.APIRequest{
			"an unmarked object":         deploymentLabelPatch(ns, "plain"),
			"an object it owns":          podDelete(pod),
			"one with only Helm's label": deploymentLabelPatch(ns, "instance"),
			"a create in a marked object's place": {RequestFields: v1.RequestFields{Verb: "create", APIVersion: "apps/v1", Resource: "deployments", Namespace: ns,
				Body: `{"apiVersion":"apps/v1","kind":"Deployment","metadata":{"name":"argo","namespace":"` + ns + `","annotations":{"argocd.argoproj.io/tracking-id":"shop:apps/Deployment:` + ns + `/argo"}}}`}},
		} {
			content, e := tools.try(t, "propose", proposeAPIArgs("", req))
			if e != nil {
				t.Errorf("%s: %v, want a proposal", what, e)
				continue
			}
			name := createdBy(t, content)
			if req.Verb == "patch" {
				if pv := st.preview(t, operator, name); pv.HighRisk || !pv.Requests[0].DryRun.OK {
					t.Errorf("%s: preview highRisk %v for %+v, dry run %+v", what, pv.HighRisk, pv.Reasons, pv.Requests[0].DryRun)
				}
			}
		}
	})
}

func TestGT32_ReconcilerKindsAreHighRiskInAPIAndDeclaredChanges(t *testing.T) {
	g := installGitProposals(t, newFile("app.yaml", "replicas: 2\n"))
	reason := string(proposal.ReconcilerKind)
	for _, tc := range []struct{ apiVersion, resource, kind string }{
		{"argoproj.io/v1alpha1", "applications", "Application"},
		{"argoproj.io/v1alpha1", "applicationsets", "ApplicationSet"},
		{"argoproj.io/v1alpha1", "appprojects", "AppProject"},
		{"source.toolkit.fluxcd.io/v1", "gitrepositories", "GitRepository"},
		{"kustomize.toolkit.fluxcd.io/v1", "kustomizations", "Kustomization"},
		{"helm.toolkit.fluxcd.io/v2", "helmreleases", "HelmRelease"},
		{"image.toolkit.fluxcd.io/v1", "imagepolicies", "ImagePolicy"},
	} {
		t.Run(tc.kind, func(t *testing.T) {
			manifest := `{"apiVersion":"` + tc.apiVersion + `","kind":"` + tc.kind + `","metadata":{"name":"x","namespace":"payments"}}`
			for _, req := range []v1.APIRequest{
				{RequestFields: v1.RequestFields{Verb: "create", APIVersion: tc.apiVersion, Resource: tc.resource, Namespace: "payments", Body: manifest}},
				{RequestFields: v1.RequestFields{Verb: "patch", APIVersion: tc.apiVersion, Resource: tc.resource, Namespace: "payments", Name: "x",
					PatchType: v1.PatchTypeMergePatch, Body: `{"spec":{"suspend":true}}`}},
				{RequestFields: v1.RequestFields{Verb: "delete", APIVersion: tc.apiVersion, Resource: tc.resource, Namespace: "payments", Name: "x"}},
			} {
				g.tools.refused(t, "propose", proposeAPIArgs("", req), api.ReasonRiskExplanationRequired)
				name := createdBy(t, g.tools.must(t, "propose", proposeAPIArgs(reason+": the application points at the wrong path.", req)))
				code, b, _ := g.st.call(t, g.operator, http.MethodGet, "/api/proposals/"+name, nil)
				var view uiexec.ProposalView
				if err := json.Unmarshal(b, &view); code != http.StatusOK || err != nil {
					t.Fatalf("GET %s: %d %v\n%s", name, code, err, b)
				}
				if !view.HighRisk || len(view.Static) != 1 || view.Static[0].Reason != proposal.ReconcilerKind {
					t.Errorf("%s: highRisk %v with %+v, want ReconcilerKind alone", req.Verb, view.HighRisk, view.Static)
				}
			}
			g.explainedAndFlagged(t, reason, fileCreate(strings.ToLower(tc.kind)+".yaml", manifest+"\n"))
		})
	}
}
