// Package source is how the render step and the push step reach a proposal's
// repository: the git host that serves it, the tree of the base commit, and
// the reasons why an attempt is repeated.
package source

import (
	"context"
	"errors"
	"net/url"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/githost/gitea"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
)

// maxBaseAge is how many commits the base may be behind the tip (GitOps
// §7.1.2 item 5).
const maxBaseAge = 500

// ErrBaseTooOld: the base commit is no ancestor of the tip, or too far behind.
var ErrBaseTooOld = errors.New("the base commit is too old")

// Hosts opens the git hosts of registered repositories. It serves one
// goroutine at a time.
type Hosts struct {
	credentials gitrepo.Credentials
	newClient   func(*url.URL) (*egress.Client, error)
	maxBytes    int64
	clients     map[string]*egress.Client
}

// NewHosts takes the function that builds the client of a git host's origin,
// and the size of the largest pack that will be fetched.
func NewHosts(credentials gitrepo.Credentials, newClient func(*url.URL) (*egress.Client, error), maxPackBytes int64) *Hosts {
	// The protocol and a proposal's edits add a little to a pack, whose own
	// limit must be the one that is reached.
	return &Hosts{credentials: credentials, newClient: newClient, maxBytes: maxPackBytes + maxPackBytes/16 + 8<<20, clients: map[string]*egress.Client{}}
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

// Open returns the git host of repo with the credential its Secret holds now.
// It sends nothing.
func (h *Hosts) Open(repo v1alpha1.Repository) (*gitea.Repository, error) {
	unsupported := &Retry{Reason: URLNotSupported}
	u, err := url.Parse(repo.URL)
	if err != nil || u.Hostname() == "" {
		return nil, unsupported
	}
	origin := strings.ToLower(u.Scheme + "://" + u.Host)
	c := h.clients[origin]
	if c == nil {
		if c, err = h.newClient(u); err != nil {
			return nil, unsupported
		}
		h.clients[origin] = c
	}
	credential, err := h.credentials.For(u.Hostname())
	if err != nil {
		return nil, HostError(err)
	}
	host, err := gitea.New(gitrepo.Remote{URL: u, HTTP: c.HTTPClient(h.maxBytes), Credential: credential})
	if err != nil {
		return nil, unsupported
	}
	return host, nil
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
