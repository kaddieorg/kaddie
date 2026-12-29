//go:build envtest

package envtest

import (
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"

	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/app"
)

// gitHost has a credential and no address: nothing here fetches from it.
const gitHost = "git.example.invalid"

func repositoryArgs(t *testing.T, name, url, branch string, paths ...v1.DeployPath) string {
	t.Helper()
	b, err := json.Marshal(map[string]any{
		"name": name, "url": url, "targetBranch": branch,
		"deployPaths": append([]v1.DeployPath{}, paths...), "justification": "the api is deployed from it",
	})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func registeredRepositories(t *testing.T) []v1.Repository {
	t.Helper()
	var cfg v1.SREConfig
	if err := k8s.Get(ctx, client.ObjectKey{Name: v1.SREConfigName}, &cfg); err != nil {
		t.Fatal(err)
	}
	return cfg.Spec.Repositories
}

func TestGT22_ProposeRepositoryRegistersARepositoryWhenAnOperatorExecutesIt(t *testing.T) {
	deleteSREConfig(t)
	grantPropose(t)
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, gitHost), []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	ids := api.IDs{Session: "ses-gt22", Run: "run-gt22"}
	r := &proposeRig{ids: ids, toolsRig: newToolsRig(t, func(c *app.Config) { c.GitCredentialsDir, c.GitCredentialsSecret = creds, "kaddie-git-credentials" })}
	t.Cleanup(func() {
		for _, p := range r.mine(t) {
			_ = k8s.Delete(ctx, &p)
		}
	})
	ui := newUIRig(t, "gt22", nil)
	token, _ := uiOperator(t, "gt22", append(operatorRules(), rule("kaddie.org", []string{"patch"}, "sreconfigs"))...)

	const url = "https://" + gitHost + "/org/infra.git"
	api1 := v1.DeployPath{Name: "api", Path: "charts/api", Tool: "Helm", Namespace: "payments", ExtraArgs: []string{"--name-template", "api"}}
	worker := v1.DeployPath{Name: "worker", Path: "k8s/worker", Tool: "Kustomize"}

	propose := func(args string) api.ProposalCreated {
		t.Helper()
		res, e := r.call("propose_repository", args)
		if e != nil {
			t.Fatalf("propose_repository %s: %v", args, e)
		}
		var pc api.ProposalCreated
		if err := json.Unmarshal([]byte(res.Content), &pc); err != nil || res.ContentType != api.ContentTypeProposalCreated {
			t.Fatalf("not a ProposalCreated: %v %s\n%s", err, res.ContentType, res.Content)
		}
		if pc.HighRiskReason != "" {
			t.Errorf("flagged %s", pc.HighRiskReason)
		}
		return pc
	}
	refused := func(what, args, reason, message string) (details map[string]any) {
		t.Helper()
		before := len(r.mine(t))
		_, e := r.call("propose_repository", args)
		if e == nil || e.Reason != reason || !strings.Contains(e.Message, message) {
			t.Fatalf("%s: %v, want %s naming %q", what, e, reason, message)
		}
		if n := len(r.mine(t)); n != before {
			t.Errorf("%s: a proposal was created", what)
		}
		return e.Details
	}
	execute := func(name string) {
		t.Helper()
		pv := ui.preview(t, token, name)
		if pv.HighRisk || len(pv.Requests) != 1 || !pv.Requests[0].DryRun.OK {
			t.Fatalf("preview = %+v", pv)
		}
		if resp := ui.execute(t, token, name, confirmed(pv, false)); resp.Phase != "Executed" {
			t.Fatalf("execute = %+v", resp)
		}
	}

	refused("a host with no key", repositoryArgs(t, "other", "https://other.example.invalid/org/x.git", "main"), api.ReasonNoGitCredential, "kaddie-git-credentials")
	refused("an ssh URL", repositoryArgs(t, "infra", "git@"+gitHost+":org/infra.git", "main"), api.ReasonInvalidArguments, "https://")
	refused("http outside the cluster", repositoryArgs(t, "infra", "http://"+gitHost+"/org/infra.git", "main"), api.ReasonInvalidArguments, "https://")
	refused("credentials in the URL", repositoryArgs(t, "infra", "https://bot:pw@"+gitHost+"/org/infra.git", "main"), api.ReasonInvalidArguments, "credentials must not appear")
	refused("a path out of the repository", repositoryArgs(t, "infra", url, "main", v1.DeployPath{Name: "x", Path: "../x", Tool: "Plain"}), api.ReasonInvalidArguments, "malformed deploy path")
	refused("a redaction placeholder", repositoryArgs(t, "infra", url, "main",
		v1.DeployPath{Name: "x", Path: ".", Tool: "Helm", ExtraArgs: []string{"--set", "dsn=<redacted:uri-password:ab12cd34>"}}), api.ReasonInvalidArguments, "redaction placeholder")

	add := repositoryArgs(t, "infra", url, "main", api1)
	first := propose(add)
	if strings.Contains(first.Message, "from git") {
		t.Errorf("an unmarked SREConfig: %q", first.Message)
	}
	mine := r.mine(t)
	if len(mine) != 1 || mine[0].Name != first.Name || mine[0].Spec.SessionID != ids.Session || mine[0].Spec.RunID != ids.Run {
		t.Fatalf("stored = %+v", mine)
	}
	if req := mine[0].Spec.API.Requests; len(req) != 1 || req[0].Verb != "patch" || req[0].Resource != "sreconfigs" || req[0].Name != v1.SREConfigName ||
		req[0].PatchType != v1.PatchTypeJSONPatch || !strings.HasPrefix(req[0].Body, `[{"op":"add","path":"/spec/repositories/-"`) {
		t.Errorf("requests = %+v", req)
	}
	if d := refused("the same while open", add, api.ReasonDuplicate, first.Name); d["existing"] != first.Name || d["state"] != "Open" {
		t.Errorf("details = %v", d)
	}

	execute(first.Name)
	if got := registeredRepositories(t); len(got) != 1 || got[0].Name != "infra" || got[0].URL != url || got[0].TargetBranch != "main" ||
		len(got[0].DeployPaths) != 1 || got[0].DeployPaths[0].Path != "charts/api" {
		t.Fatalf("repositories = %+v", got)
	}
	// The running kaddie-tools lists it: nothing was restarted.
	list := r.mustCall(t, "list_repositories", `{}`)
	if !strings.Contains(list.Content, `"name":"infra"`) || !strings.Contains(list.Content, `"credential":true`) || !strings.Contains(list.Content, `"tipReadable":false`) {
		t.Errorf("list_repositories = %s", list.Content)
	}

	refused("the name with another URL", repositoryArgs(t, "infra", "https://"+gitHost+"/org/other.git", "main"), api.ReasonInvalidArguments, `"infra" has the URL `+url)
	refused("the URL under another name", repositoryArgs(t, "infra2", url, "main"), api.ReasonInvalidArguments, `"infra" has the URL `+url)
	refused("another target branch", repositoryArgs(t, "infra", url, "release", api1), api.ReasonInvalidArguments, `"infra" has "main"`)
	refused("nothing to change", add, api.ReasonInvalidArguments, "already registered with these deploy paths")

	paths := r.mustCall(t, "list_deploy_paths", `{"repository":"infra"}`)
	if !strings.Contains(paths.Content, `"extraArgs":["--name-template","api"]`) {
		t.Errorf("list_deploy_paths = %s", paths.Content)
	}
	replace := propose(repositoryArgs(t, "infra", url, "main", api1, worker))
	execute(replace.Name)
	if got := registeredRepositories(t); len(got) != 1 || len(got[0].DeployPaths) != 2 || got[0].DeployPaths[1].Name != "worker" {
		t.Fatalf("after replacing the deploy paths: %+v", got)
	}

	cat, err := r.client.Catalog(ctx, ids)
	if err != nil {
		t.Fatal(err)
	}
	if want := []api.Repository{{Name: "infra", TargetBranch: "main", DeployPaths: []api.DeployPath{
		{Name: "api", Path: "charts/api"}, {Name: "worker", Path: "k8s/worker"}}}}; !reflect.DeepEqual(cat.Repositories, want) {
		t.Errorf("the catalog lists %+v, want %+v", cat.Repositories, want)
	}

	const appsURL = "https://" + gitHost + "/org/apps.git"
	declined := propose(repositoryArgs(t, "apps", appsURL, "main"))
	if status, resp := ui.dismiss(t, token, declined.Name, declined.UID); status != 200 {
		t.Fatalf("dismiss: %d %+v", status, resp)
	}
	if d := refused("the same once declined", repositoryArgs(t, "apps", appsURL, "main"), api.ReasonDuplicate, "declined"); d["existing"] != declined.Name || d["state"] != "Dismissed" {
		t.Errorf("details = %v", d)
	}

	var cfg v1.SREConfig
	if err := k8s.Get(ctx, client.ObjectKey{Name: v1.SREConfigName}, &cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Annotations = map[string]string{"argocd.argoproj.io/tracking-id": "platform:kaddie.org/SREConfig:kaddie-system/default"}
	if err := k8s.Update(ctx, &cfg); err != nil {
		t.Fatal(err)
	}
	marked := propose(repositoryArgs(t, "web", "https://"+gitHost+"/org/web.git", "main"))
	if want := "Argo CD application `platform` deploys SREConfig/default from git, so a sync may remove this entry."; !strings.HasSuffix(marked.Message, want) {
		t.Errorf("message = %q, want it to end with %q", marked.Message, want)
	}
	execute(marked.Name)
	if got := registeredRepositories(t); len(got) != 2 || got[1].Name != "web" {
		t.Errorf("repositories = %+v", got)
	}
	if again := propose(repositoryArgs(t, "infra", url, "main", worker)); !strings.Contains(again.Message, "so a sync may undo this change") {
		t.Errorf("message = %q", again.Message)
	}
}
