package chart

import (
	"slices"
	"testing"

	rbacv1 "k8s.io/api/rbac/v1"
)

// grants says whether any rule gives verb on group/resource.
func grants(rs []rbacv1.PolicyRule, group, resource, verb string) bool {
	return slices.ContainsFunc(rs, func(r rbacv1.PolicyRule) bool {
		return slices.Contains(r.APIGroups, group) && slices.Contains(r.Resources, resource) && slices.Contains(r.Verbs, verb)
	})
}

// TestToolsRBACIsExactlyWhatProposeNeeds: propose and get_proposal need
// get on sreconfigs (the live mode read), list and get on sreproposals (the
// duplicate check, get_proposal), get on the one ClusterRole kaddie-agent-read
// (its reconciler's mark), and create on sreproposals in kaddie-system.
// Create comes only through the Role kaddie-agent-propose, so deleting its
// RoleBinding stops proposing alone (break-glass L2); kaddie-tools holds
// nothing else on either kind.
func TestToolsRBACIsExactlyWhatProposeNeeds(t *testing.T) {
	objs := render(t, chartDir)
	cluster := find(objs, "ClusterRole", "kaddie-tools")
	propose := find(objs, "Role", "kaddie-agent-propose")
	binding := find(objs, "RoleBinding", "kaddie-agent-propose")
	if cluster == nil || propose == nil || binding == nil {
		t.Fatalf("roles: %v %v %v", cluster != nil, propose != nil, binding != nil)
	}
	clusterRules, proposeRules := rules(t, cluster), rules(t, propose)

	for _, v := range []string{"get"} {
		if !grants(clusterRules, "kaddie.org", "sreconfigs", v) {
			t.Errorf("kaddie-tools can't %s sreconfigs", v)
		}
	}
	for _, v := range []string{"get", "list"} {
		if !grants(clusterRules, "kaddie.org", "sreproposals", v) {
			t.Errorf("kaddie-tools can't %s sreproposals", v)
		}
	}
	for _, p := range expand(clusterRules) {
		if want := (perm{"rbac.authorization.k8s.io", "clusterroles", "kaddie-agent-read", "get"}); p.Group == want.Group && p != want {
			t.Errorf("the kaddie-tools ClusterRole grants %s", p)
		}
	}
	if !grants(clusterRules, "rbac.authorization.k8s.io", "clusterroles", "get") {
		t.Error("kaddie-tools can't get the ClusterRole kaddie-agent-read, so it can't see who deploys it")
	}
	if !grants(proposeRules, "kaddie.org", "sreproposals", "create") {
		t.Error("kaddie-agent-propose doesn't grant create on sreproposals")
	}
	if propose.GetNamespace() != "kaddie-system" || binding.GetNamespace() != "kaddie-system" {
		t.Errorf("role in %q, binding in %q: create must be namespaced to kaddie-system", propose.GetNamespace(), binding.GetNamespace())
	}
	var toolsBound bool
	for _, s := range subjects(t, binding) {
		toolsBound = toolsBound || s.Kind == "ServiceAccount" && s.Name == "kaddie-tools" && s.Namespace == "kaddie-system"
	}
	if !toolsBound || len(subjects(t, binding)) != 1 {
		t.Errorf("the RoleBinding's subjects = %+v, want kaddie-tools alone", subjects(t, binding))
	}

	for _, res := range []string{"sreconfigs", "sreproposals", "sreproposals/status"} {
		for _, v := range []string{"create", "update", "patch", "delete", "deletecollection"} {
			if grants(clusterRules, "kaddie.org", res, v) {
				t.Errorf("the kaddie-tools ClusterRole grants %s on %s", v, res)
			}
		}
	}
	for _, res := range []string{"sreconfigs", "sreproposals/status"} {
		for _, v := range []string{"create", "update", "patch", "delete"} {
			if grants(proposeRules, "kaddie.org", res, v) {
				t.Errorf("kaddie-agent-propose grants %s on %s", v, res)
			}
		}
	}
	for _, v := range []string{"get", "list", "update", "patch", "delete"} {
		if grants(proposeRules, "kaddie.org", "sreproposals", v) {
			t.Errorf("kaddie-agent-propose grants %s on sreproposals: it is create only", v)
		}
	}
}
