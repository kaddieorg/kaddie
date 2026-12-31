package git_test

import (
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/git"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

func TestTools_ReadTheTipOfTheTargetBranch(t *testing.T) {
	r := newRig(t, options{})
	repo := r.repo("app")
	repo.AddLinks()
	tip := repo.Commit("deploy/app.yaml", "kind: Deployment\n", "deploy/empty", "", "README.md", "naïve <&>\n").String()

	_, content := r.list("app", "")
	want := `{"tipSHA":"` + tip + `","truncated":false,"entries":[` +
		`{"path":"README.md","kind":"file","size":11},` +
		`{"path":"deploy/app.yaml","kind":"file","size":17},` +
		`{"path":"deploy/empty","kind":"file","size":0},` +
		`{"path":"link","kind":"symlink"},` +
		`{"path":"sub","kind":"submodule"}]}`
	if content != want {
		t.Errorf("list_repo_files = %s\nwant %s", content, want)
	}
	res, err := r.call(readTool, args("app", "README.md"))
	if err != nil || res.Content != "naïve <&>\n" || res.ContentType != "text/plain" {
		t.Errorf("read_repo_file = %q (%s), %v", res.Content, res.ContentType, err)
	}
	if len(res.Namespaces) != 0 || res.ClusterWide || len(res.Objects) != 0 {
		t.Errorf("attribution = %+v, want none", res.Attribution)
	}
	r.reads("app", "deploy/empty", "")
	if sha, err := r.service.Tip(context.Background(), "app"); err != nil || sha != tip {
		t.Errorf("Tip = %s, %v, want %s", sha, err, tip)
	}
}

func TestTools_Paths(t *testing.T) {
	r := newRig(t, options{})
	r.repo("app").Commit("a/b/c.txt", "c", "a/d.txt", "d")

	for path, want := range map[string]int{"": 2, ".": 2, "a": 2, "./a//b/": 1, "a/d.txt": 1} {
		if l, _ := r.list("app", path); len(l.Entries) != want {
			t.Errorf("listing %q gave %d entries, want %d", path, len(l.Entries), want)
		}
	}
	r.reads("app", "./a//b/c.txt", "c")
	before := len(r.host.Requests())
	for _, path := range []string{"/a/d.txt", "/", "..", "../x", "a/../a/d.txt", "a/..", strings.Repeat("x", 1025)} {
		for _, tool := range []string{listTool, readTool} {
			res, err := r.call(tool, args("app", path))
			refused(t, tool+" "+path, res, err, api.ReasonInvalidArguments)
		}
	}
	if n := len(r.host.Requests()); n != before {
		t.Errorf("refused paths sent %d requests", n-before)
	}
}

func TestTools_Errors(t *testing.T) {
	r := newRig(t, options{config: `sources: [ { name: git, type: git, options: { maxFileBytes: 100 } } ]`})
	repo := r.repo("app")
	repo.AddLinks()
	repo.Commit("dir/a.txt", "a",
		"sops.yaml", "password: ENC[MARKER]\nsops:\n  mac: x\n",
		"crypt", "\x00GITCRYPT\x00MARKER",
		"binary", "\x00MARKER",
		"fits", strings.Repeat("x", 100),
		"big", strings.Repeat("x", 101))
	r.register("no-branch", r.host.URL+"/app.git", "nope")
	r.register("no-repo", r.host.URL+"/nope.git", "main")
	r.register("no-key", "https://git.example.com/app.git", "main")
	r.register("ssh", "ssh://git@127.0.0.1/app.git", "main")
	r.register("scp", "git@127.0.0.1:app.git", "main")
	r.writeCredential("plain.example.com", "x")
	r.register("plain-http", "http://plain.example.com/app.git", "main")
	r.writeCredential("app.example.com", `{"appId": 1}`)
	r.register("app-document", "https://app.example.com/app.git", "main")

	r.reads("app", "fits", strings.Repeat("x", 100))
	for _, tc := range []struct{ repository, path, reason string }{
		{"nope", "a.txt", api.ReasonRepositoryNotRegistered},
		{"no-key", "a.txt", api.ReasonNoGitCredential},
		{"app-document", "a.txt", api.ReasonSourceAuthFailed},
		{"ssh", "a.txt", api.ReasonInvalidArguments},
		{"scp", "a.txt", api.ReasonInvalidArguments},
		{"plain-http", "a.txt", api.ReasonInvalidArguments},
		{"no-repo", "a.txt", api.ReasonNotFound},
		{"no-branch", "a.txt", api.ReasonNotFound},
		{"app", "nope.txt", api.ReasonNotFound},
		{"app", "link/a.txt", api.ReasonNotFound},
		{"app", "dir", api.ReasonInvalidArguments},
		{"app", ".", api.ReasonInvalidArguments},
		{"app", "link", api.ReasonInvalidArguments},
		{"app", "sub", api.ReasonInvalidArguments},
		{"app", "sops.yaml", api.ReasonUnsupportedContentType},
		{"app", "crypt", api.ReasonUnsupportedContentType},
		{"app", "binary", api.ReasonUnsupportedContentType},
		{"app", "big", api.ReasonResponseTooLarge},
	} {
		what := tc.repository + " " + tc.path
		if e := r.readRefused(what, tc.repository, tc.path, tc.reason); strings.Contains(e.Message, "MARKER") {
			t.Errorf("%s: the error holds the file's content: %s", what, e.Message)
		}
	}
	res, err := r.call(listTool, args("app", "nope"))
	refused(t, "listing a missing path", res, err, api.ReasonNotFound)

	for reason, status := range map[string]int{api.ReasonNoGitCredential: 422, api.ReasonRepositoryNotRegistered: 422, api.ReasonSourceAuthFailed: 502} {
		if got, retryable := api.Status(reason); got != status || retryable {
			t.Errorf("Status(%s) = %d, %v", reason, got, retryable)
		}
	}
}

func TestTools_HostFailures(t *testing.T) {
	r := newRig(t, options{cacheBytes: mib})
	r.repo("app").Commit("a.txt", "a")
	r.repo("big").Commit("noise", noise(1, mib))

	r.readRefused("a pack over half the cache", "big", "noise", api.ReasonResponseTooLarge)

	other := httptest.NewServer(http.NotFoundHandler())
	defer other.Close()
	answer := func(h http.HandlerFunc) {
		r.host.Intercept = func(w http.ResponseWriter, q *http.Request) bool { h(w, q); return true }
	}
	answer(func(w http.ResponseWriter, q *http.Request) {
		http.Redirect(w, q, other.URL+q.URL.RequestURI(), http.StatusFound)
	})
	r.readRefused("a redirect to another origin", "app", "a.txt", api.ReasonRedirectRefused)
	answer(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "no", http.StatusForbidden) })
	r.readRefused("HTTP 403", "app", "a.txt", api.ReasonSourceAuthFailed)
	answer(func(w http.ResponseWriter, _ *http.Request) { http.Error(w, "oops", http.StatusInternalServerError) })
	r.readRefused("HTTP 500", "app", "a.txt", api.ReasonSourceUnavailable)
	r.host.Intercept = nil
	r.reads("app", "a.txt", "a")
	r.host.Close()
	r.advance(time.Minute)
	if e := r.readRefused("no host", "app", "a.txt", api.ReasonSourceUnavailable); e.Details["reason"] != api.AvailUnreachable {
		t.Errorf("details = %v", e.Details)
	}
}

func TestTools_ARefusedAddressIsReported(t *testing.T) {
	r := newRig(t, options{noLoopback: true})
	r.repo("app")
	r.readRefused("a loopback host", "app", "a.txt", api.ReasonDestination)
	if len(r.host.Requests()) != 0 {
		t.Error("the host was reached")
	}
	if !strings.Contains(r.logs.String(), `"msg":"destination refused","source":"git"`) {
		t.Errorf("logs = %s", r.logs)
	}
	// The server counts the refusal a call returns, the registry any other.
	count := func() float64 {
		return testutil.ToFloat64(r.rejects.WithLabelValues("git", api.ReasonDestination))
	}
	if n := count(); n != 0 {
		t.Errorf("the call's refusal was counted %v times besides the server's", n)
	}
	if _, err := r.service.Tip(context.Background(), "app"); err == nil || count() != 1 {
		t.Errorf("outside a call: err = %v, counted %v times, want once", err, count())
	}
}

func TestService_ACredentialCountsFromTheNextCall(t *testing.T) {
	r := newRig(t, options{})
	r.repo("app").Commit("a.txt", "a")
	r.reads("app", "a.txt", "a")
	if !r.service.HasCredential(r.host.URL + "/app.git") {
		t.Error("HasCredential = false with a key")
	}

	if err := os.Remove(filepath.Join(r.creds, "127.0.0.1")); err != nil {
		t.Fatal(err)
	}
	r.readRefused("key removed, commit cached", "app", "a.txt", api.ReasonNoGitCredential)
	if r.service.HasCredential(r.host.URL + "/app.git") {
		t.Error("HasCredential = true without a key")
	}
	r.setCredential("wrong")
	r.readRefused("key wrong, commit cached", "app", "a.txt", api.ReasonSourceAuthFailed)
	r.setCredential(`{"appId": 1}`)
	if !r.service.HasCredential(r.host.URL + "/app.git") {
		t.Error("HasCredential = false with an app document")
	}
	r.setCredential(githost.Token)
	r.reads("app", "a.txt", "a")
}

func TestService_ARemovedRegistrationStopsReadsOfACachedCommit(t *testing.T) {
	r := newRig(t, options{})
	r.repo("app").Commit("a.txt", "a")
	r.reads("app", "a.txt", "a")
	r.unregisterAll()
	r.readRefused("unregistered", "app", "a.txt", api.ReasonRepositoryNotRegistered)
	if _, err := r.service.Tip(context.Background(), "app"); err == nil {
		t.Error("Tip of an unregistered repository worked")
	}
}

func TestService_TheTipIsAskedForEvery30Seconds(t *testing.T) {
	r := newRig(t, options{})
	repo := r.repo("app")
	repo.Commit("a.txt", "one")
	if _, err := r.service.Tip(context.Background(), "app"); err != nil {
		t.Fatal(err)
	}
	r.reads("app", "a.txt", "one")
	refs, packs := r.refReads("app"), r.packs("app")

	tip := repo.Commit("a.txt", "two").String()
	r.advance(29 * time.Second)
	r.reads("app", "a.txt", "one")
	if r.refReads("app") != refs || r.packs("app") != packs {
		t.Error("the host was asked again within 30 s")
	}
	r.advance(time.Second)
	r.reads("app", "a.txt", "two")
	if l, _ := r.list("app", ""); l.TipSHA != tip {
		t.Errorf("tipSHA = %s, want the moved branch's %s", l.TipSHA, tip)
	}
}

func TestService_ACommitTheHostDroppedIsResolvedAgain(t *testing.T) {
	r := newRig(t, options{})
	repo := r.repo("app")
	repo.Commit("a.txt", "one")
	if _, err := r.service.Tip(context.Background(), "app"); err != nil {
		t.Fatal(err)
	}
	repo.Git("checkout", "-q", "--orphan", "rewritten")
	repo.Commit("a.txt", "two")
	repo.Git("branch", "-q", "-M", "rewritten", "main")
	repo.Git("-c", "gc.reflogExpire=now", "gc", "-q", "--prune=now")
	r.reads("app", "a.txt", "two")
}

func TestService_TheCacheStaysWithinItsBudget(t *testing.T) {
	r := newRig(t, options{cacheBytes: mib})
	for i, name := range []string{"one", "two", "three", "four"} {
		r.repo(name).Commit("noise", noise(uint64(i+1), 400<<10), "name", name)
	}
	onDisk := func() (total int64) {
		err := filepath.WalkDir(r.cache, func(_ string, d fs.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			info, err := d.Info()
			total += info.Size()
			return err
		})
		if err != nil {
			t.Fatal(err)
		}
		return total
	}

	r.reads("one", "name", "one")
	r.reads("two", "name", "two")
	r.reads("one", "name", "one")
	r.reads("three", "name", "three")
	r.reads("one", "name", "one")
	if got := []int{r.packs("one"), r.packs("two"), r.packs("three")}; fmt.Sprint(got) != "[1 1 1]" {
		t.Errorf("packs fetched = %v, want one each: the least recently used tree goes first", got)
	}
	r.reads("two", "name", "two")
	if r.packs("two") != 2 {
		t.Error("the evicted tree was served without a fetch")
	}
	r.reads("four", "name", "four")
	if n := onDisk(); n > mib*8/10 {
		t.Errorf("the cache holds %d bytes, over 80%% of its volume", n)
	}

	fetched := r.packs("four")
	r.start(options{cacheBytes: mib})
	if n := onDisk(); n != 0 {
		t.Errorf("a restart left %d bytes in the cache", n)
	}
	r.reads("four", "name", "four")
	if r.packs("four") != fetched+1 {
		t.Error("a tree from before the restart was served")
	}
}

func TestService_ACacheThatCantBeUsedTakesOnlyTheSourceOffline(t *testing.T) {
	r := newRig(t, options{})
	r.cache = filepath.Join(r.creds, "127.0.0.1")
	r.start(options{})
	if got := fmt.Sprint(r.reg.Store().Current().API().Unavailable); got != "[{git  ConfigInvalid }]" {
		t.Errorf("unavailable = %s", got)
	}
}

func TestService_OneFetchAtATimeAndCachedTreesDontWait(t *testing.T) {
	r := newRig(t, options{})
	for _, name := range []string{"cached", "slow", "queued"} {
		r.repo(name).Commit("name", name)
	}
	r.reads("cached", "name", "cached")

	release := r.holdPacks()
	done := make(chan error, 3)
	read := func(name string) {
		go func() {
			res, err := r.call(readTool, args(name, "name"))
			if err == nil && res.Content != name {
				err = fmt.Errorf("%s = %q", name, res.Content)
			}
			done <- err
		}()
	}
	read("slow")
	read("slow")
	eventually(t, "the first fetch reaches the host", func() bool { return r.packs("slow") == 1 })
	read("queued")
	eventually(t, "the queued call has its tip", func() bool { return r.refReads("queued") == 1 })
	r.reads("cached", "name", "cached")
	time.Sleep(200 * time.Millisecond)
	if r.refReads("queued") != 1 || r.packs("queued") != 0 {
		t.Error("a second fetch started while the first one ran")
	}
	release()
	for range 3 {
		if err := <-done; err != nil {
			t.Error(err)
		}
	}
	if r.packs("slow") != 1 {
		t.Errorf("two calls for one commit fetched it %d times", r.packs("slow"))
	}
}

func TestService_AFetchOutlivesTheCallThatStartedIt(t *testing.T) {
	r := newRig(t, options{})
	r.repo("app").Commit("a.txt", "a")
	release := r.holdPacks()
	ctx, cancel := context.WithCancel(context.Background())
	ctx, stop := context.WithTimeout(ctx, 2*time.Second)
	defer stop()
	defer cancel()
	if _, err := r.callCtx(ctx, readTool, args("app", "a.txt")); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want the call's own deadline", err)
	}
	if r.packs("app") != 1 {
		t.Fatalf("%d packs were asked for before the deadline, want 1", r.packs("app"))
	}
	release()
	r.reads("app", "a.txt", "a")
	if r.packs("app") != 1 {
		t.Errorf("the commit was fetched %d times, want once", r.packs("app"))
	}
}

func TestService_AHaltStopsAFetchNoCallWaitsFor(t *testing.T) {
	r := newRig(t, options{})
	r.repo("app").Commit("a.txt", "a")
	ended := make(chan struct{}, 1)
	r.host.Intercept = func(_ http.ResponseWriter, q *http.Request) bool {
		if q.Method != http.MethodPost {
			return false
		}
		<-q.Context().Done()
		ended <- struct{}{}
		return true
	}
	ctx, cancel := context.WithCancel(context.Background())
	go func() {
		eventually(t, "the fetch reaches the host", func() bool { return r.packs("app") == 1 })
		cancel()
	}()
	if _, err := r.callCtx(ctx, readTool, args("app", "a.txt")); !errors.Is(err, context.Canceled) {
		t.Fatalf("err = %v", err)
	}
	select {
	case <-ended:
		t.Fatal("the fetch ended with its call")
	case <-time.After(400 * time.Millisecond):
	}
	r.halted.Store(true)
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		t.Error("the fetch went on after the halt")
	}
}

func TestList_IsCutBeforeItsLimits(t *testing.T) {
	const doc = `sources: [ { name: git, type: git, limits: { maxResultBytes: 2048 }, options: { maxEntries: %d } } ]`
	var files []string
	for i := range 30 {
		files = append(files, fmt.Sprintf("dir/%03d-%s", i, strings.Repeat("n", 100)), "x")
	}
	for _, tc := range []struct {
		name       string
		maxEntries int
		path       string
		check      func(l listing, content string) bool
	}{
		{"entries", 5, "", func(l listing, _ string) bool { return l.Truncated && len(l.Entries) == 5 }},
		{"bytes", 1000, "", func(l listing, content string) bool {
			// One more entry of this size would pass the limit.
			return l.Truncated && len(content) <= 2048 && len(content) > 2048-160
		}},
		{"neither", 1000, files[0], func(l listing, _ string) bool { return !l.Truncated && len(l.Entries) == 1 }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := newRig(t, options{config: fmt.Sprintf(doc, tc.maxEntries)})
			r.repo("app").Commit(files...)
			if l, content := r.list("app", tc.path); !tc.check(l, content) {
				t.Errorf("truncated %v, %d entries, %d bytes: %s", l.Truncated, len(l.Entries), len(content), content)
			}
		})
	}
}

func TestTT16_AnOverlayOnAGitTool(t *testing.T) {
	r := newRig(t, options{config: `
sources:
  - name: git
    type: git
    tools:
      - name: read_repo_file
        description: Reads a file of the platform team's deploy repository.
        inputs:
          repository: { value: platform }
          path: { maxLength: 20, pattern: "^deploy/" }
      - name: list_repo_files
        inputs: { path: { maxLength: 2000 } }`})
	r.repo("platform").Commit("deploy/app.yaml", "a", "deploy/a-rather-long-name.yaml", "b", "other.yaml", "c")
	r.repo("other").Commit("deploy/app.yaml", "WRONG")

	c := r.reg.Store().Current().API()
	if got := fmt.Sprint(c.Unavailable); got != fmt.Sprint([]api.Unavailable{{Source: "git", Tool: "list_repo_files", Reason: api.AvailOverlayLoosens}}) {
		t.Errorf("unavailable = %s, want list_repo_files alone, OverlayLoosens", got)
	}
	if len(c.Tools) != 1 || c.Tools[0].WireName != readTool || c.Tools[0].DisplayName != "git.read_repo_file" || len(c.Deferred) != 0 {
		t.Fatalf("tools = %+v, deferred = %+v", c.Tools, c.Deferred)
	}
	d := c.Tools[0]
	if !strings.HasSuffix(d.Description, "\nReads a file of the platform team's deploy repository.") || strings.Contains(string(d.InputSchema), `"repository"`) {
		t.Errorf("definition = %s %s", d.Description, d.InputSchema)
	}
	if !strings.Contains(r.logs.String(), `"msg":"tool overridden","tool":"git.read_repo_file"`) {
		t.Errorf("no tool overridden line: %s", r.logs)
	}

	if res, err := r.call(readTool, `{"path":"deploy/app.yaml"}`); err != nil || res.Content != "a" {
		t.Errorf("the fixed repository gave %q, %v", res.Content, err)
	}
	for what, a := range map[string]string{
		"a path over the overlay's maxLength":  `{"path":"deploy/a-rather-long-name.yaml"}`,
		"a path outside the overlay's pattern": `{"path":"other.yaml"}`,
		"the fixed parameter from the LLM":     args("other", "deploy/app.yaml"),
	} {
		res, err := r.call(readTool, a)
		refused(t, what, res, err, api.ReasonInvalidArguments)
	}
}

func TestSource_BothToolsAreServedWithNoEntry(t *testing.T) {
	r := newRig(t, options{})
	c := r.reg.Store().Current().API()
	var names []string
	for _, d := range c.Tools {
		names = append(names, d.WireName)
		if !json.Valid(d.InputSchema) || d.Source != "git" || d.Kind != api.KindExternal {
			t.Errorf("definition = %+v", d)
		}
	}
	if strings.Join(names, ",") != listTool+","+readTool || len(c.Unavailable) != 0 {
		t.Errorf("tools = %v, unavailable = %v", names, c.Unavailable)
	}
}

func TestReadAt_OnlyTheTipIsRead(t *testing.T) {
	r := newRig(t, options{})
	repo := r.repo("app")
	old := repo.Commit("a.txt", "1").String()
	readAt := func(sha string) (content, tip string, err error) {
		tip, err = r.service.ReadAt(context.Background(), "app", sha, func(tree *gitrepo.Tree) error {
			b, err := tree.ReadText("a.txt", 10)
			content = string(b)
			return err
		})
		return content, tip, err
	}
	if content, tip, err := readAt(old); content != "1" || tip != old || err != nil {
		t.Fatalf("at the tip: %q, %s, %v", content, tip, err)
	}

	// The new tip is read at once, though the old one is held in memory.
	tip := repo.Commit("a.txt", "2").String()
	if content, got, err := readAt(tip); content != "2" || got != tip || err != nil {
		t.Errorf("at the new tip: %q, %s, %v", content, got, err)
	}
	if content, got, err := readAt(old); content != "" || got != tip || !errors.Is(err, git.ErrNotTip) {
		t.Errorf("at the old tip: %q, %s, %v, want ErrNotTip and %s", content, got, err, tip)
	}

	r.unregisterAll()
	_, _, err := readAt(tip)
	refused(t, "unregistered", catalog.Result{}, err, api.ReasonRepositoryNotRegistered)
}

func TestService_ReadsARepositoryWithAGitHubAppCredential(t *testing.T) {
	r := newRig(t, options{})
	r.repo("acme/app").Commit("a.txt", "a")
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	document, err := json.Marshal(map[string]string{"appID": "1", "privateKey": string(pem.EncodeToMemory(
		&pem.Block{Type: "RSA PRIVATE KEY", Bytes: x509.MarshalPKCS1PrivateKey(key)}))})
	if err != nil {
		t.Fatal(err)
	}
	r.setCredential(string(document))

	var minted atomic.Int32
	inner := r.host.Config.Handler
	r.host.Config.Handler = http.HandlerFunc(func(w http.ResponseWriter, q *http.Request) {
		switch q.URL.Path {
		case "/api/v3/repos/acme/app/installation":
			_, _ = io.WriteString(w, `{"id": 7}`)
		case "/api/v3/app/installations/7/access_tokens":
			minted.Add(1)
			r.mu.Lock()
			expires := r.now.Add(time.Hour).UTC().Format(time.RFC3339)
			r.mu.Unlock()
			w.WriteHeader(http.StatusCreated)
			_, _ = io.WriteString(w, `{"token": "`+githost.Token+`", "expires_at": "`+expires+`"}`)
		default:
			inner.ServeHTTP(w, q)
		}
	})
	r.reads("acme/app", "a.txt", "a")
	r.advance(time.Hour)
	r.reads("acme/app", "a.txt", "a")
	if minted.Load() != 2 || r.packs("acme/app") != 1 {
		t.Errorf("%d tokens and %d packs over two hours, want 2 and 1", minted.Load(), r.packs("acme/app"))
	}
}
