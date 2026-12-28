package gitrepo_test

import (
	"bytes"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
)

const token = "test-token"

// gitHost is a git host: git's own HTTP backend on the repositories below
// root, behind basic auth with token as the password.
type gitHost struct {
	*httptest.Server
	root string
	// intercept, when set, answers a request itself by returning true.
	intercept func(http.ResponseWriter, *http.Request) bool

	mu       sync.Mutex
	requests []request
}

type request struct{ method, uri, body string }

func gitEnv() []string {
	return []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	}
}

func newHost(t *testing.T) *gitHost {
	t.Helper()
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("these tests need git on PATH: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if runtime.GOOS == "windows" {
		backend += ".exe"
	}
	h := &gitHost{root: t.TempDir()}
	serve := &cgi.Handler{
		Path:   backend,
		Env:    append(gitEnv(), "GIT_PROJECT_ROOT="+filepath.ToSlash(h.root), "GIT_HTTP_EXPORT_ALL=1"),
		Logger: log.New(io.Discard, "", 0),
		Stderr: io.Discard,
	}
	h.Server = httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		r.Body = io.NopCloser(bytes.NewReader(body))
		h.mu.Lock()
		h.requests = append(h.requests, request{r.Method, r.URL.RequestURI(), string(body)})
		h.mu.Unlock()
		if _, password, _ := r.BasicAuth(); password != token {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		if h.intercept != nil && h.intercept(w, r) {
			return
		}
		serve.ServeHTTP(w, r)
	}))
	t.Cleanup(h.Close)
	return h
}

func (h *gitHost) seen() []request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]request(nil), h.requests...)
}

// remote is repository name on h, reached through an egress client that lets
// maxBody bytes of a response through.
func (h *gitHost) remote(t *testing.T, name string, maxBody int64) gitrepo.Remote {
	t.Helper()
	u, err := url.Parse(h.URL + "/" + name)
	if err != nil {
		t.Fatal(err)
	}
	c, err := egress.New(egress.Config{
		URL: u, ClusterDomain: "cluster.local", AllowLoopback: true,
		CA: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.Certificate().Raw}),
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	return gitrepo.Remote{URL: u, HTTP: c.HTTPClient(maxBody), Credential: credential(t, token)}
}

func credential(t *testing.T, value string) gitrepo.Credential {
	t.Helper()
	dir := t.TempDir()
	writeFile(t, filepath.Join(dir, "host"), value)
	c, err := gitrepo.NewCredentials(dir).For("host")
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// repo is a repository being made, with its worktree.
type repo struct {
	t   *testing.T
	dir string
}

func (h *gitHost) repo(t *testing.T, name string) repo {
	t.Helper()
	r := repo{t: t, dir: filepath.Join(h.root, name)}
	if err := os.Mkdir(r.dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.git("init", "-q")
	r.git("symbolic-ref", "HEAD", "refs/heads/main")
	return r
}

func (r repo) git(args ...string) string {
	r.t.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.dir
	cmd.Env = append(os.Environ(), gitEnv()...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		r.t.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// commit writes files, path and content in turn, and commits everything in
// the index and the worktree.
func (r repo) commit(files ...string) plumbing.Hash {
	r.t.Helper()
	for i := 0; i < len(files); i += 2 {
		writeFile(r.t, filepath.Join(r.dir, filepath.FromSlash(files[i])), files[i+1])
		r.git("add", "--", files[i])
	}
	r.git("commit", "-q", "--allow-empty", "-m", "c")
	return plumbing.NewHash(r.git("rev-parse", "HEAD"))
}

func writeFile(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o600); err != nil {
		t.Fatal(err)
	}
}
