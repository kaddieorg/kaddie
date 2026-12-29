// Package gitea is the githost.Repository of Gitea and Forgejo.
//
// Its credential is an access token with the scopes write:repository and
// write:issue. Gitea counts labels and a pull request's comments as issues.
package gitea

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"strings"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

const (
	maxResponseBytes = 4 << 20
	labelColor       = "#5319e7"
	labelsPerPage    = 50
)

// Repository reads through the embedded Remote.
type Repository struct {
	gitrepo.Remote
	api *url.URL
}

var _ githost.Repository = (*Repository)(nil)

// New takes a remote whose URL ends in /<owner>/<name> or /<owner>/<name>.git.
// What comes before is where Gitea is served.
func New(remote gitrepo.Remote) (*Repository, error) {
	parts := strings.Split(strings.Trim(remote.URL.Path, "/"), "/")
	if len(parts) < 2 {
		return nil, errors.New("the repository's URL has no owner and name")
	}
	root, repo := parts[:len(parts)-2], parts[len(parts)-2:]
	repo[1] = strings.TrimSuffix(repo[1], ".git")
	if slices.ContainsFunc(parts, func(p string) bool { return p == "" || p == "." || p == ".." }) || repo[1] == "" {
		return nil, errors.New("the repository's URL has no valid owner and name")
	}
	host := url.URL{Scheme: remote.URL.Scheme, Host: remote.URL.Host}
	return &Repository{Remote: remote, api: join(&host, slices.Concat(root, []string{"api", "v1", "repos"}, repo)...)}, nil
}

func join(u *url.URL, segments ...string) *url.URL {
	escaped := make([]string, len(segments))
	for i, s := range segments {
		escaped[i] = url.PathEscape(s)
	}
	return u.JoinPath(escaped...)
}

// Recognize fails with githost.ErrOtherHost unless the host has Gitea's API,
// which a host that serves the repository over git needn't have. It asks
// without the credential.
func (r *Repository) Recognize(ctx context.Context) error {
	const doing = "read the git host's version"
	u := r.api.JoinPath("..", "..", "..", "version")
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u.String(), nil)
	if err != nil {
		return fmt.Errorf("%s: %w", doing, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := r.HTTP.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", doing, err)
	}
	defer resp.Body.Close()
	var answer struct{ Version, Message string }
	decoded := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(&answer) == nil
	switch {
	case resp.StatusCode >= http.StatusInternalServerError, resp.StatusCode == http.StatusTooManyRequests:
		return fmt.Errorf("%s: %w", doing, githost.StatusError(resp.StatusCode))
	case decoded && resp.StatusCode == http.StatusOK && answer.Version != "":
		return nil
	// What Gitea answers when it shows nothing to a visitor who isn't signed in.
	case decoded && resp.StatusCode == http.StatusForbidden && answer.Message != "":
		return nil
	}
	return githost.ErrOtherHost
}

func (r *Repository) Distance(ctx context.Context, base, tip plumbing.Hash) (commits int, ancestor bool, err error) {
	outside, err := r.countCommits(ctx, base, tip)
	if answered(err, http.StatusNotFound) {
		// Gitea says the same when it is the repository that it can't find.
		_, err = r.countCommits(ctx, tip, tip)
		return 0, false, err
	}
	if err != nil || outside > 0 {
		return 0, false, err
	}
	commits, err = r.countCommits(ctx, tip, base)
	return commits, err == nil, err
}

// countCommits counts the commits reachable from sha and not from not. It
// doesn't use Gitea's compare, which says that two commits with no common
// ancestor are 0 commits apart, and sends every commit between any others.
func (r *Repository) countCommits(ctx context.Context, sha, not plumbing.Hash) (int, error) {
	const doing = "count the commits"
	u := r.path("commits")
	u.RawQuery = url.Values{
		"sha": {sha.String()}, "not": {not.String()}, "limit": {"1"},
		"stat": {"false"}, "verification": {"false"}, "files": {"false"},
	}.Encode()
	resp, err := r.send(ctx, doing, http.MethodGet, u, nil)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	n, err := strconv.ParseUint(resp.Header.Get("X-Total-Count"), 10, 31)
	if err != nil {
		return 0, errors.New(doing + ": the git host's answer has no valid X-Total-Count")
	}
	return int(n), nil
}

func (r *Repository) Push(ctx context.Context, branch string, commit *object.Commit, objects []plumbing.EncodedObject) (plumbing.Hash, error) {
	return githost.Push(ctx, r.Remote, branch, commit, objects)
}

type pullRequest struct {
	Number int64  `json:"number"`
	URL    string `json:"html_url"`
	State  string `json:"state"`
	Title  string `json:"title"`
	Body   string `json:"body"`
}

func (r *Repository) OpenPullRequest(ctx context.Context, pr githost.NewPullRequest) (githost.PullRequest, error) {
	const doing = "open the pull request"
	label, err := r.label(ctx, pr.Label)
	if err != nil {
		return githost.PullRequest{}, err
	}
	in := struct {
		Head   string  `json:"head"`
		Base   string  `json:"base"`
		Title  string  `json:"title"`
		Body   string  `json:"body"`
		Labels []int64 `json:"labels"`
	}{pr.Branch, pr.Target, pr.Title, pr.Body, []int64{label}}
	var out pullRequest
	err = r.call(ctx, doing, http.MethodPost, r.path("pulls"), in, &out)
	if answered(err, http.StatusConflict) {
		if err := r.call(ctx, "read the open pull request", http.MethodGet, r.path("pulls", pr.Target, pr.Branch), nil, &out); err != nil {
			return githost.PullRequest{}, err
		}
		if out.State != "open" || out.Title != pr.Title {
			return githost.PullRequest{}, githost.ErrPullRequestExists
		}
		if out.Body != pr.Body {
			if err := r.call(ctx, "correct the pull request", http.MethodPatch, r.path("pulls", strconv.FormatInt(out.Number, 10)), map[string]string{"body": pr.Body}, nil); err != nil {
				return githost.PullRequest{}, err
			}
		}
	} else if err != nil {
		return githost.PullRequest{}, err
	}
	if u, err := url.Parse(out.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || out.Number <= 0 {
		return githost.PullRequest{}, errors.New(doing + ": the git host's answer has no valid number and URL")
	}
	return githost.PullRequest{Number: out.Number, URL: out.URL}, nil
}

// label returns the ID of the repository's label name. Gitea takes only IDs
// for a new pull request, and lets two labels have one name.
func (r *Repository) label(ctx context.Context, name string) (int64, error) {
	type label struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	for page := 1; ; page++ {
		u := r.path("labels")
		u.RawQuery = url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(labelsPerPage)}}.Encode()
		var labels []label
		if err := r.call(ctx, "list the labels", http.MethodGet, u, nil, &labels); err != nil {
			return 0, err
		}
		if i := slices.IndexFunc(labels, func(l label) bool { return l.Name == name }); i >= 0 {
			return labels[i].ID, nil
		}
		// The host may cap a page below the limit asked for.
		if len(labels) == 0 {
			break
		}
	}
	var made label
	err := r.call(ctx, "create the label", http.MethodPost, r.path("labels"), map[string]string{"name": name, "color": labelColor}, &made)
	return made.ID, err
}

func (r *Repository) Comment(ctx context.Context, pullRequest int64, body string) error {
	return r.call(ctx, "comment on the pull request", http.MethodPost,
		r.path("issues", strconv.FormatInt(pullRequest, 10), "comments"), map[string]string{"body": body}, nil)
}

func (r *Repository) ClosePullRequest(ctx context.Context, pullRequest int64) error {
	err := r.call(ctx, "close the pull request", http.MethodPatch,
		r.path("pulls", strconv.FormatInt(pullRequest, 10)), map[string]string{"state": "closed"}, nil)
	if answered(err, http.StatusPreconditionFailed) {
		return githost.ErrMerged
	}
	return err
}

func (r *Repository) SetStatus(ctx context.Context, sha plumbing.Hash, status githost.Status) error {
	return r.call(ctx, "set the commit status", http.MethodPost, r.path("statuses", sha.String()),
		map[string]string{"context": status.Context, "state": string(status.State), "description": status.Description}, nil)
}

func (r *Repository) path(segments ...string) *url.URL { return join(r.api, segments...) }

func answered(err error, status int) bool {
	var e githost.StatusError
	return errors.As(err, &e) && int(e) == status
}

// call sends in as JSON, unless it is nil, and decodes the answer into out,
// unless it is nil.
func (r *Repository) call(ctx context.Context, doing, method string, u *url.URL, in, out any) error {
	resp, err := r.send(ctx, doing, method, u, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxResponseBytes)).Decode(out); err != nil {
		return fmt.Errorf("%s: read the git host's answer: %w", doing, err)
	}
	return nil
}

// send sends in as JSON, unless it is nil. Gitea answers every write used here
// with 201; anything else, such as the page a redirect turned the write into,
// is an error. The caller closes the body.
func (r *Repository) send(ctx context.Context, doing, method string, u *url.URL, in any) (*http.Response, error) {
	want := http.StatusCreated
	if method == http.MethodGet {
		want = http.StatusOK
	}
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", doing, err)
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u.String(), body)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Content-Type", "application/json")
	resp, err := r.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	if resp.StatusCode == want {
		return resp, nil
	}
	_ = resp.Body.Close()
	if resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
		return nil, fmt.Errorf("%s: %w", doing, gitrepo.ErrUnauthorized)
	}
	return nil, fmt.Errorf("%s: %w", doing, githost.StatusError(resp.StatusCode))
}
