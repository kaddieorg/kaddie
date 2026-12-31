package propose_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/propose"
)

// fakeGit has a credential for git.example.com only.
type fakeGit struct{ propose.Git }

func (fakeGit) CheckURL(rawURL string) error {
	if !strings.HasPrefix(rawURL, "https://") {
		return errors.New("the URL must start with https://")
	}
	return nil
}

func (fakeGit) HasCredential(rawURL string) bool {
	return strings.HasPrefix(rawURL, "https://git.example.com/")
}

const (
	shopPath = `{"name":"shop","path":"deploy","tool":"Helm","extraArgs":["--set","replicas=2"]}`
	newPath  = `{"name":"new","path":"new","tool":"Plain"}`
)

func withRepositories(r ...v1alpha1.Repository) option {
	return func(c *rigConfig) { c.repos = r }
}

func registeredAs(name string) v1alpha1.Repository {
	return v1alpha1.Repository{Name: name, URL: "https://git.example.com/" + name + ".git", TargetBranch: "main",
		DeployPaths: []v1alpha1.DeployPath{{Name: "shop", Path: "deploy", Tool: "Helm", ExtraArgs: []string{"--set", "replicas=2"}}}}
}

func configPatch(pt v1alpha1.PatchType, body string) v1alpha1.RequestFields {
	return v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbPatch, APIVersion: "kaddie.org/v1alpha1", Resource: "sreconfigs", Name: "default", PatchType: pt, Body: body}
}

func addRepository(name, url, branch, paths string) v1alpha1.RequestFields {
	return configPatch(v1alpha1.PatchTypeJSONPatch, fmt.Sprintf(
		`[{"op":"add","path":"/spec/repositories/-","value":{"name":%q,"url":%q,"targetBranch":%q,"deployPaths":[%s]}}]`, name, url, branch, paths))
}

func setDeployPaths(index int, name, paths string) v1alpha1.RequestFields {
	return configPatch(v1alpha1.PatchTypeJSONPatch, fmt.Sprintf(
		`[{"op":"test","path":"/spec/repositories/%d/name","value":%q},{"op":"replace","path":"/spec/repositories/%d/deployPaths","value":[%s]}]`, index, name, index, paths))
}

func TestARepositoryRequestNeedsNoRiskExplanation(t *testing.T) {
	r := newRig(t, withRepositories(registeredAs("docs"), registeredAs("shop")))
	add := addRepository("web", "https://git.example.com/web.git", "main", newPath)
	add.Body = " " + strings.Replace(add.Body, `"op":"add",`, `"op": "add", `, 1)
	for _, req := range []v1alpha1.RequestFields{add, setDeployPaths(1, "shop", shopPath+","+newPath), setDeployPaths(0, "docs", "")} {
		pc := r.mustPropose(proposeArgs("", req))
		if pc.HighRiskReason != "" || strings.Contains(pc.Message, "from git") {
			t.Errorf("%s: flagged %q, message %q", req.Body, pc.HighRiskReason, pc.Message)
		}
	}
	var bodies []string
	for _, p := range r.stored() {
		bodies = append(bodies, p.Spec.API.Requests[0].Body)
	}
	for _, want := range []string{
		`[{"op":"add","path":"/spec/repositories/-","value":{"name":"web","url":"https://git.example.com/web.git","targetBranch":"main","deployPaths":[` + newPath + `]}}]`,
		setDeployPaths(1, "shop", shopPath+","+newPath).Body, setDeployPaths(0, "docs", "").Body,
	} {
		if !slices.Contains(bodies, want) {
			t.Errorf("stored bodies %q lack %s", bodies, want)
		}
	}
}

func TestARepositoryRequestThatCannotWorkIsRefused(t *testing.T) {
	const shopURL = "https://git.example.com/shop.git"
	for _, tt := range []struct {
		name         string
		req          v1alpha1.RequestFields
		reason, says string
	}{
		{"a malformed deploy path", addRepository("web", "https://git.example.com/web.git", "main", `{"name":"x","path":"../x","tool":"Plain"}`), api.ReasonInvalidArguments, "malformed deploy path"},
		{"a malformed new deploy path", setDeployPaths(1, "shop", `{"name":"x","path":"/x","tool":"Plain"}`), api.ReasonInvalidArguments, "malformed deploy path"},
		{"a URL git isn't read over", addRepository("web", "ssh://git.example.com/web.git", "main", ""), api.ReasonInvalidArguments, "must start with https://"},
		{"a host with no credential", addRepository("web", "https://other.example.com/web.git", "main", ""), api.ReasonNoGitCredential, "kaddie-git-credentials"},
		{"the name with another URL", addRepository("shop", "https://git.example.com/fork.git", "main", ""), api.ReasonInvalidArguments, `"shop" has the URL ` + shopURL},
		{"the URL under another name", addRepository("store", shopURL, "main", ""), api.ReasonInvalidArguments, `"shop" has the URL ` + shopURL},
		{"another target branch", addRepository("shop", shopURL, "release", newPath), api.ReasonInvalidArguments, `"shop" has "main"`},
		{"an entry as it is", addRepository("shop", shopURL, "main", shopPath), api.ReasonInvalidArguments, "already registered with these deploy paths"},
		{"deploy paths as they are", setDeployPaths(1, "shop", shopPath), api.ReasonInvalidArguments, "already registered with these deploy paths"},
		{"a redaction placeholder", setDeployPaths(1, "shop", `{"name":"shop","path":"deploy","tool":"Helm","extraArgs":["--set","dsn=<redacted:uri-password:ab12cd34>"]}`), api.ReasonInvalidArguments, "redaction placeholder"},
		{"an add of a registered entry", addRepository("shop", shopURL, "main", newPath), api.ReasonInvalidArguments, setDeployPaths(1, "shop", newPath).Body},
		{"a stale index", setDeployPaths(0, "shop", newPath), api.ReasonInvalidArguments, setDeployPaths(1, "shop", newPath).Body},
		{"an index past the end", setDeployPaths(7, "shop", newPath), api.ReasonInvalidArguments, setDeployPaths(1, "shop", newPath).Body},
		{"a stale name", setDeployPaths(1, "store", newPath), api.ReasonInvalidArguments, setDeployPaths(1, "shop", newPath).Body},
		{"a name and an index nobody registered", setDeployPaths(7, "store", newPath), api.ReasonInvalidArguments, `no repository is registered as "store"`},
	} {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, withRepositories(registeredAs("docs"), registeredAs("shop")))
			for _, explanation := range []string{"", "KaddieGroup, RedactedPlaceholder: needed now"} {
				_, e := r.propose(proposeArgs(explanation, tt.req))
				if e == nil || e.Reason != tt.reason || !strings.Contains(e.Message, tt.says) {
					t.Errorf("explanation %q: %v, want %s naming %s", explanation, e, tt.reason, tt.says)
				}
			}
			r.wantNothingCreated()
		})
	}
}

func TestAnyOtherPatchOfTheRepositoriesIsRefusedWithBothBodies(t *testing.T) {
	add := addRepository("web", "https://git.example.com/web.git", "main", "")
	for name, reqs := range map[string][]v1alpha1.RequestFields{
		"a merge patch of the list": {configPatch(v1alpha1.PatchTypeMergePatch, `{"spec":{"repositories":[]}}`)},
		"a removed entry":           {configPatch(v1alpha1.PatchTypeJSONPatch, `[{"op":"remove","path":"/spec/repositories/0"}]`)},
		"no test of the name":       {configPatch(v1alpha1.PatchTypeJSONPatch, `[{"op":"replace","path":"/spec/repositories/0/deployPaths","value":[]}]`)},
		"an entry and the mode":     {configPatch(v1alpha1.PatchTypeJSONPatch, strings.TrimSuffix(add.Body, "]")+`,{"op":"replace","path":"/spec/mode","value":"Enabled"}]`)},
		"two repository patches":    {add, addRepository("api", "https://git.example.com/api.git", "main", "")},
		"beside another object":     {add, patchOf("apps/v1", "deployments", "api")},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t, withRepositories(registeredAs("shop")))
			_, e := r.propose(proposeArgs("KaddieGroup: needed now", reqs...))
			if e == nil || e.Reason != api.ReasonInvalidArguments || !strings.Contains(e.Message, `"path":"/spec/repositories/-"`) || !strings.Contains(e.Message, `"path":"/spec/repositories/N/deployPaths"`) {
				t.Errorf("err = %v, want InvalidArguments with both bodies", e)
			}
			r.wantNothingCreated()
		})
	}
}

func TestAnotherPatchOfSREConfigStillNeedsARiskExplanation(t *testing.T) {
	mode := configPatch(v1alpha1.PatchTypeMergePatch, `{"spec":{"mode":"ExecutionPaused"}}`)
	r := newRig(t)
	if _, e := r.propose(proposeArgs("", mode)); e == nil || e.Reason != api.ReasonRiskExplanationRequired {
		t.Errorf("err = %v, want RiskExplanationRequired", e)
	}
	r.wantNothingCreated()
	if pc := r.mustPropose(proposeArgs("KaddieGroup: pause it", mode)); pc.HighRiskReason != "KaddieGroup" {
		t.Errorf("flagged %q", pc.HighRiskReason)
	}
}

// The index of an entry moves as others come and go, and the patch with it.
func TestTheSameRepositoryChangeIsADuplicateAtAnyIndex(t *testing.T) {
	body, err := json.Marshal(setDeployPaths(4, "shop", newPath))
	if err != nil {
		t.Fatal(err)
	}
	var moved v1alpha1.APIRequest
	if err := json.Unmarshal(body, &moved); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct{ phase, says, state string }{{"", "an identical proposal already exists", "Open"}, {"Dismissed", "declined", "Dismissed"}} {
		before := existing(t, "proposal-before", func(p *v1alpha1.SREProposal) {
			p.Spec.API.Requests = []v1alpha1.APIRequest{moved}
			if tt.phase != "" {
				p.Status.Execution = &v1alpha1.ExecutionStatus{Phase: v1alpha1.ExecutionPhase(tt.phase)}
			}
		})
		r := newRig(t, withRepositories(registeredAs("shop")), withObjects(before))
		_, e := r.propose(proposeArgs("", setDeployPaths(0, "shop", newPath)))
		if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != "proposal-before" || e.Details["state"] != tt.state || !strings.Contains(e.Message, tt.says) {
			t.Errorf("%s: %+v, want Duplicate", tt.state, e)
		}
		if n := len(r.stored()); n != 1 {
			t.Errorf("%s: %d proposals, want only the one from before", tt.state, n)
		}
	}
}
