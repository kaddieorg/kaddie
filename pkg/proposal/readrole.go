package proposal

import (
	"encoding/json"
	"regexp"
	"slices"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// The kaddie-agent-read exception to the RBAC protection (base §5.4.4): a
// patch of that ClusterRole that only adds, replaces or removes whole
// read-only rules is how the agent gets to read a new kind, and a human still
// approves it. It holds only in a read-role proposal, one whose every request
// patches that role, so a read rule can't ride along with another change
// (T26). Everything else touching RBAC stays an RBAC finding, and a patch of
// that role that breaks the read-role rule is a ReadRoleRule finding.

const (
	rbacGroup     = "rbac.authorization.k8s.io"
	agentReadRole = "kaddie-agent-read"
)

const readRoleExplanation = "The request patches the kaddie-agent-read ClusterRole in a way that is not just adding read-only rules. It could give the agent write access, access to Secrets or exec, or control over RBAC."

// applyException decides whether a protection whose rules matched a request
// is reported, and under which reason. Only the RBAC protection has an
// exception: for a patch of kaddie-agent-read in a read-role proposal it is
// not reported when readRolePasses says the result passes the read-role rule,
// and is reported as ReadRoleRule when it doesn't.
func applyException(reason Reason, t target, readRoleProposal bool, readRolePasses func() bool) (Reason, bool) {
	if reason != RBAC || !readRoleProposal || !targetsAgentReadRole(t) {
		return reason, true
	}
	if readRolePasses() {
		return reason, false
	}
	return ReadRoleRule, true
}

// targetsAgentReadRole reports whether t is a patch of the ClusterRole
// kaddie-agent-read: named exactly, no subresource, and no namespace, which a
// cluster-scoped role has no use for.
func targetsAgentReadRole(t target) bool {
	return t.group == rbacGroup && t.resource == "clusterroles" && t.subresource == "" &&
		t.verb == v1alpha1.RequestVerbPatch && len(t.namespaces) == 0 &&
		len(t.names) == 1 && t.names[0] == agentReadRole
}

// IsAgentReadRolePatch reports whether req patches the ClusterRole
// kaddie-agent-read.
func IsAgentReadRolePatch(req v1alpha1.RequestFields) bool {
	t, err := targetOf(req)
	return err == nil && targetsAgentReadRole(t)
}

// PatchesAgentReadRole reports whether p is a read-role proposal: an Api
// proposal whose every request patches the ClusterRole kaddie-agent-read.
// It is the only kind of Api proposal api.enabled never stops (base §10.1),
// and the only kind in which the read-role exception holds. It says nothing
// about whether the patches pass the read-role rule; EvaluateStatic reports
// that.
func PatchesAgentReadRole(p *v1alpha1.SREProposal) bool {
	return p.Spec.Type == v1alpha1.ProposalTypeAPI && p.Spec.API != nil && readRoleProposal(p.Spec.API.Requests)
}

func readRoleProposal(reqs []v1alpha1.APIRequest) bool {
	if len(reqs) == 0 {
		return false
	}
	for _, r := range reqs {
		if !IsAgentReadRolePatch(r.RequestFields) {
			return false
		}
	}
	return true
}

var readVerbs = []string{"get", "list", "watch"}

// ReadableResource reports whether the read-role rule lets kaddie-agent-read
// hold a read rule for a group's resource as far as the kaddie.org group is
// concerned: of that group only sreproposals is readable (base §5.4.4). Every
// other group passes here; its other limits are readRoleViolations' business.
func ReadableResource(group, resource string) bool {
	return group != v1alpha1.Group || resource == "sreproposals"
}

// readRoleViolations returns what is wrong with one rule of kaddie-agent-read
// (base §5.4.4), as fixed phrases; none means the rule passes. It is the one
// definition of a passing rule, shared by static and exact evaluation.
func readRoleViolations(r rbacv1.PolicyRule) []string {
	var out []string
	if len(r.Verbs) == 0 {
		out = append(out, "no verbs")
	}
	for _, v := range r.Verbs {
		if v == "*" {
			out = append(out, "wildcard verb")
		} else if !slices.Contains(readVerbs, v) {
			out = append(out, "verb other than get, list or watch")
		}
	}
	if slices.Contains(r.APIGroups, "*") {
		out = append(out, "wildcard API group")
	}
	if len(r.ResourceNames) > 0 {
		out = append(out, "resourceNames")
	}
	if len(r.NonResourceURLs) > 0 {
		out = append(out, "nonResourceURLs")
	}
	for _, res := range r.Resources {
		if v := resourceViolation(res); v != "" {
			out = append(out, v)
		}
	}
	if slices.Contains(r.APIGroups, rbacGroup) {
		out = append(out, "RBAC API group")
	}
	if slices.Contains(r.APIGroups, v1alpha1.Group) && slices.ContainsFunc(r.Resources, func(res string) bool { return !ReadableResource(v1alpha1.Group, res) }) {
		out = append(out, "kaddie.org resource other than sreproposals")
	}
	return slices.Compact(out)
}

// RoleProblem is one way a kaddie-agent-read role breaks the read-role rule
// (base §5.4.4). Rule is the index of the failing rule, or NoRequest for the
// role as a whole. Problem is a fixed phrase, never text from the role.
type RoleProblem struct {
	Rule    int    `json:"rule"`
	Problem string `json:"problem"`
}

// ReadRoleProblems lists what keeps role, a kaddie-agent-read ClusterRole as
// JSON, from granting reads only: each rule that fails the read-role rule,
// and an aggregationRule. Anything that isn't a ClusterRole of
// rbac.authorization.k8s.io/v1 is one problem, so a missing or empty object
// can't pass for a role with no rules to violate. None means it passes.
func ReadRoleProblems(role json.RawMessage) []RoleProblem {
	var r rbacv1.ClusterRole
	if json.Unmarshal(role, &r) != nil || r.APIVersion != rbacv1.SchemeGroupVersion.String() || r.Kind != "ClusterRole" {
		return []RoleProblem{{Rule: NoRequest, Problem: "not a ClusterRole of rbac.authorization.k8s.io/v1"}}
	}
	var out []RoleProblem
	if r.AggregationRule != nil {
		out = append(out, RoleProblem{Rule: NoRequest, Problem: "aggregationRule"})
	}
	for i, rule := range r.Rules {
		for _, v := range readRoleViolations(rule) {
			out = append(out, RoleProblem{Rule: i, Problem: v})
		}
	}
	return out
}

// resourceViolation names why one entry of a rule's resources fails, or "".
// RBAC resource entries are exact: "pods" never grants "pods/exec", so only
// the entries that name a forbidden resource or subresource fail.
func resourceViolation(entry string) string {
	res, sub, _ := strings.Cut(entry, "/")
	switch {
	case strings.Contains(entry, "*"):
		return "wildcard resource"
	case res == "secrets":
		return "secrets"
	case entry == "serviceaccounts/token":
		return "serviceaccounts/token"
	case entry == "certificatesigningrequests/approval":
		return "certificatesigningrequests/approval"
	case slices.Contains([]string{"exec", "attach", "portforward", "proxy"}, sub):
		return "exec, attach, portforward or proxy subresource"
	}
	return ""
}

// readRuleKeys are the keys of a PolicyRule. A rule written with any other
// key, or with a key spelled in another case, is not one a patch can be shown
// to add.
var readRuleKeys = []string{"apiGroups", "resources", "verbs", "resourceNames", "nonResourceURLs"}

// rulePasses reports whether raw is a JSON PolicyRule that passes the
// read-role rule.
func rulePasses(raw json.RawMessage) bool {
	var keys map[string]json.RawMessage
	if json.Unmarshal(raw, &keys) != nil || keys == nil {
		return false
	}
	for k := range keys {
		if !slices.Contains(readRuleKeys, k) {
			return false
		}
	}
	var r rbacv1.PolicyRule
	return json.Unmarshal(raw, &r) == nil && len(readRoleViolations(r)) == 0
}

// rulesPass reports whether raw is a JSON list of passing rules.
func rulesPass(raw json.RawMessage) bool {
	var list []json.RawMessage
	if json.Unmarshal(raw, &list) != nil || list == nil {
		return false
	}
	return !slices.ContainsFunc(list, func(r json.RawMessage) bool { return !rulePasses(r) })
}

var ruleIndexPath = regexp.MustCompile(`^/rules/(0|[1-9][0-9]*)$`)

// patchPassesReadRole is the static check of a patch body to
// kaddie-agent-read (base §5.4.4): every operation adds, replaces or removes
// whole rules and every rule it writes passes the read-role rule. Anything
// else, including a body that isn't valid for its patch type, fails.
//
// JSON Patch may hold test, remove of /rules/N, add of /rules/- or /rules/N,
// and replace of /rules/N or /rules. A merge patch or strategic merge patch
// may hold only the key rules, a list of passing rules. Neither can name
// aggregationRule or metadata, which would let the role gain rules from
// elsewhere or lose the label that others select by.
func patchPassesReadRole(pt v1alpha1.PatchType, body string) bool {
	switch pt {
	case v1alpha1.PatchTypeJSONPatch:
		var ops []map[string]json.RawMessage
		if json.Unmarshal([]byte(body), &ops) != nil || ops == nil {
			return false
		}
		return !slices.ContainsFunc(ops, func(op map[string]json.RawMessage) bool { return !jsonPatchOpPasses(op) })
	case v1alpha1.PatchTypeMergePatch, v1alpha1.PatchTypeStrategicMergePatch:
		var doc map[string]json.RawMessage
		if json.Unmarshal([]byte(body), &doc) != nil || len(doc) != 1 {
			return false
		}
		rules, ok := doc["rules"]
		return ok && rulesPass(rules)
	}
	return false
}

func jsonPatchOpPasses(op map[string]json.RawMessage) bool {
	var name, path string
	if json.Unmarshal(op["op"], &name) != nil || json.Unmarshal(op["path"], &path) != nil {
		return false
	}
	value, hasValue := op["value"]
	switch name {
	case "test":
		return true
	case "remove":
		return ruleIndexPath.MatchString(path)
	case "add":
		return (path == "/rules/-" || ruleIndexPath.MatchString(path)) && hasValue && rulePasses(value)
	case "replace":
		switch {
		case ruleIndexPath.MatchString(path):
			return hasValue && rulePasses(value)
		case path == "/rules":
			return hasValue && rulesPass(value)
		}
	}
	return false
}
