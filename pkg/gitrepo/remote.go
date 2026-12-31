package gitrepo

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/capability"
	"github.com/go-git/go-git/v5/plumbing/protocol/packp/sideband"
	"github.com/go-git/go-git/v5/plumbing/transport"
	githttp "github.com/go-git/go-git/v5/plumbing/transport/http"
)

// Remote is one repository on a git host.
type Remote struct {
	URL *url.URL
	// HTTP sends every request to the repository's origin. It is required:
	// go-git would fall back to net/http's default transport, which has no
	// destination rules.
	HTTP       *http.Client
	Credential Credential
	// API is how the host's REST API is reached. The zero value is the
	// repository's origin, HTTP, and HTTP basic authentication.
	API API
}

// API is how Remote.Do reaches a host's REST API.
type API struct {
	// Origin is the scheme and host of the API, or nil for the repository's.
	Origin *url.URL
	// HTTP sends the API's requests. It is required with Origin.
	HTTP *http.Client
	Auth APIAuth
}

// APIAuth is how the credential is put on a request to the API.
type APIAuth int

const (
	APIBasic APIAuth = iota
	APIBearer
)

// Tip returns the commit the host advertises for branch.
func (r Remote) Tip(ctx context.Context, branch string) (plumbing.Hash, error) {
	_, adv, err := r.connect(ctx)
	if errors.Is(err, transport.ErrEmptyRemoteRepository) {
		return plumbing.ZeroHash, ErrBranchNotFound
	}
	if err != nil {
		return plumbing.ZeroHash, err
	}
	tip, ok := adv.References[plumbing.NewBranchReferenceName(branch).String()]
	if !ok {
		return plumbing.ZeroHash, ErrBranchNotFound
	}
	return tip, nil
}

// Fetch writes the tree of commit sha to dir, without the commit's history,
// for Open to read. dir appears complete or not at all; its parent must
// exist. A dir that already holds the commit is left as it is.
//
// A pack over maxPackBytes, or one holding an object too large to index in
// memory, fails with ErrTooLarge. ErrCommitGone means the branch moved: get
// its tip again and fetch that.
func (r Remote) Fetch(ctx context.Context, sha plumbing.Hash, dir string, maxPackBytes int64) error {
	if _, err := Open(dir, sha); err == nil {
		return nil
	}
	session, adv, err := r.connect(ctx)
	if errors.Is(err, transport.ErrEmptyRemoteRepository) {
		return ErrCommitGone
	}
	if err != nil {
		return err
	}
	if !adv.Capabilities.Supports(capability.Shallow) {
		return errors.New("the git host doesn't support shallow fetches")
	}
	req, err := depthOne(sha, adv.Capabilities)
	if err != nil {
		return err
	}
	// go-git leaves the response body open when it can't decode the start of
	// it; ending the request's context closes it.
	reqCtx, cancel := context.WithCancel(ctx)
	defer cancel()
	resp, err := session.UploadPack(reqCtx, req)
	if err != nil {
		if err = RequestError(ctx, "fetch the commit", err); refusedWant(err) {
			return ErrCommitGone
		}
		return err
	}
	defer resp.Close()
	var pack io.Reader = resp
	if req.Capabilities.Supports(capability.Sideband64k) {
		pack = sideband.NewDemuxer(sideband.Sideband64k, resp)
	}

	tmp, err := os.MkdirTemp(filepath.Dir(dir), ".fetch-*")
	if err != nil {
		return err
	}
	defer os.RemoveAll(tmp)
	if err := storePack(ctx, tmp, pack, maxPackBytes); err != nil {
		return RequestError(ctx, "fetch the commit", err)
	}
	if _, err := Open(tmp, sha); err != nil {
		return fmt.Errorf("the git host's pack doesn't hold the commit: %w", err)
	}
	return os.Rename(tmp, dir)
}

func depthOne(sha plumbing.Hash, offered *capability.List) (*packp.UploadPackRequest, error) {
	req := packp.NewUploadPackRequest()
	req.Wants = []plumbing.Hash{sha}
	req.Depth = packp.DepthCommits(1)
	for _, c := range []capability.Capability{capability.Shallow, capability.Sideband64k, capability.OFSDelta, capability.NoProgress} {
		if !offered.Supports(c) {
			continue
		}
		if err := req.Capabilities.Set(c); err != nil {
			return nil, err
		}
	}
	return req, nil
}

// connect reads the ref advertisement. The session it returns sends to where
// a redirect of the advertisement led.
func (r Remote) connect(ctx context.Context) (transport.UploadPackSession, *packp.AdvRefs, error) {
	git, ep, auth, err := r.Transport()
	if err != nil {
		return nil, nil, err
	}
	session, err := git.NewUploadPackSession(ep, auth)
	if err != nil {
		return nil, nil, err
	}
	adv, err := session.AdvertisedReferencesContext(ctx)
	if err != nil {
		return nil, nil, RequestError(ctx, "read the repository's refs", err)
	}
	return session, adv, nil
}

// Transport returns what a go-git session with the repository is opened with.
// Map the session's errors with RequestError.
func (r Remote) Transport() (transport.Transport, *transport.Endpoint, transport.AuthMethod, error) {
	auth, err := r.auth(r.HTTP)
	if err != nil {
		return nil, nil, nil, err
	}
	u := *r.URL
	u.User = nil
	ep, err := transport.NewEndpoint(u.String())
	if err != nil {
		return nil, nil, nil, err
	}
	hc := *r.HTTP
	hc.Transport = refsLimit{next: hc.Transport}
	return githttp.NewClient(&hc), ep, auth, nil
}

// Do sends req to the host's API with the credential. It refuses a request to
// any other origin than the API's.
func (r Remote) Do(req *http.Request) (*http.Response, error) {
	origin, client := r.URL, r.HTTP
	if r.API.Origin != nil {
		origin, client = r.API.Origin, r.API.HTTP
	}
	auth, err := r.auth(client)
	if err != nil {
		return nil, err
	}
	if req.URL.Scheme != origin.Scheme || req.URL.Host != origin.Host {
		return nil, errors.New("gitrepo: the request is not for the origin of the host's API")
	}
	if r.API.Auth == APIBearer {
		req.Header.Set("Authorization", "Bearer "+auth.Password)
	} else {
		auth.SetAuth(req)
	}
	return client.Do(req) //nolint:gosec // G704: the origin is checked above, and redirects are the client's to refuse.
}

func (r Remote) auth(client *http.Client) (*githttp.BasicAuth, error) {
	if client == nil || client.Transport == nil {
		return nil, errors.New("gitrepo: a Remote's HTTP client has no transport")
	}
	if r.Credential.IsGitHubApp() {
		return nil, errors.New("gitrepo: an app's credential is sent only as the token AppTokens trades it for")
	}
	if r.Credential.token == "" {
		return nil, ErrNoCredential
	}
	return &githttp.BasicAuth{Username: username, Password: r.Credential.token}, nil
}

// maxRefsBytes caps a host's list of refs. It is parsed in memory, whatever
// Remote.HTTP lets through for a pack.
const maxRefsBytes = 4 << 20

type refsLimit struct{ next http.RoundTripper }

func (t refsLimit) RoundTrip(req *http.Request) (*http.Response, error) {
	resp, err := t.next.RoundTrip(req)
	if err != nil || !strings.HasSuffix(req.URL.Path, "/info/refs") {
		return resp, err
	}
	resp.Body = &refsBody{ReadCloser: resp.Body, left: maxRefsBytes}
	return resp, nil
}

type refsBody struct {
	io.ReadCloser
	left int64
}

func (b *refsBody) Read(p []byte) (int, error) {
	if b.left <= 0 {
		return 0, fmt.Errorf("the repository's list of refs is %w of %d bytes", ErrTooLarge, maxRefsBytes)
	}
	if int64(len(p)) > b.left {
		p = p[:b.left]
	}
	n, err := b.ReadCloser.Read(p)
	b.left -= int64(n)
	return n, err
}

// RequestError maps what go-git returns for a failed request. The text a host
// sends with a 401, 403 or 404 is dropped. An error of Remote.HTTP's
// transport still matches errors.As.
func RequestError(ctx context.Context, doing string, err error) error {
	if ctx.Err() != nil {
		return fmt.Errorf("%s: %w", doing, ctx.Err())
	}
	switch {
	case errors.Is(err, transport.ErrAuthenticationRequired), errors.Is(err, transport.ErrAuthorizationFailed):
		return ErrUnauthorized
	case errors.Is(err, transport.ErrRepositoryNotFound):
		return ErrRepoNotFound
	}
	// UnexpectedError has no Unwrap method.
	var unexpected *plumbing.UnexpectedError
	if errors.As(err, &unexpected) {
		err = unexpected.Err
	}
	return fmt.Errorf("%s: %w", doing, err)
}

// refusedWant says whether the host answered that it doesn't serve the wanted
// commit. go-git keeps only the text of git's error line.
func refusedWant(err error) bool { return strings.Contains(err.Error(), "not our ref") }
