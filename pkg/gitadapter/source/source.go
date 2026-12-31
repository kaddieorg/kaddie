// Package source is how the render step and the push step reach a proposal's
// repository: the git host that serves it, the tree of the base commit, and
// the reasons why an attempt is repeated.
package source

import (
	"context"
	"errors"
	"net/http"
	"net/url"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/githost/gitea"
	"github.com/kaddieorg/kaddie/pkg/githost/github"
	"github.com/kaddieorg/kaddie/pkg/githost/gitlab"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
)

// maxBaseAge is how many commits the base may be behind the tip (GitOps
// §7.1.2 item 5).
const maxBaseAge = 500

// ErrBaseTooOld: the base commit is no ancestor of the tip, or too far behind.
var ErrBaseTooOld = errors.New("the base commit is too old")

type adapter struct {
	apiOrigin func(repo *url.URL) *url.URL
	open      func(gitrepo.Remote) (githost.Repository, error)
}

var adapters = map[githost.Kind]adapter{
	githost.Gitea:  {open: func(r gitrepo.Remote) (githost.Repository, error) { return gitea.New(r) }},
	githost.GitHub: {apiOrigin: githubAPIOrigin, open: func(r gitrepo.Remote) (githost.Repository, error) { return github.New(r) }},
	githost.GitLab: {open: func(r gitrepo.Remote) (githost.Repository, error) { return gitlab.New(r) }},
}

func githubAPIOrigin(repo *url.URL) *url.URL {
	api := gitrepo.GitHubAPI(repo)
	return &url.URL{Scheme: api.Scheme, Host: api.Host}
}

// Hosts opens the git hosts of registered repositories. It serves one
// goroutine at a time.
type Hosts struct {
	credentials gitrepo.Credentials
	kinds       githost.Kinds
	newClient   func(*url.URL) (*egress.Client, error)
	maxBytes    int64
	clients     map[string]*egress.Client
	appTokens   gitrepo.AppTokens
}

// NewHosts takes the kinds of the git hosts, the function that builds the
// client of an origin, and the size of the largest pack that will be fetched.
func NewHosts(credentials gitrepo.Credentials, kinds githost.Kinds, newClient func(*url.URL) (*egress.Client, error), maxPackBytes int64) *Hosts {
	// The protocol and a proposal's edits add a little to a pack, whose own
	// limit must be the one that is reached.
	return &Hosts{credentials: credentials, kinds: kinds, newClient: newClient, maxBytes: maxPackBytes + maxPackBytes/16 + 8<<20, clients: map[string]*egress.Client{}}
}

// Credential returns why the host of a repository URL has no credential to
// use, or nil.
func (h *Hosts) Credential(repositoryURL string) error {
	u, err := url.Parse(repositoryURL)
	if err != nil || u.Hostname() == "" {
		return &Retry{Reason: URLNotSupported}
	}
	if _, err := h.credentials.For(u.Hostname()); err != nil {
		return HostError(err)
	}
	return nil
}

// Secret is the name of the git credentials Secret, for a message to a person.
func (h *Hosts) Secret() string { return h.credentials.Secret() }

func (h *Hosts) Kind(host string) (githost.Kind, bool) { return h.kinds.Of(host) }

// Open returns the git host of repo with the credential its Secret holds now.
// A token is sent nothing. A GitHub App's credential is traded for a token,
// which asks the host unless a token is kept; on a host of another kind than
// github it fails with CredentialRefused. A host with no kind, or of a kind
// that no adapter serves, fails with HostNotSupported.
func (h *Hosts) Open(ctx context.Context, repo v1alpha1.Repository) (githost.Repository, error) {
	unsupported := &Retry{Reason: URLNotSupported}
	u, err := url.Parse(repo.URL)
	if err != nil || u.Hostname() == "" {
		return nil, unsupported
	}
	client, err := h.client(u)
	if err != nil {
		return nil, unsupported
	}
	kind, ok := h.kinds.Of(u.Hostname())
	if !ok {
		return nil, &Retry{Reason: HostNotSupported, Detail: githost.ErrNoKind.Error()}
	}
	a, ok := adapters[kind]
	if !ok {
		return nil, &Retry{Reason: HostNotSupported, Detail: "there is no adapter for the kind " + string(kind)}
	}
	credential, err := h.credentials.For(u.Hostname())
	if err != nil {
		return nil, HostError(err)
	}
	if credential.IsGitHubApp() && kind != githost.GitHub {
		return nil, &Retry{Reason: CredentialRefused, Detail: "it is a GitHub App's, and the kind of the git host is " + string(kind)}
	}
	remote := gitrepo.Remote{URL: u, HTTP: client, Credential: credential}
	if a.apiOrigin != nil {
		origin := a.apiOrigin(u)
		apiClient, err := h.client(origin)
		if err != nil {
			return nil, unsupported
		}
		remote.API = gitrepo.API{Origin: origin, HTTP: apiClient}
	}
	if remote.Credential, err = h.appTokens.For(ctx, remote); err != nil {
		return nil, HostError(err)
	}
	host, err := a.open(remote)
	if err != nil {
		return nil, unsupported
	}
	return host, nil
}

func (h *Hosts) client(u *url.URL) (*http.Client, error) {
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	c := h.clients[origin]
	if c == nil {
		var err error
		if c, err = h.newClient(u); err != nil {
			return nil, err
		}
		h.clients[origin] = c
	}
	return c.HTTPClient(h.maxBytes), nil
}

// FetchBase writes the tree of the base commit to dir and opens it, after
// checking its age against tip, the commit at the tip of the target branch. An
// error is as HostError returns it, or ErrBaseTooOld.
func FetchBase(ctx context.Context, host githost.Repository, tip plumbing.Hash, baseSHA, dir string, maxPackBytes int64) (*gitrepo.Tree, error) {
	// go-git reads SHA-1 repositories only, and none of their commits has a
	// longer ID.
	if len(baseSHA) != len(tip.String()) {
		return nil, ErrBaseTooOld
	}
	base := plumbing.NewHash(baseSHA)
	if base != tip {
		commits, ancestor, err := host.Distance(ctx, base, tip)
		if err != nil {
			err = HostError(err)
			var retry *Retry
			if errors.As(err, &retry) && retry.Detail == "" {
				retry.Detail = "the git host's API didn't say how old the base commit is"
			}
			return nil, err
		}
		if !ancestor || commits > maxBaseAge {
			return nil, ErrBaseTooOld
		}
	}
	err := host.Fetch(ctx, base, dir, maxPackBytes)
	if errors.Is(err, gitrepo.ErrCommitGone) {
		return nil, ErrBaseTooOld
	}
	if err != nil {
		return nil, HostError(err)
	}
	return gitrepo.Open(dir, base)
}
