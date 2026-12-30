package proposal

import (
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

func readProposalOf(reqs ...v1alpha1.APIRequest) *v1alpha1.SREProposal {
	return &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Namespace: "kaddie-system"}, Spec: v1alpha1.SREProposalSpec{
		Type: v1alpha1.ProposalTypeAPI, API: &v1alpha1.APIProposal{Requests: reqs}, Justification: "need it",
	}}
}

// TestT24_BuildReadProposal: the built request is the one patch of base
// §5.4.3, no evaluation flags it, and the type reads back from it.
func TestT24_BuildReadProposal(t *testing.T) {
	for _, typ := range []ReadType{{"cert-manager.io", "certificates"}, {"", "replicationcontrollers"}, {"kaddie.org", "sreproposals"}, {"kaddie.org", "sreconfigs"}} {
		req, err := BuildReadProposal(typ.Group, typ.Resource)
		if err != nil {
			t.Fatalf("%s: %v", typ, err)
		}
		f := req.RequestFields
		if f.Verb != v1alpha1.RequestVerbPatch || f.APIVersion != "rbac.authorization.k8s.io/v1" || f.Resource != "clusterroles" ||
			f.Name != "kaddie-agent-read" || f.Namespace != "" || f.Subresource != "" || f.PatchType != v1alpha1.PatchTypeJSONPatch {
			t.Errorf("%s: request = %+v", typ, f)
		}
		want := `[{"op":"add","path":"/rules/-","value":{"verbs":["get","list","watch"],"apiGroups":["` + typ.Group + `"],"resources":["` + typ.Resource + `"]}}]`
		if f.Body != want {
			t.Errorf("%s: body = %s, want %s", typ, f.Body, want)
		}
		p := readProposalOf(req)
		if got := EvaluateStatic(p, nil); len(got) != 0 {
			t.Errorf("%s: EvaluateStatic = %+v, want none", typ, got)
		}
		types := []ReadType{typ}
		if got := ReadProposalTypes(p); !slices.Equal(got, types) {
			t.Errorf("%s: ReadProposalTypes = %+v", typ, got)
		}
		if got := ReadRequestTypes(p.Spec.API.Requests); !slices.Equal(got, types) {
			t.Errorf("%s: ReadRequestTypes = %+v", typ, got)
		}
	}
}

// TestT26_BuildReadProposalRefusesForbiddenTypes: the builder never produces
// a rule the read-role rule forbids, and says why.
func TestT26_BuildReadProposalRefusesForbiddenTypes(t *testing.T) {
	for _, tt := range []struct{ group, resource, want string }{
		{"", "secrets", "secrets"},
		{"example.com", "secrets", "secrets"},
		{"", "serviceaccounts/token", "serviceaccounts/token"},
		{"certificates.k8s.io", "certificatesigningrequests/approval", "certificatesigningrequests/approval"},
		{"", "pods/exec", "subresource"},
		{"rbac.authorization.k8s.io", "clusterroles", "RBAC API group"},
		{"kaddie.org", "sretriggers", "kaddie.org resource"},
		{"*", "pods", "wildcard API group"},
		{"", "*", "wildcard resource"},
		{"apps", "", "needs a resource"},
	} {
		_, err := BuildReadProposal(tt.group, tt.resource)
		if err == nil || !strings.Contains(err.Error(), tt.want) {
			t.Errorf("%q/%q: err = %v, want one naming %q", tt.group, tt.resource, err, tt.want)
		}
	}
}

func TestReadProposalTypesRejectsOtherShapes(t *testing.T) {
	mut := func(f func(*v1alpha1.SREProposal)) *v1alpha1.SREProposal {
		req, err := BuildReadProposal("g", "r")
		if err != nil {
			t.Fatal(err)
		}
		p := readProposalOf(req)
		f(p)
		return p
	}
	reqs := func(p *v1alpha1.SREProposal) []v1alpha1.APIRequest { return p.Spec.API.Requests }
	for name, p := range map[string]*v1alpha1.SREProposal{
		"a second request that asks for no type": mut(func(p *v1alpha1.SREProposal) {
			p.Spec.API.Requests = append(reqs(p), reqs(p)[0])
			reqs(p)[1].Body = `[{"op":"remove","path":"/rules/0"}]`
		}),
		"another role":  mut(func(p *v1alpha1.SREProposal) { reqs(p)[0].Name = "other" }),
		"a merge patch": mut(func(p *v1alpha1.SREProposal) { reqs(p)[0].PatchType = v1alpha1.PatchTypeMergePatch }),
		"two rules in a patch": mut(func(p *v1alpha1.SREProposal) {
			reqs(p)[0].Body = `[{"op":"add","path":"/rules/-","value":{}},{"op":"add","path":"/rules/-","value":{}}]`
		}),
		"two resources": mut(func(p *v1alpha1.SREProposal) {
			reqs(p)[0].Body = `[{"op":"add","path":"/rules/-","value":{"apiGroups":["g"],"resources":["a","b"]}}]`
		}),
		"a remove op":    mut(func(p *v1alpha1.SREProposal) { reqs(p)[0].Body = `[{"op":"remove","path":"/rules/0"}]` }),
		"a git proposal": mut(func(p *v1alpha1.SREProposal) { p.Spec.Type = v1alpha1.ProposalTypeGit }),
		"garbage body":   mut(func(p *v1alpha1.SREProposal) { reqs(p)[0].Body = `nope` }),
	} {
		if got := ReadProposalTypes(p); got != nil {
			t.Errorf("%s: parsed as %+v", name, got)
		}
	}
}

// TestReadRequestTypesAcceptsOnlyWhatBuildReadProposalBuilds: a rule that also
// passes the read-role rule, but isn't the one a read request adds, is not one.
func TestReadRequestTypesAcceptsOnlyWhatBuildReadProposalBuilds(t *testing.T) {
	built, err := BuildReadProposal("g", "r")
	if err != nil {
		t.Fatal(err)
	}
	with := func(f func(*v1alpha1.APIRequest)) v1alpha1.APIRequest {
		r := built
		f(&r)
		return r
	}
	body := func(b string) v1alpha1.APIRequest { return with(func(r *v1alpha1.APIRequest) { r.Body = b }) }
	spaced := body(`[ {"path": "/rules/-", "op": "add", "value": {"verbs": ["get","list","watch"], "resources": ["s"], "apiGroups": [""]}} ]`)
	if got, want := ReadRequestTypes([]v1alpha1.APIRequest{built, spaced}), []ReadType{{"g", "r"}, {"", "s"}}; !slices.Equal(got, want) {
		t.Errorf("two read requests = %+v, want %+v", got, want)
	}
	for name, r := range map[string]v1alpha1.APIRequest{
		"another path":       body(`[{"op":"add","path":"/rules/0","value":{"apiGroups":["g"],"resources":["r"],"verbs":["get","list","watch"]}}]`),
		"fewer verbs":        body(`[{"op":"add","path":"/rules/-","value":{"apiGroups":["g"],"resources":["r"],"verbs":["get"]}}]`),
		"resourceNames":      body(`[{"op":"add","path":"/rules/-","value":{"apiGroups":["g"],"resources":["r"],"verbs":["get","list","watch"],"resourceNames":["x"]}}]`),
		"an unknown key":     body(`[{"op":"add","path":"/rules/-","value":{"apiGroups":["g"],"resources":["r"],"verbs":["get","list","watch"],"extra":1}}]`),
		"a repeated key":     body(`[{"op":"add","path":"/rules/-","value":{"resources":["x"],"apiGroups":["g"],"resources":["r"],"verbs":["get","list","watch"]}}]`),
		"a type it forbids":  body(`[{"op":"add","path":"/rules/-","value":{"apiGroups":[""],"resources":["secrets"],"verbs":["get","list","watch"]}}]`),
		"another apiVersion": with(func(r *v1alpha1.APIRequest) { r.APIVersion = "rbac.authorization.k8s.io/v1beta1" }),
		"another object":     with(func(r *v1alpha1.APIRequest) { r.Name = "view" }),
	} {
		if got := ReadRequestTypes([]v1alpha1.APIRequest{built, r}); got != nil {
			t.Errorf("%s: %+v, want no read request", name, got)
		}
	}
	if got := ReadRequestTypes(nil); got != nil {
		t.Errorf("no requests: %+v", got)
	}
}
