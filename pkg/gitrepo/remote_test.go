package gitrepo_test

import (
	"bytes"
	"compress/zlib"
	"context"
	"encoding/base64"
	"encoding/binary"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
)

const mib = 1 << 20

func reason(err error) string {
	var e *api.Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

// noise is n bytes that don't compress.
func noise(n int) string {
	b := make([]byte, n)
	state := uint64(1)
	for i := range b {
		state ^= state << 13
		state ^= state >> 7
		state ^= state << 17
		b[i] = byte(state)
	}
	return string(b)
}

// assertEmpty fails if a fetch into dir's parent left anything there.
func assertEmpty(t *testing.T, dir string) {
	t.Helper()
	left, err := os.ReadDir(filepath.Dir(dir))
	if err != nil {
		t.Fatal(err)
	}
	if len(left) != 0 {
		t.Errorf("the failed fetch left %v", left)
	}
}

func TestTip(t *testing.T) {
	h := newHost(t)
	r := h.Repo(t, "app.git")
	r.Commit("a.txt", "one")
	r.Git("branch", "release/1.0")
	want := r.Commit("a.txt", "two")

	remote := h.remote(t, "app.git", mib)
	got, err := remote.Tip(context.Background(), "main")
	if err != nil || got != want {
		t.Fatalf("Tip(main) = %s, %v, want %s", got, err, want)
	}
	got, err = remote.Tip(context.Background(), "release/1.0")
	if older := plumbing.NewHash(r.Git("rev-parse", "release/1.0")); err != nil || got != older {
		t.Fatalf("Tip(release/1.0) = %s, %v, want %s", got, err, older)
	}
}

func TestTip_Failures(t *testing.T) {
	h := newHost(t)
	h.Repo(t, "app.git").Commit("a.txt", "one")
	h.Repo(t, "empty.git")

	for _, tc := range []struct {
		name, repo, branch, token string
		want                      error
	}{
		{"missing branch", "app.git", "nope", token, gitrepo.ErrBranchNotFound},
		{"repository without commits", "empty.git", "main", token, gitrepo.ErrBranchNotFound},
		{"missing repository", "nope.git", "main", token, gitrepo.ErrRepoNotFound},
		{"wrong credential", "app.git", "main", "wrong", gitrepo.ErrUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			remote := h.remote(t, tc.repo, mib)
			remote.Credential = credential(t, tc.token)
			if _, err := remote.Tip(context.Background(), tc.branch); !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
		})
	}

	h.Intercept = func(w http.ResponseWriter, _ *http.Request) bool {
		http.Error(w, "no", http.StatusForbidden)
		return true
	}
	if _, err := h.remote(t, "app.git", mib).Tip(context.Background(), "main"); !errors.Is(err, gitrepo.ErrUnauthorized) {
		t.Errorf("HTTP 403: err = %v, want ErrUnauthorized", err)
	}
}

func TestRemote_NeedsACredentialAndATransport(t *testing.T) {
	h := newHost(t)
	h.Repo(t, "app.git").Commit("a.txt", "one")
	remote := h.remote(t, "app.git", mib)
	remote.Credential = gitrepo.Credential{}
	if _, err := remote.Tip(context.Background(), "main"); !errors.Is(err, gitrepo.ErrNoCredential) {
		t.Errorf("no credential: err = %v", err)
	}
	remote = h.remote(t, "app.git", mib)
	for _, c := range []*http.Client{nil, {}} {
		remote.HTTP = c
		if _, err := remote.Tip(context.Background(), "main"); err == nil {
			t.Errorf("Tip worked with the client %v", c)
		}
	}
	if n := len(h.Requests()); n != 0 {
		t.Errorf("%d requests were sent", n)
	}
}

// The pack's own list of objects comes from git, which also checks the pack
// against its index.
func TestFetch_BringsOneCommitsTreeAndNothingElse(t *testing.T) {
	h := newHost(t)
	r := h.Repo(t, "app.git")
	old := r.Commit("secret.txt", "OLD-MARKER", "keep.txt", "kept")
	r.Git("checkout", "-q", "-b", "other")
	other := r.Commit("other.txt", "OTHER-MARKER")
	r.Git("checkout", "-q", "main")
	r.Git("rm", "-q", "secret.txt")
	tip := r.Commit("dir/new.txt", "new")

	dir := filepath.Join(t.TempDir(), "tree")
	if err := h.remote(t, "app.git", mib).Fetch(context.Background(), tip, dir, mib); err != nil {
		t.Fatal(err)
	}

	var post string
	for _, q := range h.Requests() {
		if q.Method == http.MethodPost {
			if post != "" {
				t.Error("more than one git-upload-pack request")
			}
			post = q.Body
		}
	}
	if n := strings.Count(post, "want "); n != 1 || !strings.Contains(post, "want "+tip.String()) {
		t.Errorf("the request holds %d wants: %q", n, post)
	}
	if !strings.Contains(post, "deepen 1\n") || strings.Contains(post, "have ") {
		t.Errorf("the request isn't depth 1 without haves: %q", post)
	}

	idx, err := filepath.Glob(filepath.Join(dir, "objects", "pack", "*.idx"))
	if err != nil || len(idx) != 1 {
		t.Fatalf("indexes = %v, %v", idx, err)
	}
	var got []string
	for line := range strings.Lines(r.Git("verify-pack", "-v", filepath.ToSlash(idx[0]))) {
		if f := strings.Fields(line); len(f) >= 5 && len(f[0]) == 40 {
			got = append(got, f[0])
		}
	}
	want := []string{tip.String(), r.Git("rev-parse", "main^{tree}")}
	for line := range strings.Lines(r.Git("ls-tree", "-r", "-t", "main")) {
		want = append(want, strings.Fields(line)[2])
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Errorf("fetched objects = %v, want %v", got, want)
	}

	tree, err := gitrepo.Open(dir, tip)
	if err != nil {
		t.Fatal(err)
	}
	if b, err := tree.ReadText("dir/new.txt", 100); err != nil || string(b) != "new" {
		t.Errorf("dir/new.txt = %q, %v", b, err)
	}
	for _, path := range []string{"secret.txt", "other.txt"} {
		if b, err := tree.ReadText(path, 100); !errors.Is(err, gitrepo.ErrPathNotFound) {
			t.Errorf("%s = %q, %v, want ErrPathNotFound", path, b, err)
		}
	}
	for _, sha := range []plumbing.Hash{old, other} {
		if _, err := gitrepo.Open(dir, sha); err == nil {
			t.Errorf("commit %s can be opened", sha)
		}
	}
}

func TestFetch_ADirectoryThatHoldsTheCommitIsKept(t *testing.T) {
	h := newHost(t)
	tip := h.Repo(t, "app.git").Commit("a.txt", "one")
	dir := filepath.Join(t.TempDir(), "tree")
	remote := h.remote(t, "app.git", mib)
	for range 2 {
		if err := remote.Fetch(context.Background(), tip, dir, mib); err != nil {
			t.Fatal(err)
		}
	}
	if n := len(h.Requests()); n != 2 {
		t.Errorf("two fetches sent %d requests, want the 2 of the first", n)
	}
}

func TestFetch_FollowsASameOriginRedirect(t *testing.T) {
	h := newHost(t)
	tip := h.Repo(t, "app.git").Commit("a.txt", "one")
	h.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
		rest, ok := strings.CutPrefix(r.URL.Path, "/app/")
		if ok {
			http.Redirect(w, r, "/app.git/"+rest+"?"+r.URL.RawQuery, http.StatusMovedPermanently)
		}
		return ok
	}
	dir := filepath.Join(t.TempDir(), "tree")
	if err := h.remote(t, "app", mib).Fetch(context.Background(), tip, dir, mib); err != nil {
		t.Fatal(err)
	}
	if _, err := gitrepo.Open(dir, tip); err != nil {
		t.Error(err)
	}
}

func TestRemote_ACrossOriginRedirectIsRefused(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer other.Close()
	h := newHost(t)
	tip := h.Repo(t, "app.git").Commit("a.txt", "one")
	remote := h.remote(t, "app.git", mib)

	for _, path := range []string{"/app.git/info/refs", "/app.git/git-upload-pack"} {
		h.Intercept = func(w http.ResponseWriter, r *http.Request) bool {
			if r.URL.Path != path {
				return false
			}
			http.Redirect(w, r, other.URL+r.URL.RequestURI(), http.StatusTemporaryRedirect)
			return true
		}
		dir := filepath.Join(t.TempDir(), "tree")
		if err := remote.Fetch(context.Background(), tip, dir, mib); reason(err) != api.ReasonRedirectRefused {
			t.Errorf("%s redirected: err = %v, want RedirectRefused", path, err)
		}
		assertEmpty(t, dir)
	}
	if hits.Load() != 0 {
		t.Error("the other origin was reached")
	}
}

func TestFetch_OversizedPacksLeaveNothingBehind(t *testing.T) {
	h := newHost(t)
	tip := h.Repo(t, "app.git").Commit("big.bin", noise(mib))
	t.Run("over the pack cap", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "tree")
		if err := h.remote(t, "app.git", 4*mib).Fetch(context.Background(), tip, dir, mib/2); !errors.Is(err, gitrepo.ErrTooLarge) {
			t.Errorf("err = %v, want ErrTooLarge", err)
		}
		assertEmpty(t, dir)
	})
	t.Run("over the client's cap", func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "tree")
		if err := h.remote(t, "app.git", mib/2).Fetch(context.Background(), tip, dir, 4*mib); reason(err) != api.ReasonResponseTooLarge {
			t.Errorf("err = %v, want ResponseTooLarge", err)
		}
		assertEmpty(t, dir)
	})
	t.Run("the refs are over the client's cap", func(t *testing.T) {
		if _, err := h.remote(t, "app.git", 100).Tip(context.Background(), "main"); reason(err) != api.ReasonResponseTooLarge {
			t.Errorf("err = %v, want ResponseTooLarge", err)
		}
	})
}

// The list of refs is parsed in memory, so it has a limit of its own below
// what the client lets through for a pack.
func TestTip_ARefListTooLargeToParseIsRefused(t *testing.T) {
	var refs bytes.Buffer
	line := func(s string) { fmt.Fprintf(&refs, "%04x%s", len(s)+4, s) }
	line("# service=git-upload-pack\n")
	refs.WriteString("0000")
	line(strings.Repeat("a", 40) + " refs/heads/main\x00shallow\n")
	for i := 0; refs.Len() <= 4*mib; i++ {
		line(fmt.Sprintf("%040x refs/heads/b%d\n", i+1, i))
	}
	refs.WriteString("0000")
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/x-git-upload-pack-advertisement")
		_, _ = w.Write(refs.Bytes())
	}))
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL + "/app.git")
	if err != nil {
		t.Fatal(err)
	}
	ca := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	c, err := egress.New(egress.Config{URL: u, ClusterDomain: "cluster.local", AllowLoopback: true, CA: ca})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(c.CloseIdleConnections)
	r := gitrepo.Remote{URL: u, HTTP: c.HTTPClient(64 * mib), Credential: credential(t, token)}
	if _, err := r.Tip(context.Background(), "main"); !errors.Is(err, gitrepo.ErrTooLarge) {
		t.Errorf("err = %v, want ErrTooLarge", err)
	}
}

// A small pack can hold an object that takes far more memory than the pack.
func TestFetch_AnObjectTooLargeToIndexIsRefused(t *testing.T) {
	h := newHost(t)
	tip := h.Repo(t, "app.git").Commit("zeros", strings.Repeat("\x00", 64*mib+1))
	fetch := func(t *testing.T) {
		dir := filepath.Join(t.TempDir(), "tree")
		if err := h.remote(t, "app.git", mib).Fetch(context.Background(), tip, dir, mib); !errors.Is(err, gitrepo.ErrTooLarge) {
			t.Errorf("err = %v, want ErrTooLarge", err)
		}
		assertEmpty(t, dir)
	}
	t.Run("whole", fetch)

	t.Run("made by a delta", func(t *testing.T) {
		delta := binary.AppendUvarint([]byte{1}, 1<<40)
		blob := append([]byte{3<<4 | 1}, deflate("a")...)
		ofsDelta := append([]byte{6<<4 | byte(len(delta)), byte(len(blob))}, deflate(string(delta))...)
		h.Intercept = servePack(tip, 2, append(blob, ofsDelta...))
		fetch(t)
	})
}

func deflate(s string) []byte {
	var b bytes.Buffer
	w := zlib.NewWriter(&b)
	_, _ = w.Write([]byte(s))
	_ = w.Close()
	return b.Bytes()
}

// servePack answers git-upload-pack with a pack that says it holds count
// objects, encoded in body. It has no checksum.
func servePack(tip plumbing.Hash, count byte, body []byte) func(http.ResponseWriter, *http.Request) bool {
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		band := "\x01PACK\x00\x00\x00\x02\x00\x00\x00" + string(count) + string(body)
		_, _ = fmt.Fprintf(w, "0034shallow %s00000008NAK\n%04x%s0000", tip, len(band)+4, band)
		return true
	}
}

func TestFetch_ABranchThatMoved(t *testing.T) {
	h := newHost(t)
	r := h.Repo(t, "app.git")
	r.Commit("a.txt", "one")
	remote := h.remote(t, "app.git", mib)
	fetchOld := func(move func()) error {
		stale, err := remote.Tip(context.Background(), "main")
		if err != nil {
			t.Fatal(err)
		}
		move()
		return remote.Fetch(context.Background(), stale, filepath.Join(t.TempDir(), "tree"), mib)
	}

	t.Run("forward", func(t *testing.T) {
		if err := fetchOld(func() { r.Commit("a.txt", "two") }); err != nil {
			t.Error(err)
		}
	})
	t.Run("force pushed, then retried", func(t *testing.T) {
		err := fetchOld(func() { r.Git("commit", "-q", "--amend", "-m", "rewritten") })
		if !errors.Is(err, gitrepo.ErrCommitGone) {
			t.Fatalf("err = %v, want ErrCommitGone", err)
		}
		tip, err := remote.Tip(context.Background(), "main")
		if err != nil {
			t.Fatal(err)
		}
		if err := remote.Fetch(context.Background(), tip, filepath.Join(t.TempDir(), "tree"), mib); err != nil {
			t.Error(err)
		}
	})
}

func TestFetch_ABadPackLeavesNothingBehind(t *testing.T) {
	h := newHost(t)
	tip := h.Repo(t, "app.git").Commit("a.txt", "one")
	h.Intercept = servePack(tip, 1, []byte("garbage"))
	dir := filepath.Join(t.TempDir(), "tree")
	if err := h.remote(t, "app.git", mib).Fetch(context.Background(), tip, dir, mib); err == nil {
		t.Error("a bad pack was accepted")
	}
	assertEmpty(t, dir)
}

func TestFetch_StopsWhenTheContextEnds(t *testing.T) {
	h := newHost(t)
	tip := h.Repo(t, "app.git").Commit("a.txt", "one")
	ctx, cancel := context.WithCancel(context.Background())
	h.Intercept = func(_ http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		cancel()
		<-r.Context().Done()
		return true
	}
	dir := filepath.Join(t.TempDir(), "tree")
	if err := h.remote(t, "app.git", mib).Fetch(ctx, tip, dir, mib); !errors.Is(err, context.Canceled) {
		t.Errorf("err = %v, want context.Canceled", err)
	}
	assertEmpty(t, dir)
}

func TestDo_SendsTheCredentialToTheRepositorysHostOnly(t *testing.T) {
	h := newHost(t)
	h.Intercept = func(w http.ResponseWriter, _ *http.Request) bool { return true }
	remote := h.remote(t, "app.git", mib)
	do := func(url string) error {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := remote.Do(req)
		if err != nil {
			return err
		}
		defer resp.Body.Close()
		if resp.StatusCode != http.StatusOK {
			return fmt.Errorf("HTTP %d", resp.StatusCode)
		}
		return nil
	}
	if err := do(h.URL + "/api/v1/user"); err != nil {
		t.Error(err)
	}
	var hits atomic.Int32
	other := httptest.NewServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer other.Close()
	if err := do(other.URL); err == nil || hits.Load() != 0 {
		t.Errorf("another host: err = %v, %d requests", err, hits.Load())
	}
}

func TestDo_SendsTheCredentialToTheAPIsOriginAsAsked(t *testing.T) {
	h := newHost(t)
	var sent []string
	api := httptest.NewTLSServer(http.HandlerFunc(func(_ http.ResponseWriter, q *http.Request) {
		sent = append(sent, q.Header.Get("Authorization"))
	}))
	defer api.Close()
	origin, err := url.Parse(api.URL)
	if err != nil {
		t.Fatal(err)
	}
	do := func(remote gitrepo.Remote, url string) error {
		req, err := http.NewRequest(http.MethodGet, url, nil)
		if err != nil {
			t.Fatal(err)
		}
		resp, err := remote.Do(req)
		if err != nil {
			return err
		}
		return resp.Body.Close()
	}

	remote := h.remote(t, "app.git", mib)
	remote.API = gitrepo.API{Origin: origin, HTTP: api.Client()}
	for _, auth := range []gitrepo.APIAuth{gitrepo.APIBasic, gitrepo.APIBearer} {
		remote.API.Auth = auth
		if err := do(remote, api.URL+"/user"); err != nil {
			t.Fatal(err)
		}
	}
	basic := "Basic " + base64.StdEncoding.EncodeToString([]byte("x-access-token:"+token))
	if want := []string{basic, "Bearer " + token}; !slices.Equal(sent, want) {
		t.Errorf("Authorization = %q, want %q", sent, want)
	}

	if err := do(remote, h.URL+"/api/v1/user"); err == nil {
		t.Error("the repository's origin was asked while the API is elsewhere")
	}
	remote.API = gitrepo.API{}
	if err := do(remote, api.URL+"/user"); err == nil {
		t.Error("another origin than the repository's was asked")
	}
	if len(h.Requests()) != 0 || len(sent) != 2 {
		t.Errorf("a refused request was sent: %d to the repository's host, %d to the API", len(h.Requests()), len(sent))
	}
}
