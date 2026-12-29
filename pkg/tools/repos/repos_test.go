package repos_test

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	apiextensionsv1 "k8s.io/apiextensions-apiserver/pkg/apis/apiextensions/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/redact"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/git"
	"github.com/kaddieorg/kaddie/pkg/tools/repos"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

type noCRDs struct{}

func (noCRDs) CRD(context.Context, schema.GroupKind) (*apiextensionsv1.CustomResourceDefinition, error) {
	return nil, nil
}

// tools builds the two tools on a git source that reads from host, whose
// credential is in place, with registered in the SREConfig.
func tools(t *testing.T, host *githost.Host, registered ...v1alpha1.Repository) map[string]catalog.Builtin {
	t.Helper()
	creds := t.TempDir()
	if err := os.WriteFile(filepath.Join(creds, "127.0.0.1"), []byte(githost.Token), 0o600); err != nil {
		t.Fatal(err)
	}
	read := func(context.Context) ([]v1alpha1.Repository, error) { return registered, nil }
	log := slog.New(slog.NewJSONHandler(io.Discard, nil))
	service := git.NewService(git.Deps{
		Repositories: read,
		Credentials:  gitrepo.NewCredentials(creds, "kaddie-git-credentials"),
		NewClient: func(u *url.URL) (*egress.Client, error) {
			c, err := egress.New(egress.Config{URL: u, ClusterDomain: "cluster.local", CA: host.CA(), AllowLoopback: true})
			if err == nil {
				t.Cleanup(c.CloseIdleConnections)
			}
			return c, err
		},
		Halted:   func(context.Context) bool { return false },
		CacheDir: t.TempDir(), CacheBytes: 1 << 20,
		Log: log,
	})
	red, err := redact.New(redact.Config{Key: []byte(strings.Repeat("k", 40)), CRDs: noCRDs{}})
	if err != nil {
		t.Fatal(err)
	}
	out := map[string]catalog.Builtin{}
	for _, b := range repos.Tools(repos.Deps{Repositories: read, Git: service, GitCredentialsSecret: "kaddie-git-credentials", Redactor: red, Log: log}) {
		out[b.Def.WireName] = b
	}
	if _, err := catalog.New([]catalog.Builtin{out["list_repositories"], out["list_deploy_paths"]}, nil, nil); err != nil {
		t.Fatal(err)
	}
	return out
}

type row struct {
	Name, URL, TargetBranch, TipSHA, Reason, Message string
	Credential, TipReadable                          bool
}

func list(t *testing.T, ctx context.Context, tool catalog.Builtin) map[string]row {
	t.Helper()
	res, err := tool.Handle(ctx, catalog.Call{Args: json.RawMessage(`{}`)})
	if err != nil {
		t.Fatal(err)
	}
	if res.ClusterWide || len(res.Namespaces) != 0 || len(res.Objects) != 0 {
		t.Errorf("attribution = %+v, want none", res.Attribution)
	}
	var out struct{ Repositories []row }
	if err := json.Unmarshal([]byte(res.Content), &out); err != nil {
		t.Fatalf("%v\n%s", err, res.Content)
	}
	rows := map[string]row{}
	for _, r := range out.Repositories {
		rows[r.Name] = r
	}
	return rows
}

func registration(name, rawURL string) v1alpha1.Repository {
	return v1alpha1.Repository{Name: name, URL: rawURL, TargetBranch: "main"}
}

func TestListRepositories_EachRowSaysWhetherItsTipCanBeRead(t *testing.T) {
	host := githost.New(t)
	sha := host.Repo(t, "ok.git").Commit("a.yaml", "a: 1\n")
	host.Repo(t, "denied.git").Commit("a.yaml", "a: 1\n")
	host.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/denied.git/") {
			w.WriteHeader(http.StatusUnauthorized)
			return true
		}
		return false
	}
	nokey := strings.Replace(host.URL, "127.0.0.1", "localhost", 1) + "/ok.git"
	branchless := registration("branchless", host.URL+"/ok.git")
	branchless.TargetBranch = "release"
	all := tools(t, host,
		registration("ok", host.URL+"/ok.git"),
		registration("nokey", nokey),
		registration("denied", host.URL+"/denied.git"),
		registration("unreachable", "https://127.0.0.1:1/x.git"),
		registration("ssh", "git@git.example.com:org/x.git"),
		branchless,
	)

	rows := list(t, context.Background(), all["list_repositories"])
	if got, want := rows["ok"], (row{Name: "ok", URL: host.URL + "/ok.git", TargetBranch: "main", Credential: true, TipReadable: true, TipSHA: sha.String()}); got != want {
		t.Errorf("readable: %+v, want %+v", got, want)
	}
	for name, want := range map[string]struct {
		credential bool
		reason     string
	}{
		"nokey":       {false, api.ReasonNoGitCredential},
		"denied":      {true, api.ReasonSourceAuthFailed},
		"unreachable": {true, api.ReasonSourceUnavailable},
		"ssh":         {false, api.ReasonInvalidArguments},
		"branchless":  {true, api.ReasonNotFound},
	} {
		got := rows[name]
		if got.TipReadable || got.TipSHA != "" || got.Credential != want.credential || got.Reason != want.reason || got.Message == "" {
			t.Errorf("%s: %+v, want credential %v, unreadable with %s and a message", name, got, want.credential, want.reason)
		}
	}
}

func TestListRepositories_AHostThatDoesNotAnswerCostsOnlyItsRow(t *testing.T) {
	host := githost.New(t)
	host.Repo(t, "ok.git").Commit("a.yaml", "a: 1\n")
	release := make(chan struct{})
	t.Cleanup(func() { close(release) })
	host.Intercept = func(_ http.ResponseWriter, r *http.Request) bool {
		if strings.HasPrefix(r.URL.Path, "/slow") {
			<-release
			return true
		}
		return false
	}
	registered := []v1alpha1.Repository{registration("ok", host.URL+"/ok.git")}
	// More slow repositories than are checked at once, so some never get a turn.
	for _, name := range []string{"slow1", "slow2", "slow3", "slow4", "slow5"} {
		registered = append(registered, registration(name, host.URL+"/"+name+".git"))
	}
	all := tools(t, host, registered...)

	const callTimeout = 4 * time.Second
	ctx, cancel := context.WithTimeout(context.Background(), callTimeout)
	defer cancel()
	rows := list(t, ctx, all["list_repositories"])
	if ctx.Err() != nil {
		t.Fatal("the answer came after the call's deadline")
	}
	if len(rows) != len(registered) {
		t.Fatalf("%d rows, want %d", len(rows), len(registered))
	}
	for name, r := range rows {
		if name != "ok" && (r.TipReadable || r.Reason != api.ReasonTimeout) {
			t.Errorf("%s: %+v, want Timeout", name, r)
		}
	}
}

func TestListRepositories_NothingRegistered(t *testing.T) {
	res, err := tools(t, githost.New(t))["list_repositories"].Handle(context.Background(), catalog.Call{Args: json.RawMessage(`{}`)})
	if err != nil || res.Content != `{"repositories":[]}` {
		t.Errorf("%q, %v", res.Content, err)
	}
}

func TestListDeployPaths(t *testing.T) {
	const password = "s3cr3tP4ssw0rdValue" // a planted test secret
	withPaths := registration("apps", "https://git.example.com/org/apps.git")
	withPaths.DeployPaths = []v1alpha1.DeployPath{
		{Name: "api", Path: "charts/api", Tool: "Helm", Namespace: "payments", ExtraArgs: []string{"--name-template", "api", "--values", "values-prod.yaml"}},
		{Name: "raw", Path: ".", Tool: "Plain", ExtraArgs: []string{"--set=dsn=postgres://app:" + password + "@db:5432/orders", "--set", "auth.password=" + password + "2"}},
	}
	all := tools(t, githost.New(t), withPaths, registration("empty", "https://git.example.com/org/empty.git"))
	call := func(repository string) (string, error) {
		res, err := all["list_deploy_paths"].Handle(context.Background(), catalog.Call{Args: json.RawMessage(`{"repository":"` + repository + `"}`)})
		return res.Content, err
	}

	content, err := call("apps")
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Repository  string
		DeployPaths []v1alpha1.DeployPath
	}
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		t.Fatalf("%v\n%s", err, content)
	}
	if out.Repository != "apps" || len(out.DeployPaths) != 2 {
		t.Fatalf("%s", content)
	}
	got, want := out.DeployPaths[0], withPaths.DeployPaths[0]
	if got.Name != want.Name || got.Path != want.Path || got.Tool != want.Tool || got.Namespace != want.Namespace || strings.Join(got.ExtraArgs, " ") != strings.Join(want.ExtraArgs, " ") {
		t.Errorf("first path = %+v, want %+v", got, want)
	}
	if strings.Contains(content, password) || !strings.Contains(content, "<redacted:") {
		t.Errorf("a password in extraArgs left unredacted:\n%s", content)
	}

	if content, err := call("empty"); err != nil || content != `{"repository":"empty","deployPaths":[]}` {
		t.Errorf("no deploy paths: %q, %v", content, err)
	}
	var refused *api.Error
	if _, err := call("nope"); !errors.As(err, &refused) || refused.Reason != api.ReasonRepositoryNotRegistered {
		t.Errorf("unregistered: %v", err)
	}
}
