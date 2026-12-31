package chart

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"k8s.io/apimachinery/pkg/api/meta"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	proposalschema "github.com/kaddieorg/kaddie/pkg/proposal/schema"
	gitrender "github.com/kaddieorg/kaddie/pkg/render"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
)

// serving is a cluster that serves the kind of every object.
func serving(objects []unstructured.Unstructured) preview.Cluster {
	lists := map[schema.GroupVersion]*metav1.APIResourceList{}
	for _, o := range objects {
		gvk := o.GroupVersionKind()
		gv := gvk.GroupVersion()
		if lists[gv] == nil {
			lists[gv] = &metav1.APIResourceList{GroupVersion: gv.String()}
		}
		plural, _ := meta.UnsafeGuessKindToResource(gvk)
		lists[gv].APIResources = append(lists[gv].APIResources, metav1.APIResource{Name: plural.Resource, Kind: gvk.Kind, Namespaced: o.GetNamespace() != ""})
	}
	var all []*metav1.APIResourceList
	for _, list := range lists {
		all = append(all, list)
	}
	return preview.NewCluster("v"+minKube, nil, all)
}

// readRolePath is a deploy path that installs the chart with a values file.
var readRolePath = v1alpha1.DeployPath{Name: "kaddie", Path: ".", Tool: "Helm", Namespace: "kaddie-system",
	ExtraArgs: []string{"--name-template=kaddie", "--values", "install.yaml"}}

// asTheAdapter renders the chart in dir as kaddie-git-adapter does, with the
// entries in agentRead.extraResources.
func asTheAdapter(t *testing.T, dir, entries string) ([]unstructured.Unstructured, error) {
	t.Helper()
	values := fmt.Sprintf("agentRead:\n  extraResources: [%s]\n", entries)
	if err := os.WriteFile(filepath.Join(dir, "install.yaml"), []byte(values), 0o600); err != nil {
		t.Fatal(err)
	}
	rendered, err := gitrender.Render(dir, readRolePath, gitrender.Capabilities{KubeVersion: "v" + minKube, APIVersions: []string{certManagerAPI}},
		gitrender.Limits{OutputBytes: 16 << 20, Objects: 1000})
	return rendered.Objects, err
}

// readRolePatch is the one request that a commit leads to, which must be a
// merge patch of kaddie-agent-read, and its findings as an operator sees them.
func readRolePatch(t *testing.T, before, after []unstructured.Unstructured) []proposal.Finding {
	t.Helper()
	requests, err := preview.Diff(readRolePath, before, after, serving(before), preview.Limits{Requests: 50, Bytes: 1 << 20})
	if err != nil {
		t.Fatal(err)
	}
	if len(requests) != 1 {
		t.Fatalf("%d requests, want one: %+v", len(requests), requests)
	}
	r := requests[0].RequestFields
	if r.Verb != v1alpha1.RequestVerbPatch || r.PatchType != v1alpha1.PatchTypeMergePatch || r.Resource != "clusterroles" || r.Name != proposal.AgentReadRole {
		t.Fatalf("the request is %+v, want a merge patch of %s", r, proposal.AgentReadRole)
	}
	return proposal.EvaluateStatic(&v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Namespace: readRolePath.Namespace}, Spec: v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeAPI,
		API: &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{v1alpha1.APIRequest(requests[0])}}}}, proposalschema.Vendored())
}

func TestT48_GT33_ACommitThatExtendsTheReadRoleRendersToAPatchTheRuleJudges(t *testing.T) {
	const routes = "{group: gateway.networking.k8s.io, resource: httproutes}"
	dir := t.TempDir()
	copyDir(t, chartDir, dir)
	must := func(entries string) []unstructured.Unstructured {
		t.Helper()
		objects, err := asTheAdapter(t, dir, entries)
		if err != nil {
			t.Fatal(err)
		}
		return objects
	}
	before := must(routes)
	if findings := readRolePatch(t, before, must(routes+", {group: cert-manager.io, resource: certificates}")); len(findings) > 0 {
		t.Errorf("an entry the rule allows: findings = %+v, want none", findings)
	}

	_, err := asTheAdapter(t, dir, routes+`, {group: "", resource: secrets}`)
	if !errors.As(err, new(*gitrender.UnrenderableError)) || !strings.Contains(err.Error(), "/secrets would break the read-role rule") {
		t.Errorf("Secrets in the values: %v, want the chart to refuse", err)
	}

	// The chart's own check is in the repository, so a commit can remove it.
	helpers := filepath.Join(dir, "templates", "_rbac_rules.tpl")
	raw, err := os.ReadFile(helpers)
	if err != nil {
		t.Fatal(err)
	}
	unchecked := strings.Replace(string(raw), `"secrets" `, "", 1)
	if unchecked == string(raw) {
		t.Fatal("the chart's check of extraResources doesn't name secrets")
	}
	if err := os.WriteFile(helpers, []byte(unchecked), 0o600); err != nil {
		t.Fatal(err)
	}
	findings := readRolePatch(t, before, must(routes+`, {group: "", resource: secrets}`))
	if !slices.ContainsFunc(findings, func(f proposal.Finding) bool { return f.Reason == proposal.ReadRoleRule }) {
		t.Errorf("Secrets past the chart's check: findings = %+v, want %s", findings, proposal.ReadRoleRule)
	}
}
