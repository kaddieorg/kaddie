//go:build e2e

package e2e

import (
	"bytes"
	"encoding/base64"
	"encoding/xml"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-billy/v5/osfs"
	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/cache"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/go-git/go-git/v5/storage/filesystem"

	"github.com/kaddieorg/kaddie/pkg/githost"
	giteahost "github.com/kaddieorg/kaddie/pkg/githost/gitea"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	mockhost "github.com/kaddieorg/kaddie/test/mocks/githost"
)

const (
	giteaBot      = "kaddie"
	maxGitFetch   = 16 << 20
	agentPRLabel  = "kaddie-generated"
	statusContext = "kaddie/static-checks"
)

// bot makes the user kaddie, who can write to repository but doesn't
// administer it, with branch rules that keep kaddie to branches under
// kaddie/, and returns a token of kaddie's. Merges to main need an approval
// by giteaUser, who alone can merge.
func (g *gitea) bot(t *testing.T, repository string) (token string) {
	t.Helper()
	repo := "/repos/" + giteaUser + "/" + repository
	g.must(t, http.MethodPost, "/admin/users", map[string]any{"username": giteaBot, "password": randomB64(t, 24), "email": "kaddie@example.com", "must_change_password": false})
	g.must(t, http.MethodPut, repo+"/collaborators/"+giteaBot, map[string]any{"permission": "write"})
	for i, rule := range []map[string]any{
		{
			"rule_name": "main", "enable_push": false, "required_approvals": 1, "block_admin_merge_override": true,
			"enable_merge_whitelist": true, "merge_whitelist_usernames": []string{giteaUser},
			"enable_approvals_whitelist": true, "approvals_whitelist_username": []string{giteaUser},
		},
		{"rule_name": "kaddie/**", "enable_push": true, "enable_push_whitelist": true, "push_whitelist_usernames": []string{giteaBot}},
		{"rule_name": "**", "enable_push": true, "enable_push_whitelist": true, "push_whitelist_usernames": []string{giteaUser}},
	} {
		rule["priority"] = i + 1
		g.must(t, http.MethodPost, repo+"/branch_protections", rule)
	}
	return g.newToken(t, giteaBot, "write:repository", "write:issue")
}

// newToken returns a token of user's.
func (g *gitea) newToken(t *testing.T, user string, scopes ...string) string {
	t.Helper()
	var out struct {
		SHA1 string `json:"sha1"`
	}
	g.do(t, http.MethodPost, "/users/"+user+"/tokens", map[string]any{"name": "e2e", "scopes": scopes}, &out)
	if out.SHA1 == "" {
		t.Fatal("Gitea returned no token")
	}
	return out.SHA1
}

// must sends a request whose answer has nothing to read.
func (g *gitea) must(t *testing.T, method, path string, body any) {
	t.Helper()
	if code, b := g.request(t, g.password, method, path, body); code/100 != 2 {
		t.Fatalf("Gitea answered %s %s with %d: %s", method, path, code, b)
	}
}

// adapter is what kaddie-git-adapter reaches repository through, with token.
func (g *gitea) adapter(t *testing.T, repository, token string) githost.Repository {
	t.Helper()
	u, err := url.Parse("http://" + g.api + "/" + giteaUser + "/" + repository + ".git")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	writeE2EFile(t, filepath.Join(dir, u.Hostname()), token)
	cred, err := gitrepo.NewCredentials(dir, gitCredentials).For(u.Hostname())
	if err != nil {
		t.Fatal(err)
	}
	transport := &http.Transport{}
	t.Cleanup(transport.CloseIdleConnections)
	r, err := giteahost.New(gitrepo.Remote{URL: u, HTTP: &http.Client{Transport: transport}, Credential: cred})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// change fetches base and returns a commit on it that adds a file.
func change(t *testing.T, r githost.Repository, base, file, content string) (*object.Commit, []plumbing.EncodedObject) {
	t.Helper()
	sha := plumbing.NewHash(base)
	dir := filepath.Join(t.TempDir(), "tree")
	if err := r.Fetch(ctx, sha, dir, maxGitFetch); err != nil {
		t.Fatalf("fetch %s: %v", base, err)
	}
	tree, objects := mockhost.AddFile(t, dir, sha, file, content)
	who := object.Signature{Name: "kaddie-git-adapter", Email: "kaddie@example.com", When: time.Now()}
	return &object.Commit{Author: who, Committer: who, Message: "e2e\n", TreeHash: tree, ParentHashes: []plumbing.Hash{sha}}, objects
}

func mustTip(t *testing.T, r githost.Repository, branch string) string {
	t.Helper()
	sha, err := r.Tip(ctx, branch)
	if err != nil {
		t.Fatalf("tip of %s: %v", branch, err)
	}
	return sha.String()
}

// pull is a pull request as Gitea's API shows it.
type pull struct {
	Number    int64  `json:"number"`
	State     string `json:"state"`
	Merged    bool   `json:"merged"`
	Mergeable bool   `json:"mergeable"`
	Title     string `json:"title"`
	Body      string `json:"body"`
	Comments  int    `json:"comments"`
	User      struct {
		Login string `json:"login"`
	} `json:"user"`
	Labels []struct {
		Name string `json:"name"`
	} `json:"labels"`
}

func (g *gitea) pull(t *testing.T, repository string, number int64) pull {
	t.Helper()
	var p pull
	g.do(t, http.MethodGet, fmt.Sprintf("/repos/%s/%s/pulls/%d", giteaUser, repository, number), nil, &p)
	return p
}

// renderedBody is what Gitea makes of a pull request's body.
type renderedBody struct {
	html                    string
	headings, blocks, spans []string
	alerts                  int
	// unexpected are the elements that kaddie's template never leads to.
	unexpected []string
}

// rendered renders body as Gitea does on the page of a pull request.
func (g *gitea) rendered(t *testing.T, repository, body string) renderedBody {
	t.Helper()
	code, b := g.request(t, g.password, http.MethodPost, "/markdown", map[string]any{"Text": body, "Mode": "comment", "Context": giteaUser + "/" + repository})
	if code != http.StatusOK {
		t.Fatalf("Gitea answered POST /markdown with %d: %s", code, b)
	}
	out := renderedBody{html: string(b)}
	d := xml.NewDecoder(bytes.NewReader(b))
	d.Strict, d.AutoClose, d.Entity = false, xml.HTMLAutoClose, xml.HTMLEntity
	var path []string
	var text strings.Builder
	for {
		token, err := d.Token()
		if errors.Is(err, io.EOF) {
			return out
		}
		if err != nil {
			t.Fatalf("Gitea's HTML: %v\n%s", err, b)
		}
		switch e := token.(type) {
		case xml.StartElement:
			name := e.Name.Local
			inCode := slices.Contains(path, "pre") || slices.Contains(path, "code")
			switch {
			case name == "blockquote":
				out.alerts++
			case inCode && (name == "code" || name == "span"), name == "svg" && slices.Contains(path, "blockquote"), slices.Contains(path, "svg"):
			case !inCode && slices.Contains([]string{"h2", "h3", "p", "ul", "li", "strong", "div", "pre", "code"}, name):
			default:
				out.unexpected = append(out.unexpected, fmt.Sprint(e))
			}
			if name == "h2" || name == "h3" || name == "pre" || name == "code" && !inCode {
				text.Reset()
			}
			path = append(path, name)
		case xml.CharData:
			text.Write(e)
		case xml.EndElement:
			path = path[:len(path)-1]
			switch name := e.Name.Local; {
			case name == "h2" || name == "h3":
				out.headings = append(out.headings, strings.TrimSpace(text.String()))
			case name == "pre":
				out.blocks = append(out.blocks, strings.TrimSuffix(text.String(), "\n"))
			case name == "code" && !slices.Contains(path, "pre"):
				out.spans = append(out.spans, text.String())
			}
		}
	}
}

// clone is a clone of repository in which git acts with token.
type clone struct{ dir, token string }

func (g *gitea) clone(t *testing.T, repository, token string) clone {
	t.Helper()
	c := clone{dir: t.TempDir(), token: token}
	c.must(t, "clone", "-q", "http://"+g.api+"/"+giteaUser+"/"+repository+".git", ".")
	return c
}

// commit makes a commit in the clone without running git, which would take
// long for hundreds of them.
func (c clone) commit(t *testing.T, tree plumbing.Hash, message string, parents ...plumbing.Hash) plumbing.Hash {
	t.Helper()
	who := object.Signature{Name: "t", Email: "t@example.com", When: time.Now()}
	store := filesystem.NewStorage(osfs.New(filepath.Join(c.dir, ".git")), cache.NewObjectLRUDefault())
	o := store.NewEncodedObject()
	commit := object.Commit{Author: who, Committer: who, Message: message, TreeHash: tree, ParentHashes: parents}
	if err := commit.Encode(o); err != nil {
		t.Fatal(err)
	}
	sha, err := store.SetEncodedObject(o)
	if err != nil {
		t.Fatal(err)
	}
	return sha
}

func (c clone) git(args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = c.dir
	cmd.Env = append(os.Environ(),
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL="+os.DevNull, "GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
		"GIT_CONFIG_COUNT=1", "GIT_CONFIG_KEY_0=http.extraHeader",
		"GIT_CONFIG_VALUE_0=Authorization: Basic "+base64.StdEncoding.EncodeToString([]byte("x-access-token:"+c.token)))
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func (c clone) must(t *testing.T, args ...string) string {
	t.Helper()
	out, err := c.git(args...)
	if err != nil {
		t.Fatalf("git %s: %v\n%s", args[0], err, out)
	}
	return out
}
