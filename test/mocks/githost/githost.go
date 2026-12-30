// Package githost is a git host for tests: git's own HTTP backend, on
// repositories the test makes, behind basic auth. It needs git on PATH.
package githost

import (
	"bytes"
	"encoding/pem"
	"io"
	"log"
	"net/http"
	"net/http/cgi"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
)

// Token is the password the host accepts, with any user name.
const Token = "test-token"

// Host serves the repositories Repo makes over TLS.
type Host struct {
	*httptest.Server
	// Intercept, when set, answers a request itself by returning true. Set it
	// while no request is in flight.
	Intercept func(http.ResponseWriter, *http.Request) bool
	// Gitea makes the host answer the part of Gitea's API that kaddie uses. Set
	// it while no request is in flight.
	Gitea bool

	root     string
	mu       sync.Mutex
	requests []Request
	labels   []string
	pulls    []PullRequest
	statuses []Status
	// statusTimes are when the statuses were set.
	statusTimes []time.Time
	clock       int64
}

type Request struct {
	Method, URI, Body string
	// Authenticated requests carry a credential, whether it's right or not.
	Authenticated bool
}

func gitEnv() []string {
	return []string{
		"GIT_CONFIG_NOSYSTEM=1", "GIT_CONFIG_GLOBAL=" + os.DevNull,
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@example.com", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@example.com",
	}
}

func New(t *testing.T) *Host {
	t.Helper()
	out, err := exec.Command("git", "--exec-path").Output()
	if err != nil {
		t.Fatalf("these tests need git on PATH: %v", err)
	}
	backend := filepath.Join(strings.TrimSpace(string(out)), "git-http-backend")
	if runtime.GOOS == "windows" {
		backend += ".exe"
	}
	h := &Host{root: t.TempDir()}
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
		h.requests = append(h.requests, Request{r.Method, r.URL.RequestURI(), string(body), r.Header.Get("Authorization") != ""})
		h.mu.Unlock()
		if h.version(w, r) {
			return
		}
		if _, password, _ := r.BasicAuth(); password != Token {
			http.Error(w, "who are you", http.StatusUnauthorized)
			return
		}
		if h.Intercept != nil && h.Intercept(w, r) || h.Gitea && h.gitea(w, r) {
			return
		}
		serve.ServeHTTP(w, r)
	}))
	t.Cleanup(h.Close)
	return h
}

// CA is the PEM certificate a client must trust.
func (h *Host) CA() []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: h.Certificate().Raw})
}

// Requests are the requests the host has received, oldest first.
func (h *Host) Requests() []Request {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Request(nil), h.requests...)
}

// Repo is a repository being made, with its worktree.
type Repo struct {
	T   *testing.T
	Dir string
}

// Repo makes an empty repository on branch main. name can have an owner:
// "acme/infra.git".
func (h *Host) Repo(t *testing.T, name string) Repo {
	t.Helper()
	r := Repo{T: t, Dir: filepath.Join(h.root, name)}
	if err := os.MkdirAll(r.Dir, 0o755); err != nil {
		t.Fatal(err)
	}
	r.Git("init", "-q")
	r.Git("symbolic-ref", "HEAD", "refs/heads/main")
	r.Git("config", "http.receivepack", "true")
	return r
}

// ServeAnyCommit makes the host serve commits that no branch points to, as
// Gitea does.
func (r Repo) ServeAnyCommit() {
	r.T.Helper()
	r.Git("config", "uploadpack.allowAnySHA1InWant", "true")
}

func (r Repo) Git(args ...string) string {
	r.T.Helper()
	cmd := exec.Command("git", args...)
	cmd.Dir = r.Dir
	cmd.Env = append(os.Environ(), gitEnv()...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		r.T.Fatalf("git %s: %v\n%s", strings.Join(args, " "), err, stderr.String())
	}
	return strings.TrimSpace(string(out))
}

// Hook makes git run the shell script on each push, as the hook name, until
// remove is called.
func (r Repo) Hook(name, script string) (remove func()) {
	r.T.Helper()
	path := filepath.Join(r.Dir, ".git", "hooks", name)
	if err := os.WriteFile(path, []byte("#!/bin/sh\n"+script+"\n"), 0o700); err != nil {
		r.T.Fatal(err)
	}
	return func() {
		if err := os.Remove(path); err != nil {
			r.T.Error(err)
		}
	}
}

// Commit writes files, path and content in turn, and commits everything in
// the index and the worktree.
func (r Repo) Commit(files ...string) plumbing.Hash {
	r.T.Helper()
	for i := 0; i < len(files); i += 2 {
		path := filepath.Join(r.Dir, filepath.FromSlash(files[i]))
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			r.T.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(files[i+1]), 0o600); err != nil {
			r.T.Fatal(err)
		}
		r.Git("add", "--", files[i])
	}
	r.Git("commit", "-q", "--allow-empty", "-m", "c")
	return plumbing.NewHash(r.Git("rev-parse", "HEAD"))
}

// AddLinks adds a symlink named link to the path dir, and a submodule named
// sub, to the index.
func (r Repo) AddLinks() {
	r.T.Helper()
	target := filepath.Join(r.T.TempDir(), "target")
	if err := os.WriteFile(target, []byte("dir"), 0o600); err != nil {
		r.T.Fatal(err)
	}
	link := r.Git("hash-object", "-w", filepath.ToSlash(target))
	r.Git("update-index", "--add", "--cacheinfo", "120000,"+link+",link")
	r.Git("update-index", "--add", "--cacheinfo", "160000,"+strings.Repeat("1", 40)+",sub")
}
