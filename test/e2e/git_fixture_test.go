//go:build e2e

package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

const (
	giteaNamespace = "kaddie-e2e-gitea" // in the manifest; each test adds a suffix
	giteaService   = "gitea"
	giteaPort      = 3000
	giteaUser      = "e2e-admin"

	gitCredentials = "kaddie-git-credentials"

	listRepoFiles = "git__list_repo_files"
	readRepoFile  = "git__read_repo_file"
)

// gitea is the git host of test/infra/gitea: a real server with private
// repositories, which kaddie-tools reads with a token that can only read.
type gitea struct {
	namespace string
	host      string // the Service's name in the cluster
	api       string // host:port of a port-forward
	password  string
	token     string
}

// startGitea runs a fresh Gitea until the test ends. It needs the image that
// test/infra/e2e-images.sh loads, so it skips the test when that hasn't run.
// Each has a host name of its own, because CoreDNS serves a deleted Service's
// address for up to 30 s. Start it before kaddie-tools looks the name up:
// CoreDNS caches a missing name too.
func startGitea(t *testing.T) *gitea {
	t.Helper()
	splitImage(t, toolsImageEnv)
	ns := fmt.Sprintf("%s-%x", giteaNamespace, time.Now().UnixNano())
	g := &gitea{namespace: ns, host: giteaService + "." + ns + ".svc", password: randomB64(t, 24)}
	manifest := filepath.Join(t.TempDir(), "gitea.yaml")
	writeE2EFile(t, manifest, strings.ReplaceAll(string(mustReadFile(t, testutil.Path("test", "infra", "gitea", "gitea.yaml"))), giteaNamespace, ns))
	t.Cleanup(func() {
		if _, err := kubectlE("delete", "namespace", ns, "--ignore-not-found", "--timeout=3m"); err != nil {
			t.Errorf("deleting Gitea: %v", err)
		}
	})
	kubectl(t, "apply", "-f", manifest)
	if _, err := kubectlE("-n", ns, "rollout", "status", "deploy/"+giteaService, "--timeout=3m"); err != nil {
		desc, _ := kubectlE("-n", ns, "describe", "pods")
		logs, _ := kubectlE("-n", ns, "logs", "deploy/"+giteaService, "--tail=40")
		t.Fatalf("%v\n%s\n%s", err, tail(desc, 30), logs)
	}
	if _, err := kubectlE("-n", ns, "exec", "deploy/"+giteaService, "--", "gitea", "admin", "user", "create",
		"--username="+giteaUser, "--password="+g.password, "--email=e2e@example.com", "--admin", "--must-change-password=false"); err != nil {
		t.Fatal(strings.ReplaceAll(err.Error(), g.password, "[password]"))
	}
	g.api = portForwardIn(t, ns, "svc/"+giteaService, giteaPort)
	var token struct {
		SHA1 string `json:"sha1"`
	}
	g.do(t, http.MethodPost, "/users/"+giteaUser+"/tokens", map[string]any{"name": "kaddie", "scopes": []string{"read:repository"}}, &token)
	if g.token = token.SHA1; g.token == "" {
		t.Fatal("Gitea returned no token")
	}
	return g
}

// request calls Gitea's API as the user, with a password or a token.
func (g *gitea) request(t *testing.T, password, method, path string, body any) (int, []byte) {
	t.Helper()
	var sent io.Reader
	if body != nil {
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		sent = bytes.NewReader(raw)
	}
	req, err := http.NewRequest(method, "http://"+g.api+"/api/v1"+path, sent)
	if err != nil {
		t.Fatal(err)
	}
	req.SetBasicAuth(giteaUser, password)
	req.Header.Set("Content-Type", "application/json")
	res, err := (&http.Client{Timeout: 30 * time.Second}).Do(req)
	if err != nil {
		t.Fatalf("%s %s: %v", method, path, err)
	}
	defer res.Body.Close()
	b, _ := io.ReadAll(res.Body)
	return res.StatusCode, b
}

func (g *gitea) do(t *testing.T, method, path string, body, out any) {
	t.Helper()
	code, b := g.request(t, g.password, method, path, body)
	if code/100 != 2 {
		t.Fatalf("Gitea answered %s %s with %d: %s", method, path, code, b)
	}
	if err := json.Unmarshal(b, out); err != nil {
		t.Fatalf("Gitea's answer to %s %s: %v", method, path, err)
	}
}

// gitFile is one change of a commit: a new file, or with sha the blob's
// replacement or removal.
type gitFile struct {
	Operation string `json:"operation"`
	Path      string `json:"path"`
	Content   string `json:"content,omitempty"`
	SHA       string `json:"sha,omitempty"`
}

func newFile(path, content string) gitFile {
	return gitFile{Operation: "create", Path: path, Content: base64.StdEncoding.EncodeToString([]byte(content))}
}

// repository makes a private repository with a README on main and one commit
// of files, and returns that commit.
func (g *gitea) repository(t *testing.T, name string, files ...gitFile) (commit string) {
	t.Helper()
	g.do(t, http.MethodPost, "/user/repos", map[string]any{"name": name, "private": true, "auto_init": true, "default_branch": "main"}, &struct{}{})
	return g.commit(t, name, "main", files...)
}

// commit commits files on top of main: to main itself, or to a new branch.
func (g *gitea) commit(t *testing.T, repository, branch string, files ...gitFile) (commit string) {
	t.Helper()
	body := map[string]any{"message": "e2e", "branch": "main", "files": files}
	if branch != "main" {
		body["new_branch"] = branch
	}
	var out struct {
		Commit struct {
			SHA string `json:"sha"`
		} `json:"commit"`
	}
	g.do(t, http.MethodPost, "/repos/"+giteaUser+"/"+repository+"/contents", body, &out)
	if out.Commit.SHA == "" {
		t.Fatal("Gitea returned no commit")
	}
	return out.Commit.SHA
}

// blob is the SHA of a file on main, which a change to it has to name.
func (g *gitea) blob(t *testing.T, repository, path string) string {
	t.Helper()
	var out struct {
		SHA string `json:"sha"`
	}
	g.do(t, http.MethodGet, "/repos/"+giteaUser+"/"+repository+"/contents/"+path, nil, &out)
	return out.SHA
}

// tokenReads is a file at any ref, read with the token kaddie-tools has.
func (g *gitea) tokenReads(t *testing.T, repository, ref, path string) string {
	t.Helper()
	code, b := g.request(t, g.token, http.MethodGet, "/repos/"+giteaUser+"/"+repository+"/raw/"+path+"?ref="+ref, nil)
	if code != http.StatusOK {
		t.Fatalf("reading %s of %s at %s with the token: %d %s", path, repository, ref, code, b)
	}
	return string(b)
}

// entry is the registration of a repository's main branch.
func (g *gitea) entry(name string, paths ...v1.DeployPath) v1.Repository {
	return v1.Repository{Name: name, URL: fmt.Sprintf("http://%s:%d/%s/%s.git", g.host, giteaPort, giteaUser, name), TargetBranch: "main", DeployPaths: paths}
}

func (g *gitea) credentials() *corev1.Secret {
	return &corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: gitCredentials, Namespace: systemNamespace}, StringData: map[string]string{g.host: g.token}}
}

// giveCredentials creates the Secret until the test ends. Before an install,
// the first kaddie-tools pod mounts it at once.
func (g *gitea) giveCredentials(t *testing.T) {
	t.Helper()
	t.Cleanup(func() { deleteIfPresent(t, g.credentials()) })
	upsertSecret(t, g.credentials())
}

// registerRepositories makes repos the registered repositories until the test ends.
func registerRepositories(t *testing.T, repos ...v1.Repository) {
	t.Helper()
	t.Cleanup(func() { updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Repositories = nil }) })
	updateSREConfig(t, func(c *v1.SREConfig) { c.Spec.Repositories = repos })
}

// repoTools calls the repository tools as the agent does and keeps every
// answer, a refusal's included.
type repoTools struct {
	*toolsCaller
	answers []string
}

func (c *repoTools) try(t *testing.T, tool string, args map[string]any) (string, *api.Error) {
	t.Helper()
	raw, err := json.Marshal(args)
	if err != nil {
		t.Fatal(err)
	}
	res, e := c.call(t, e2eIDs, tool, string(raw))
	if e != nil {
		details, _ := json.Marshal(e.Details)
		c.answers = append(c.answers, e.Message+"\n"+string(details))
		return "", e
	}
	c.answers = append(c.answers, res.Content)
	return res.Content, nil
}

func (c *repoTools) must(t *testing.T, tool string, args map[string]any) string {
	t.Helper()
	content, e := c.try(t, tool, args)
	if e != nil {
		t.Fatalf("%s %v: %v", tool, args, e)
	}
	return content
}

func (c *repoTools) refused(t *testing.T, tool string, args map[string]any, reason string) {
	t.Helper()
	if content, e := c.try(t, tool, args); e == nil || e.Reason != reason {
		t.Errorf("%s %v = %q, %v, want %s", tool, args, content, e, reason)
	}
}

// holdNone fails if any answer so far holds one of markers.
func (c *repoTools) holdNone(t *testing.T, markers ...string) {
	t.Helper()
	for _, a := range c.answers {
		for _, m := range markers {
			if strings.Contains(a, m) {
				t.Errorf("an answer holds %q:\n%s", m, a)
			}
		}
	}
}

func inRepo(repository, path string) map[string]any {
	return map[string]any{"repository": repository, "path": path}
}

type repoRow struct {
	Name        string `json:"name"`
	Credential  bool   `json:"credential"`
	TipReadable bool   `json:"tipReadable"`
	TipSHA      string `json:"tipSHA"`
	Reason      string `json:"reason"`
}

// row is list_repositories' row of a repository, or the zero row.
func (c *repoTools) row(t *testing.T, repository string) repoRow {
	t.Helper()
	content := c.must(t, "list_repositories", map[string]any{})
	var out struct {
		Repositories []repoRow `json:"repositories"`
	}
	if err := json.Unmarshal([]byte(content), &out); err != nil {
		t.Fatalf("%v\n%s", err, content)
	}
	if i := slices.IndexFunc(out.Repositories, func(r repoRow) bool { return r.Name == repository }); i >= 0 {
		return out.Repositories[i]
	}
	return repoRow{}
}

// files lists the paths and kinds at the root, and the commit they are from.
func (c *repoTools) files(t *testing.T, repository string) (tip string, kinds map[string]gitrepo.Kind) {
	t.Helper()
	content := c.must(t, listRepoFiles, inRepo(repository, ""))
	var out struct {
		TipSHA    string          `json:"tipSHA"`
		Truncated bool            `json:"truncated"`
		Entries   []gitrepo.Entry `json:"entries"`
	}
	if err := json.Unmarshal([]byte(content), &out); err != nil || out.Truncated {
		t.Fatalf("list_repo_files: %v\n%s", err, content)
	}
	kinds = map[string]gitrepo.Kind{}
	for _, e := range out.Entries {
		kinds[e.Path] = e.Kind
	}
	return out.TipSHA, kinds
}
