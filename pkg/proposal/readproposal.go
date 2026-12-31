package proposal

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
)

// ReadType is the API type a read proposal asks the agent to read (base
// §5.4.3). Group is "" for the core group.
type ReadType struct {
	Group    string `json:"group"`
	Resource string `json:"resource"`
}

func (t ReadType) String() string {
	if t.Group == "" {
		return t.Resource
	}
	return t.Resource + "." + t.Group
}

// BuildReadProposal returns the one request of a cluster-mode read proposal
// (base §5.4.3): a JSON Patch of the ClusterRole kaddie-agent-read that
// appends the rule {apiGroups: [group], resources: [resource], verbs: [get,
// list, watch]}. A type whose rule the read-role rule forbids (base §5.4.4)
// is an error that names why, so no such request is ever built.
func BuildReadProposal(group, resource string) (v1alpha1.APIRequest, error) {
	if resource == "" {
		return v1alpha1.APIRequest{}, errors.New("a read proposal needs a resource")
	}
	r := rbacv1.PolicyRule{APIGroups: []string{group}, Resources: []string{resource}, Verbs: readVerbs}
	if v := readRoleViolations(r); len(v) > 0 {
		return v1alpha1.APIRequest{}, fmt.Errorf("the read-role rule forbids reading %s: %s", ReadType{group, resource}, strings.Join(v, ", "))
	}
	body, err := json.Marshal([]jsonPatchAdd{{Op: "add", Path: "/rules/-", Value: r}})
	if err != nil {
		return v1alpha1.APIRequest{}, err
	}
	return v1alpha1.APIRequest{RequestFields: v1alpha1.RequestFields{
		Verb:       v1alpha1.RequestVerbPatch,
		APIVersion: rbacv1.SchemeGroupVersion.String(),
		Resource:   "clusterroles",
		Name:       AgentReadRole,
		PatchType:  v1alpha1.PatchTypeJSONPatch,
		Body:       string(body),
	}}, nil
}

type jsonPatchAdd struct {
	Op    string            `json:"op"`
	Path  string            `json:"path"`
	Value rbacv1.PolicyRule `json:"value"`
}

// ReadProposalTypes returns the types p asks for, one for each request, or nil
// when it isn't a proposal whose every request asks for one type: a JSON Patch
// of kaddie-agent-read with one add operation whose rule names one group and
// one resource. It doesn't judge the rules; EvaluateStatic does.
func ReadProposalTypes(p *v1alpha1.SREProposal) []ReadType {
	if !IsReadRoleProposal(p) {
		return nil
	}
	var types []ReadType
	for _, r := range p.Spec.API.Requests {
		var ops []jsonPatchAdd
		if r.PatchType != v1alpha1.PatchTypeJSONPatch || json.Unmarshal([]byte(r.Body), &ops) != nil || len(ops) != 1 {
			return nil
		}
		op := ops[0]
		if op.Op != "add" || len(op.Value.APIGroups) != 1 || len(op.Value.Resources) != 1 {
			return nil
		}
		types = append(types, ReadType{Group: op.Value.APIGroups[0], Resource: op.Value.Resources[0]})
	}
	return types
}

// ReadRequestTypes returns the types that requests ask for when each of them
// is a patch BuildReadProposal builds, give or take whitespace and the order of
// keys, or nil.
func ReadRequestTypes(requests []v1alpha1.APIRequest) []ReadType {
	types := ReadProposalTypes(&v1alpha1.SREProposal{Spec: v1alpha1.SREProposalSpec{
		Type: v1alpha1.ProposalTypeAPI, API: &v1alpha1.APIProposal{Requests: requests},
	}})
	for i, typ := range types {
		want, err := BuildReadProposal(typ.Group, typ.Resource)
		got := requests[i]
		if err != nil || !sameBody(got.Body, want.Body) {
			return nil
		}
		got.Body = want.Body
		if got != want {
			return nil
		}
	}
	return types
}

func sameBody(a, b string) bool {
	x, errX := canonicaljson.Transform([]byte(a))
	y, errY := canonicaljson.Transform([]byte(b))
	return errX == nil && errY == nil && slices.Equal(x, y)
}
