package proposal

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	rbacv1 "k8s.io/api/rbac/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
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
		Name:       agentReadRole,
		PatchType:  v1alpha1.PatchTypeJSONPatch,
		Body:       string(body),
	}}, nil
}

type jsonPatchAdd struct {
	Op    string            `json:"op"`
	Path  string            `json:"path"`
	Value rbacv1.PolicyRule `json:"value"`
}

// ReadProposalType says whether p asks for one type the way a read proposal
// does: a single JSON Patch of kaddie-agent-read with one add operation whose
// rule names one group and one resource. It returns that type. It doesn't
// judge the rule; EvaluateStatic does.
func ReadProposalType(p *v1alpha1.SREProposal) (ReadType, bool) {
	if !PatchesAgentReadRole(p) || len(p.Spec.API.Requests) != 1 {
		return ReadType{}, false
	}
	r := p.Spec.API.Requests[0]
	if r.PatchType != v1alpha1.PatchTypeJSONPatch {
		return ReadType{}, false
	}
	var ops []jsonPatchAdd
	if err := json.Unmarshal([]byte(r.Body), &ops); err != nil || len(ops) != 1 {
		return ReadType{}, false
	}
	op := ops[0]
	if op.Op != "add" || len(op.Value.APIGroups) != 1 || len(op.Value.Resources) != 1 {
		return ReadType{}, false
	}
	return ReadType{Group: op.Value.APIGroups[0], Resource: op.Value.Resources[0]}, true
}
