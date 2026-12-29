//go:build envtest

package envtest

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"

	appsv1 "k8s.io/api/apps/v1"
	authorizationv1 "k8s.io/api/authorization/v1"
	corev1 "k8s.io/api/core/v1"
	rbacv1 "k8s.io/api/rbac/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/ownership"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

func controller(kind string, owner metav1.Object) *metav1.OwnerReference {
	yes := true
	return &metav1.OwnerReference{APIVersion: "apps/v1", Kind: kind, Name: owner.GetName(), UID: owner.GetUID(), Controller: &yes}
}

// The walk reads only what kaddie-agent-read grants, so a Pod's Deployment is
// found only while the role lets kaddie-tools read ReplicaSets.
func TestGT14_TheOwnerWalkReadsWithTheAgentsRole(t *testing.T) {
	const ns = "gt14-ns"
	ensureNamespace(t, ns)
	selector := map[string]string{"app": "api"}
	template := corev1.PodTemplateSpec{ObjectMeta: metav1.ObjectMeta{Labels: selector},
		Spec: corev1.PodSpec{Containers: []corev1.Container{{Name: "app", Image: "example.invalid/app"}}}}
	d := &appsv1.Deployment{ObjectMeta: metav1.ObjectMeta{Name: "api", Namespace: ns,
		Annotations: map[string]string{"argocd.argoproj.io/tracking-id": "shop:apps/Deployment:" + ns + "/api"}},
		Spec: appsv1.DeploymentSpec{Selector: &metav1.LabelSelector{MatchLabels: selector}, Template: template}}
	upsert(t, d, nil)
	rs := &appsv1.ReplicaSet{ObjectMeta: metav1.ObjectMeta{Name: "api-1", Namespace: ns, OwnerReferences: []metav1.OwnerReference{*controller("Deployment", d)}},
		Spec: appsv1.ReplicaSetSpec{Selector: &metav1.LabelSelector{MatchLabels: selector}, Template: template}}
	upsert(t, rs, nil)
	createPod(t, ns, "api-1-x", "", controller("ReplicaSet", rs), selector)

	r := newProposeRig(t, "gt14")
	managedBy := func() *ownership.Owner {
		t.Helper()
		res, e := r.call("get_resource", fmt.Sprintf(`{"kind":"Pod","namespace":%q,"name":"api-1-x"}`, ns))
		if e != nil {
			t.Fatal(e)
		}
		var pod struct{ ManagedBy *ownership.Owner }
		if err := json.Unmarshal([]byte(res.Content), &pod); err != nil {
			t.Fatal(err)
		}
		return pod.ManagedBy
	}
	propose := func(request string) *api.Error {
		_, e := r.propose(t, fmt.Sprintf(`{"requests":[{"apiVersion":"v1","resource":"pods","namespace":%q,"name":"api-1-x",%s}],"justification":"the pod hangs"}`, ns, request))
		return e
	}

	patch := `"verb":"patch","patchType":"application/merge-patch+json","body":"{\"metadata\":{\"labels\":{\"a\":\"b\"}}}"`
	if owner, e := managedBy(), propose(patch); owner != nil || e != nil {
		t.Fatalf("without a read of ReplicaSets: managedBy %+v, propose %v, want the Pod unchecked", owner, e)
	}

	grantReads(t, rule("apps", readVerbs, "replicasets"))
	r.waitReadable(t, "replicasets.apps")
	if owner, want := managedBy(), (ownership.Owner{Reconciler: "Argo CD", Application: "shop"}); owner == nil || *owner != want {
		t.Errorf("managedBy = %+v, want %+v", owner, want)
	}
	if e := propose(`"verb":"delete"`); e == nil || e.Reason != api.ReasonReconcilerManaged || !strings.Contains(e.Message, "Argo CD application `shop`") {
		t.Errorf("propose = %v, want ReconcilerManaged", e)
	}
	if n := len(r.mine(t)); n != 1 {
		t.Errorf("%d proposals, want only the one from before the grant", n)
	}
}

// kaddie-tools sees the mark only where it may get the ClusterRole
// kaddie-agent-read. The shipped roles don't allow that, so this test adds
// the rule to the stand-in role.
func TestT48_GT33_ProposeReadNeedsAReadOfTheRoleToSeeItsReconciler(t *testing.T) {
	role := &rbacv1.ClusterRole{
		ObjectMeta: metav1.ObjectMeta{Name: proposal.AgentReadRole, Labels: map[string]string{
			"helm.toolkit.fluxcd.io/name": "kaddie", "helm.toolkit.fluxcd.io/namespace": "flux-system"}},
		Rules: readRules(),
	}
	upsert(t, role, nil)
	t.Cleanup(func() { _ = k8s.Delete(ctx, role) })
	r := newProposeRig(t, "gt33")

	if _, e := r.call("propose_read", `{"group":"batch","resource":"cronjobs","justification":"j"}`); e != nil {
		t.Fatalf("a role that kaddie-tools may not read: %v, want the proposal", e)
	}

	mayGet := rule(rbacv1.GroupName, []string{"get"}, "clusterroles")
	mayGet.ResourceNames = []string{proposal.AgentReadRole}
	grantReads(t, mayGet)
	eventually(t, "the grant", func() error {
		review := &authorizationv1.SubjectAccessReview{Spec: authorizationv1.SubjectAccessReviewSpec{
			User:               "system:serviceaccount:" + systemNamespace + ":kaddie-tools",
			ResourceAttributes: &authorizationv1.ResourceAttributes{Verb: "get", Group: rbacv1.GroupName, Resource: "clusterroles", Name: proposal.AgentReadRole},
		}}
		if err := k8s.Create(ctx, review); err != nil {
			return err
		}
		if !review.Status.Allowed {
			return errors.New(review.Status.Reason)
		}
		return nil
	})
	_, e := r.call("propose_read", `{"group":"batch","resource":"jobs","justification":"j"}`)
	if e == nil || e.Reason != api.ReasonReconcilerManaged || !strings.Contains(e.Message, "Flux HelmRelease `flux-system/kaddie`") || !strings.Contains(e.Message, "agentRead.extraResources") {
		t.Errorf("propose_read = %v, want the reconciler and the chart's value", e)
	}
	if n := len(r.mine(t)); n != 1 {
		t.Errorf("%d proposals, want only the one from before the grant", n)
	}
}
