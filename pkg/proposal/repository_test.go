package proposal_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/google/go-cmp/cmp"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
)

func deployPath(name string) v1alpha1.DeployPath {
	return v1alpha1.DeployPath{Name: name, Path: "apps/" + name, Tool: "Helm", Namespace: name, ExtraArgs: []string{"--name-template=" + name}}
}

func repo(name string, paths ...v1alpha1.DeployPath) v1alpha1.Repository {
	return v1alpha1.Repository{Name: name, URL: "https://git.example.com/org/" + name + ".git", TargetBranch: "main", DeployPaths: paths}
}

func configOf(repos ...v1alpha1.Repository) *v1alpha1.SREConfig {
	return &v1alpha1.SREConfig{Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeEnabled, Repositories: repos}}
}

func builtProposal(t *testing.T, live *v1alpha1.SREConfig, want v1alpha1.Repository) *v1alpha1.SREProposal {
	t.Helper()
	spec, err := proposal.BuildRepositoryProposal(live, want, "the user asked for it")
	if err != nil {
		t.Fatal(err)
	}
	p := proposalOf()
	p.Spec = spec
	return p
}

func TestBuildRepositoryProposal(t *testing.T) {
	const shopPath = `{"name":"shop","path":"apps/shop","tool":"Helm","namespace":"shop","extraArgs":["--name-template=shop"]}`
	const shopEntry = `{"name":"shop","url":"https://git.example.com/org/shop.git","targetBranch":"main","deployPaths":[` + shopPath + `]}`
	shop := repo("shop", deployPath("shop"))
	otherBranch := repo("shop-prod", deployPath("shop"))
	otherBranch.URL, otherBranch.TargetBranch = shop.URL, "prod"
	tests := []struct {
		name string
		live *v1alpha1.SREConfig
		want v1alpha1.Repository
		body string
		of   proposal.RepositoryChange
	}{
		{"the first repository", configOf(), shop,
			`[{"op":"add","path":"/spec/repositories/-","value":` + shopEntry + `}]`,
			proposal.RepositoryChange{Name: "shop", Add: &shop}},
		{"another repository", configOf(repo("docs")), shop,
			`[{"op":"add","path":"/spec/repositories/-","value":` + shopEntry + `}]`,
			proposal.RepositoryChange{Name: "shop", Add: &shop}},
		{"deploy paths of a registered repository", configOf(repo("docs"), repo("shop", deployPath("old"))), shop,
			`[{"op":"test","path":"/spec/repositories/1/name","value":"shop"},{"op":"replace","path":"/spec/repositories/1/deployPaths","value":[` + shopPath + `]}]`,
			proposal.RepositoryChange{Name: "shop", DeployPaths: shop.DeployPaths}},
		{"no deploy paths any more", configOf(shop), repo("shop"),
			`[{"op":"test","path":"/spec/repositories/0/name","value":"shop"},{"op":"replace","path":"/spec/repositories/0/deployPaths","value":[]}]`,
			proposal.RepositoryChange{Name: "shop"}},
		{"a URL a person registered under two names", configOf(otherBranch, repo("shop")), shop,
			`[{"op":"test","path":"/spec/repositories/1/name","value":"shop"},{"op":"replace","path":"/spec/repositories/1/deployPaths","value":[` + shopPath + `]}]`,
			proposal.RepositoryChange{Name: "shop", DeployPaths: shop.DeployPaths}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			p := builtProposal(t, tt.live, tt.want)
			want := proposalOf(req("patch", "kaddie.org/v1alpha1", "sreconfigs", "", "default", jsonPatch, tt.body)).Spec
			want.Justification = "the user asked for it"
			if diff := cmp.Diff(want, p.Spec); diff != "" {
				t.Errorf("spec (-want +got):\n%s", diff)
			}
			if got := evaluate(p); len(got) != 0 {
				t.Errorf("findings %v, want none", summary(got))
			}
			got, ok := proposal.RepositoryOf(p)
			if diff := cmp.Diff(tt.of, got); !ok || diff != "" {
				t.Errorf("RepositoryOf = %v (-want +got):\n%s", ok, diff)
			}
		})
	}
}

func TestBuildRepositoryProposal_Refusals(t *testing.T) {
	shop := repo("shop", deployPath("shop"))
	live := configOf(repo("docs"), shop)
	with := func(mod func(*v1alpha1.Repository)) v1alpha1.Repository {
		r := repo("shop", deployPath("new"))
		mod(&r)
		return r
	}
	path := func(mod func(*v1alpha1.DeployPath)) v1alpha1.Repository {
		return with(func(r *v1alpha1.Repository) { mod(&r.DeployPaths[0]) })
	}
	noPaths := repo("docs")
	noPaths.DeployPaths = []v1alpha1.DeployPath{}
	tests := []struct {
		name string
		want v1alpha1.Repository
		err  error
		says string // the registered entry or the deploy path at fault
	}{
		{"the name with another URL", with(func(r *v1alpha1.Repository) { r.URL = "https://git.example.com/fork/shop.git" }), proposal.ErrRegisteredDifferently, shop.URL},
		{"the URL under another name", with(func(r *v1alpha1.Repository) { r.Name = "store" }), proposal.ErrRegisteredDifferently, `"shop"`},
		{"the name and the URL of two entries", with(func(r *v1alpha1.Repository) { r.Name = "docs" }), proposal.ErrRegisteredDifferently, `"docs"`},
		{"another target branch", with(func(r *v1alpha1.Repository) { r.TargetBranch = "prod" }), proposal.ErrTargetBranchDiffers, `"main"`},
		{"the registered deploy paths", shop, proposal.ErrAlreadyRegistered, `"shop"`},
		{"an empty list where none is registered", noPaths, proposal.ErrAlreadyRegistered, `"docs"`},
		{"a deploy path with no name", path(func(d *v1alpha1.DeployPath) { d.Name = "" }), proposal.ErrMalformedDeployPath, "no name"},
		{"no path", path(func(d *v1alpha1.DeployPath) { d.Path = "" }), proposal.ErrMalformedDeployPath, `"new"`},
		{"an absolute path", path(func(d *v1alpha1.DeployPath) { d.Path = "/apps" }), proposal.ErrMalformedDeployPath, `"new"`},
		{"a path out of the repository", path(func(d *v1alpha1.DeployPath) { d.Path = "apps/../.." }), proposal.ErrMalformedDeployPath, `"new"`},
		{"a backslash", path(func(d *v1alpha1.DeployPath) { d.Path = `apps\new` }), proposal.ErrMalformedDeployPath, `"new"`},
		{"a control character", path(func(d *v1alpha1.DeployPath) { d.Path = "apps\nnew" }), proposal.ErrMalformedDeployPath, `"new"`},
		{"an unknown tool", path(func(d *v1alpha1.DeployPath) { d.Tool = "helm" }), proposal.ErrMalformedDeployPath, `"new"`},
		{"a namespace that can't exist", path(func(d *v1alpha1.DeployPath) { d.Namespace = "Shop" }), proposal.ErrMalformedDeployPath, `"new"`},
		{"65 extraArgs", path(func(d *v1alpha1.DeployPath) { d.ExtraArgs = make([]string, 65) }), proposal.ErrMalformedDeployPath, `"new"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			spec, err := proposal.BuildRepositoryProposal(live, tt.want, "j")
			if !errors.Is(err, tt.err) || !strings.Contains(err.Error(), tt.says) {
				t.Errorf("error = %v, want %q naming %s", err, tt.err, tt.says)
			}
			if spec.API != nil {
				t.Errorf("a refusal returned the requests %+v", spec.API.Requests)
			}
		})
	}
	for _, p := range []string{".", "charts/shop", "a..b"} {
		want := path(func(d *v1alpha1.DeployPath) { d.Path = p })
		if _, err := proposal.BuildRepositoryProposal(live, want, "j"); err != nil {
			t.Errorf("path %q: %v", p, err)
		}
	}
}

// The index of an entry moves when another one is removed, and the patch text
// with it.
func TestRepositoryOf_IsTheSameChangeAtAnyIndex(t *testing.T) {
	want := repo("shop", deployPath("new"))
	first := builtProposal(t, configOf(repo("shop")), want)
	second := builtProposal(t, configOf(repo("docs"), repo("shop")), want)
	if first.Spec.API.Requests[0].Body == second.Spec.API.Requests[0].Body {
		t.Fatal("both patches name the same index")
	}
	a, _ := proposal.RepositoryOf(first)
	b, _ := proposal.RepositoryOf(second)
	if diff := cmp.Diff(a, b); diff != "" {
		t.Errorf("the same change differs:\n%s", diff)
	}
	c, _ := proposal.RepositoryOf(builtProposal(t, configOf(repo("shop")), repo("shop", deployPath("other"))))
	if cmp.Equal(a, c) {
		t.Error("two different changes are equal")
	}
}

func TestRepositoryOf_OtherProposals(t *testing.T) {
	add := builtProposal(t, configOf(), repo("shop")).Spec.API.Requests[0]
	merge := add
	merge.PatchType, merge.Body = mergePatch, `{"spec":{"repositories":[]}}`
	mode := add
	mode.Body = `[{"op":"replace","path":"/spec/mode","value":"Enabled"}]`
	other := add
	other.APIVersion = "example.org/v1"
	git := proposalOf(add)
	git.Spec.Type = v1alpha1.ProposalTypeGit
	for name, p := range map[string]*v1alpha1.SREProposal{
		"two repository patches": proposalOf(add, add),
		"a merge patch":          proposalOf(merge),
		"a change of the mode":   proposalOf(mode),
		"another API group":      proposalOf(other),
		"no requests":            proposalOf(),
		"a Git proposal":         git,
	} {
		if got, ok := proposal.RepositoryOf(p); ok || proposal.IsRepositoryProposal(p) {
			t.Errorf("%s is the repository proposal %+v", name, got)
		}
	}
	if !proposal.IsRepositoryProposal(proposalOf(add)) {
		t.Error("the built patch is not a repository proposal")
	}
}

func TestTouchesRepositories(t *testing.T) {
	patch := func(pt v1alpha1.PatchType, body string) v1alpha1.RequestFields {
		return req("patch", "kaddie.org/v1alpha1", "sreconfigs", "", "default", pt, body).RequestFields
	}
	for _, tt := range []struct {
		name string
		req  v1alpha1.RequestFields
		want bool
	}{
		{"an entry appended", patch(jsonPatch, `[{"op":"add","path":"/spec/repositories/-","value":{}}]`), true},
		{"an entry removed", patch(jsonPatch, `[{"op":"remove","path":"/spec/repositories/0"}]`), true},
		{"the list replaced", patch(jsonPatch, `[{"op":"replace","path":"/spec/repositories","value":[]}]`), true},
		{"the spec replaced", patch(jsonPatch, `[{"op":"replace","path":"/spec","value":{"mode":"Enabled"}}]`), true},
		{"the object replaced", patch(jsonPatch, `[{"op":"replace","path":"","value":{}}]`), true},
		{"an entry moved away", patch(jsonPatch, `[{"op":"move","from":"/spec/repositories/0","path":"/metadata/x"}]`), true},
		{"after another operation", patch(jsonPatch, `[{"op":"replace","path":"/spec/mode","value":"Enabled"},{"op":"remove","path":"/spec/repositories/0"}]`), true},
		{"a merge patch of the list", patch(mergePatch, `{"spec":{"repositories":null}}`), true},
		{"a merge patch that removes the spec", patch(mergePatch, `{"spec":null}`), true},
		{"a JSON Patch of the mode", patch(jsonPatch, `[{"op":"replace","path":"/spec/mode","value":"Enabled"}]`), false},
		{"only a test of an entry", patch(jsonPatch, `[{"op":"test","path":"/spec/repositories/0/name","value":"x"}]`), false},
		{"a field with a longer name", patch(jsonPatch, `[{"op":"add","path":"/spec/repositoriesX","value":1}]`), false},
		{"a merge patch of the mode", patch(mergePatch, `{"spec":{"mode":"Enabled"}}`), false},
		{"a merge patch of the labels", patch(mergePatch, `{"metadata":{"labels":{"a":"b"}}}`), false},
		{"another SREConfig", req("patch", "kaddie.org/v1alpha1", "sreconfigs", "", "other", mergePatch, `{"spec":{"repositories":[]}}`).RequestFields, false},
		{"another kind", req("patch", "example.org/v1", "sreconfigs", "", "default", mergePatch, `{"spec":{"repositories":[]}}`).RequestFields, false},
		{"a delete", req("delete", "kaddie.org/v1alpha1", "sreconfigs", "", "default", "", "").RequestFields, false},
	} {
		if got := proposal.TouchesRepositories(tt.req); got != tt.want {
			t.Errorf("%s: %v, want %v", tt.name, got, tt.want)
		}
	}
}
