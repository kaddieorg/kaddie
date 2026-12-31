package git_test

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/git"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
	"github.com/kaddieorg/kaddie/test/mocks/githost"
)

const (
	listTool = "git__list_repo_files"
	readTool = "git__read_repo_file"
	mib      = 1 << 20
)

// rig is a source registry whose git source reads from host. The host's
// credential is in place, and nothing is registered.
type rig struct {
	t       *testing.T
	host    *githost.Host
	creds   string
	cache   string
	service *git.Service
	reg     *registry.Registry
	logs    *syncBuffer
	rejects *prometheus.CounterVec
	halted  atomic.Bool

	mu    sync.Mutex
	repos []v1alpha1.Repository
	now   time.Time
}

type options struct {
	config     string
	cacheBytes int64
	// noLoopback keeps the rule that refuses the host's own address.
	noLoopback bool
}

type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuffer) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuffer) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

func newRig(t *testing.T, o options) *rig {
	t.Helper()
	r := &rig{t: t, host: githost.New(t), creds: t.TempDir(), cache: t.TempDir(), logs: &syncBuffer{}, now: time.Unix(1_800_000_000, 0)}
	r.rejects = prometheus.NewCounterVec(prometheus.CounterOpts{Name: "rejected"}, []string{"source", "reason"})
	r.setCredential(githost.Token)
	r.start(o)
	return r
}

// start builds the service and the registry, as a process start does.
func (r *rig) start(o options) {
	r.t.Helper()
	if o.cacheBytes == 0 {
		o.cacheBytes = 64 * mib
	}
	log := slog.New(slog.NewJSONHandler(r.logs, nil))
	metrics := registry.NewMetrics(r.rejects)
	r.service = git.NewService(git.Deps{
		Repositories: func(context.Context) ([]v1alpha1.Repository, error) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return append([]v1alpha1.Repository(nil), r.repos...), nil
		},
		Credentials: gitrepo.NewCredentials(r.creds, "kaddie-git-credentials"),
		NewClient: func(u *url.URL) (*egress.Client, error) {
			c, err := egress.New(egress.Config{
				URL: u, ClusterDomain: "cluster.local", CA: r.host.CA(), AllowLoopback: !o.noLoopback,
				OnRefused: registry.OnRefused(log, metrics, config.GitName),
			})
			if err == nil {
				r.t.Cleanup(c.CloseIdleConnections)
			}
			return c, err
		},
		Halted:   func(context.Context) bool { return r.halted.Load() },
		CacheDir: r.cache, CacheBytes: o.cacheBytes,
		Now: func() time.Time {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.now
		},
		Log: log,
	})
	cfg, err := config.Parse([]byte(o.config))
	if err != nil {
		r.t.Fatal(err)
	}
	r.reg, err = registry.New(registry.Options{
		File: &config.File{Config: cfg}, Types: registry.Factories{config.TypeGit: r.service.Factory}, Log: log, Metrics: metrics,
	})
	if err != nil {
		r.t.Fatal(err)
	}
}

func (r *rig) setCredential(value string) { r.writeCredential("127.0.0.1", value) }

func (r *rig) writeCredential(host, value string) {
	r.t.Helper()
	if err := os.WriteFile(filepath.Join(r.creds, host), []byte(value), 0o600); err != nil {
		r.t.Fatal(err)
	}
}

// repo makes a repository on the host and registers its branch main as name.
func (r *rig) repo(name string) githost.Repo {
	r.t.Helper()
	repo := r.host.Repo(r.t, name+".git")
	r.register(name, r.host.URL+"/"+name+".git", "main")
	return repo
}

func (r *rig) register(name, rawURL, branch string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.repos = append(r.repos, v1alpha1.Repository{Name: name, URL: rawURL, TargetBranch: branch})
}

func (r *rig) unregisterAll() {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.repos = nil
}

func (r *rig) advance(d time.Duration) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.now = r.now.Add(d)
}

// callCtx makes a call as the server does: arguments the tool's schema
// refuses never reach the handler.
func (r *rig) callCtx(ctx context.Context, tool, args string) (catalog.Result, error) {
	r.t.Helper()
	e, err := r.reg.Store().Resolve(tool)
	if err != nil {
		r.t.Errorf("%s: %v", tool, err)
		return catalog.Result{}, err
	}
	if err := e.Schema.Validate(json.RawMessage(args), 0); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, err.Error())
	}
	return e.Handle(ctx, catalog.Call{Session: "s", Run: "r", Args: json.RawMessage(args)})
}

func (r *rig) call(tool, args string) (catalog.Result, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	return r.callCtx(ctx, tool, args)
}

func args(repository, path string) string {
	b, _ := json.Marshal(map[string]string{"repository": repository, "path": path})
	return string(b)
}

// reads fails unless the file at path is content.
func (r *rig) reads(repository, path, content string) {
	r.t.Helper()
	if res, err := r.call(readTool, args(repository, path)); err != nil || res.Content != content {
		r.t.Errorf("reading %s of %s = %.80q, %v, want %.80q", path, repository, res.Content, err, content)
	}
}

// refused fails unless err is an api.Error with reason and nothing came with
// it.
func refused(t *testing.T, what string, res catalog.Result, err error, reason string) api.Error {
	t.Helper()
	var e *api.Error
	if !errors.As(err, &e) || e.Reason != reason || res.Content != "" {
		t.Errorf("%s: got %.80q, %v, want %s", what, res.Content, err, reason)
		return api.Error{}
	}
	return *e
}

func (r *rig) readRefused(what, repository, path, reason string) api.Error {
	r.t.Helper()
	res, err := r.call(readTool, args(repository, path))
	return refused(r.t, what, res, err, reason)
}

type listing struct {
	TipSHA    string
	Truncated bool
	Entries   []struct {
		Path, Kind string
		Size       *int64
	}
}

func (r *rig) list(repository, path string) (listing, string) {
	r.t.Helper()
	res, err := r.call(listTool, args(repository, path))
	if err != nil {
		r.t.Fatalf("listing %q of %s: %v", path, repository, err)
	}
	var l listing
	if err := json.Unmarshal([]byte(res.Content), &l); err != nil || res.ContentType != "application/json" {
		r.t.Fatalf("the listing isn't JSON: %v, %s, %q", err, res.ContentType, res.Content)
	}
	return l, res.Content
}

// refReads and packs count the requests the host got for repository: its
// list of refs, and its packs.
func (r *rig) refReads(repository string) int { return r.requests(http.MethodGet, repository) }
func (r *rig) packs(repository string) int    { return r.requests(http.MethodPost, repository) }

func (r *rig) requests(method, repository string) int {
	n := 0
	for _, q := range r.host.Requests() {
		if q.Method == method && strings.HasPrefix(q.URI, "/"+repository+".git/") {
			n++
		}
	}
	return n
}

// holdPacks makes the host hold every pack request until release is called.
func (r *rig) holdPacks() (release func()) {
	held := make(chan struct{})
	r.host.Intercept = func(_ http.ResponseWriter, q *http.Request) bool {
		if q.Method == http.MethodPost {
			select {
			case <-held:
			case <-q.Context().Done():
			}
		}
		return false
	}
	release = sync.OnceFunc(func() { close(held) })
	r.t.Cleanup(release)
	return release
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(20 * time.Second); !cond(); time.Sleep(10 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatalf("never happened: %s", what)
		}
	}
}

// noise is n bytes that don't compress, different for each seed.
func noise(seed uint64, n int) string {
	const hex = "0123456789abcdef"
	b := make([]byte, n)
	for i := range b {
		seed ^= seed << 13
		seed ^= seed >> 7
		seed ^= seed << 17
		b[i] = hex[seed>>60]
	}
	return string(b)
}
