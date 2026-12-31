package git

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"log/slog"
	"net/url"
	"path"
	"runtime/debug"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"golang.org/x/sync/singleflight"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/result"
)

// The limits of one fetch. The source's timeout and maxResponseBytes don't
// apply to it: a fetch brings the whole tree, and goes on after a call that
// waits for it runs out of time.
const (
	maxPackBytes = 256 << 20
	fetchTimeout = 60 * time.Second
)

const (
	// maxRefsBytes caps the list of refs, which is read into memory.
	maxRefsBytes = 4 << 20
	// tipTTL is how long a branch's tip is served without asking the host.
	tipTTL = 30 * time.Second
	// haltPoll is how often a request to a git host checks the kill switch.
	haltPoll = 250 * time.Millisecond
	// maxLogBytes cuts text a git host controls in a log line.
	maxLogBytes = 1 << 10

	shaLength = 2 * len(plumbing.Hash{})
)

type Deps struct {
	// Repositories reads the registered repositories, live.
	Repositories func(context.Context) ([]v1alpha1.Repository, error)
	Credentials  gitrepo.Credentials
	// NewClient builds the client of the origin of a repository's URL.
	NewClient func(*url.URL) (*egress.Client, error)
	// Halted reports the kill switch, which stops a fetch no call waits for.
	Halted func(context.Context) bool
	// CacheDir holds the fetched trees. What an earlier process left there is
	// deleted.
	CacheDir string
	// CacheBytes is the size limit of the volume CacheDir is on.
	CacheBytes int64
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	Log *slog.Logger
}

// Service reads the registered repositories. Every method finds the
// registration first, then the host's credential, then the branch's tip, and
// only then uses a tree it holds.
type Service struct {
	Deps
	cache     *cache
	cacheErr  error
	packLimit int64

	flights singleflight.Group
	// fetching holds the one fetch the process runs at a time: indexing a
	// pack can take hundreds of megabytes of memory.
	fetching  chan struct{}
	appTokens gitrepo.AppTokens

	mu      sync.Mutex
	clients map[string]*egress.Client
	tips    map[string]tip
}

type tip struct {
	sha plumbing.Hash
	at  time.Time
}

// NewService prepares the cache directory. A directory that can't be used
// fails Factory, List and Read, not the process.
func NewService(d Deps) *Service {
	if d.Now == nil {
		d.Now = time.Now
	}
	if d.Log == nil {
		d.Log = slog.Default()
	}
	s := &Service{Deps: d, appTokens: gitrepo.AppTokens{Now: d.Now}, fetching: make(chan struct{}, 1), clients: map[string]*egress.Client{}, tips: map[string]tip{}}
	if s.cache, s.cacheErr = newCache(d.CacheDir, d.CacheBytes); s.cacheErr == nil {
		s.packLimit = min(maxPackBytes, s.cache.budget/2)
	}
	return s
}

// HasCredential reports whether the host of a repository's URL has a key in
// the credentials Secret.
func (s *Service) HasCredential(rawURL string) bool {
	u, err := url.Parse(rawURL)
	if err != nil {
		return false
	}
	_, err = s.Credentials.For(u.Hostname())
	return err == nil || errors.Is(err, gitrepo.ErrAppCredential)
}

const readableURLs = "kaddie-tools reads repositories registered with an https:// URL, or http:// for a host in the cluster"

// CheckURL reports why a repository registered with rawURL couldn't be read
// whatever its host's credential, or nil.
func (s *Service) CheckURL(rawURL string) error {
	u, ok := parseURL(rawURL)
	if !ok {
		return errors.New(readableURLs)
	}
	if u.User != nil {
		return errors.New("credentials must not appear in the URL: they belong in the Secret " + s.Credentials.Secret())
	}
	if _, err := s.NewClient(u); err != nil {
		return errors.New(readableURLs)
	}
	return nil
}

// parseURL parses a URL with a scheme and a host that git is read over.
func parseURL(rawURL string) (*url.URL, bool) {
	u, err := url.Parse(rawURL)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Hostname() == "" {
		return nil, false
	}
	return u, true
}

// Tip returns the commit at the tip of the repository's target branch.
func (s *Service) Tip(ctx context.Context, repository string) (string, error) {
	t, err := s.find(ctx, repository)
	if err != nil {
		return "", callError(repository, err)
	}
	sha, err := s.tip(ctx, t)
	if err != nil {
		return "", callError(repository, err)
	}
	return sha.String(), nil
}

// List visits the entries at and below a path at the tip of the repository's
// target branch, as gitrepo.Tree.List does.
func (s *Service) List(ctx context.Context, repository, under string, max int, visit func(gitrepo.Entry) bool) (tipSHA string, truncated bool, err error) {
	if under, err = cleanPath(under); err != nil {
		return "", false, err
	}
	tipSHA, err = s.read(ctx, repository, "", func(tree *gitrepo.Tree) error {
		truncated, err = tree.List(under, max, visit)
		return err
	})
	return tipSHA, truncated, err
}

type File struct {
	TipSHA  string
	Content []byte
}

// Read returns a text file of at most max bytes at the tip of the
// repository's target branch.
func (s *Service) Read(ctx context.Context, repository, file string, max int64) (File, error) {
	file, err := cleanPath(file)
	if err != nil {
		return File{}, err
	}
	var f File
	f.TipSHA, err = s.read(ctx, repository, "", func(tree *gitrepo.Tree) error {
		f.Content, err = tree.ReadText(file, max)
		return err
	})
	if err != nil {
		return File{}, err
	}
	return f, nil
}

// ErrNotTip: the commit is not the tip of the repository's target branch.
var ErrNotTip = errors.New("the commit is not the tip of the target branch")

// ReadAt runs use on the tree of the commit sha, or returns ErrNotTip when
// that is not the tip of the repository's target branch. Either way it returns
// the tip.
func (s *Service) ReadAt(ctx context.Context, repository, sha string, use func(*gitrepo.Tree) error) (tipSHA string, err error) {
	return s.read(ctx, repository, sha, use)
}

// cleanPath returns p without empty and "." segments; "" is the root.
func cleanPath(p string) (string, error) {
	if strings.HasPrefix(p, "/") || slices.Contains(strings.Split(p, "/"), "..") {
		return "", api.NewError(api.ReasonInvalidArguments, `path must be relative to the repository's root and hold no ".."`)
	}
	if p = path.Clean(p); p == "." {
		return "", nil
	}
	return p, nil
}

// target is a registered repository with its host's credential and client.
type target struct {
	gitrepo.Remote
	name   string
	branch string
	client *egress.Client
	// fingerprint is of what the Secret holds. Credential is the
	// token to send, which for a GitHub App changes every hour.
	fingerprint string
}

func (t target) tipKey() string {
	return t.URL.String() + "\x00" + t.branch + "\x00" + t.fingerprint
}

// treeName is the name of a commit's tree in the cache.
func (t target) treeName(sha plumbing.Hash) string {
	repo := sha256.Sum256([]byte(t.URL.String()))
	return hex.EncodeToString(repo[:16]) + "-" + sha.String()
}

func (s *Service) find(ctx context.Context, repository string) (target, error) {
	repos, err := s.Repositories(ctx)
	if err != nil {
		return target{}, fmt.Errorf("read the registered repositories: %w", err)
	}
	i := slices.IndexFunc(repos, func(r v1alpha1.Repository) bool { return r.Name == repository })
	if i < 0 {
		return target{}, api.NewError(api.ReasonRepositoryNotRegistered, fmt.Sprintf("no repository named %q is registered", repository))
	}
	unreadable := api.NewError(api.ReasonInvalidArguments, fmt.Sprintf("repository %s can't be read: %s", repository, readableURLs))
	u, ok := parseURL(repos[i].URL)
	if !ok {
		return target{}, unreadable
	}
	cred, err := s.Credentials.For(u.Hostname())
	if err != nil {
		return target{}, err
	}
	client, err := s.client(u)
	if err != nil {
		return target{}, unreadable
	}
	t := target{Remote: gitrepo.Remote{URL: u, Credential: cred}, name: repository, branch: repos[i].TargetBranch, client: client, fingerprint: cred.Fingerprint()}
	if !cred.IsGitHubApp() {
		return t, nil
	}
	api := gitrepo.GitHubAPI(u)
	origin := &url.URL{Scheme: api.Scheme, Host: api.Host}
	apiClient, err := s.client(origin)
	if err != nil {
		return target{}, unreadable
	}
	remote := t.Remote
	remote.API = gitrepo.API{Origin: origin, HTTP: apiClient.HTTPClient(maxRefsBytes)}
	err = s.ask(ctx, t, func(ctx context.Context) (err error) {
		t.Credential, err = s.appTokens.For(ctx, remote)
		return err
	})
	if err != nil {
		return target{}, err
	}
	return t, nil
}

// client returns the one client of u's origin, so its connections are reused.
func (s *Service) client(u *url.URL) (*egress.Client, error) {
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	s.mu.Lock()
	defer s.mu.Unlock()
	if c, ok := s.clients[origin]; ok {
		return c, nil
	}
	c, err := s.NewClient(u)
	if err != nil {
		return nil, err
	}
	s.clients[origin] = c
	return c, nil
}

func (s *Service) tip(ctx context.Context, t target) (plumbing.Hash, error) {
	key := t.tipKey()
	if sha, ok := s.knownTip(key); ok {
		return sha, nil
	}
	return s.share(ctx, "tip "+key, func(ctx context.Context) (sha plumbing.Hash, err error) {
		if sha, ok := s.knownTip(key); ok {
			return sha, nil
		}
		t.HTTP = t.client.HTTPClient(maxRefsBytes)
		at := s.Now()
		if err = s.ask(ctx, t, func(ctx context.Context) error {
			sha, err = t.Tip(ctx, t.branch)
			return err
		}); err != nil {
			return sha, err
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		for k, old := range s.tips {
			if at.Sub(old.at) >= tipTTL {
				delete(s.tips, k)
			}
		}
		s.tips[key] = tip{sha: sha, at: at}
		return sha, nil
	})
}

func (s *Service) knownTip(key string) (plumbing.Hash, bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	k, ok := s.tips[key]
	return k.sha, ok && s.Now().Sub(k.at) < tipTTL
}

// read runs use on the tree at the repository's tip, fetching it when the
// cache doesn't hold it. A want that isn't "" must be the tip.
func (s *Service) read(ctx context.Context, repository, want string, use func(*gitrepo.Tree) error) (tipSHA string, err error) {
	defer func() { err = callError(repository, err) }()
	t, err := s.find(ctx, repository)
	if err != nil {
		return "", err
	}
	if s.cacheErr != nil {
		return "", s.cacheErr
	}
	for retried, asked := false, false; ctx.Err() == nil; {
		sha, err := s.tip(ctx, t)
		if err != nil {
			return "", err
		}
		if want != "" && sha.String() != want {
			if asked {
				return sha.String(), ErrNotTip
			}
			// Another replica may have shown the agent a newer tip than the
			// one held here.
			asked = true
			s.forgetTip(t.tipKey(), sha)
			continue
		}
		found, err := s.cache.read(t.treeName(sha), func(dir string) error {
			tree, err := gitrepo.Open(dir, sha)
			if err != nil {
				return err
			}
			return use(tree)
		})
		if found {
			return sha.String(), err
		}
		err = s.fetch(ctx, t, sha)
		if errors.Is(err, gitrepo.ErrCommitGone) && !retried {
			retried = true
			s.forgetTip(t.tipKey(), sha)
			continue
		}
		if err != nil {
			return "", err
		}
	}
	return "", ctx.Err()
}

func (s *Service) forgetTip(key string, sha plumbing.Hash) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.tips[key].sha == sha {
		delete(s.tips, key)
	}
}

func (s *Service) fetch(ctx context.Context, t target, sha plumbing.Hash) error {
	name := t.treeName(sha)
	_, err := s.share(ctx, "fetch "+name, func(ctx context.Context) (plumbing.Hash, error) {
		s.fetching <- struct{}{}
		defer func() { <-s.fetching }()
		if s.cache.has(name) {
			return sha, nil
		}
		if err := s.cache.makeRoom(s.packLimit); err != nil {
			return sha, err
		}
		t.HTTP = t.client.HTTPClient(s.packLimit)
		err := s.ask(ctx, t, func(ctx context.Context) error {
			return t.Fetch(ctx, sha, s.cache.path(name), s.packLimit)
		})
		if err != nil {
			return sha, err
		}
		return sha, s.cache.add(name)
	})
	return err
}

// share runs f once for all the calls that want key at that time. f doesn't
// end with the call that started it, so that a later call finds its result.
func (s *Service) share(ctx context.Context, key string, f func(context.Context) (plumbing.Hash, error)) (plumbing.Hash, error) {
	done := s.flights.DoChan(key, func() (_ any, err error) {
		// singleflight ends the process on a panic, and f parses what a git
		// host sends.
		defer func() {
			if p := recover(); p != nil {
				s.Log.Error("reading from a git host panicked", "panic", "redacted", "stack", string(debug.Stack()))
				err = api.NewError(api.ReasonInternal, "internal error")
			}
		}()
		return f(context.WithoutCancel(ctx))
	})
	select {
	case r := <-done:
		sha, _ := r.Val.(plumbing.Hash)
		return sha, r.Err
	case <-ctx.Done():
		return plumbing.ZeroHash, ctx.Err()
	}
}

var errHalted = api.NewError(api.ReasonHalted, "kaddie was halted while it read from the git host: the request was cancelled")

// ask runs f, a request to t's host, until fetchTimeout or a halt. A failure
// that says nothing the model can use means the host didn't answer.
func (s *Service) ask(ctx context.Context, t target, f func(context.Context) error) error {
	ctx, stop := context.WithTimeout(ctx, fetchTimeout)
	defer stop()
	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	go s.watchHalt(ctx, cancel)
	err := f(ctx)
	switch {
	case err == nil:
		return nil
	case errors.Is(context.Cause(ctx), errHalted):
		return errHalted
	case ctx.Err() != nil:
		return ctx.Err()
	case reasonFor(err) != "", errors.As(err, new(*api.Error)):
		return err
	}
	s.Log.Warn("git host request failed", "source", config.GitName, "repository", t.name, "error", result.Cut(err.Error(), maxLogBytes))
	e := api.NewError(api.ReasonSourceUnavailable, "repository "+t.name+": its git host can't be reached or gave no usable answer")
	e.Details = map[string]any{"reason": api.AvailUnreachable}
	return e
}

func (s *Service) watchHalt(ctx context.Context, cancel context.CancelCauseFunc) {
	t := time.NewTicker(haltPoll)
	defer t.Stop()
	for {
		if s.Halted(ctx) && ctx.Err() == nil {
			cancel(errHalted)
			return
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// reasons are what gitrepo's errors are to the model.
var reasons = []struct {
	err    error
	reason string
}{
	{gitrepo.ErrNoCredential, api.ReasonNoGitCredential},
	{gitrepo.ErrAppCredential, api.ReasonSourceAuthFailed},
	{gitrepo.ErrUnauthorized, api.ReasonSourceAuthFailed},
	{gitrepo.ErrRepoNotFound, api.ReasonNotFound},
	{gitrepo.ErrBranchNotFound, api.ReasonNotFound},
	{gitrepo.ErrPathNotFound, api.ReasonNotFound},
	{gitrepo.ErrNotAFile, api.ReasonInvalidArguments},
	{gitrepo.ErrEncrypted, api.ReasonUnsupportedContentType},
	{gitrepo.ErrBinary, api.ReasonUnsupportedContentType},
	{gitrepo.ErrTooLarge, api.ReasonResponseTooLarge},
	{gitrepo.ErrCommitGone, api.ReasonSourceUnavailable},
}

func reasonFor(err error) string {
	for _, r := range reasons {
		if errors.Is(err, r.err) {
			return r.reason
		}
	}
	return ""
}

// callError is err as a call returns it. An error that is neither
// kaddie-tools' own nor gitrepo's is left for the server to map.
func callError(repository string, err error) error {
	if reason := reasonFor(err); reason != "" {
		return api.NewError(reason, fmt.Sprintf("repository %s: %v", repository, err))
	}
	return err
}
