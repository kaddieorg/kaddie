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
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"

	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

const (
	maxResponseBytes = 4 << 20
	labelColor       = "#5319e7"
	perPage          = 50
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
	// A proxy in front of the host can ask for a sign-in of its own.
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden,
		resp.StatusCode == http.StatusProxyAuthRequired, resp.StatusCode == http.StatusRequestTimeout:
		return fmt.Errorf("%s: %w", doing, githost.StatusError(resp.StatusCode))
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
	return githost.Push(ctx, r.Remote, branch, commit, objects, githost.HookDeclined)
}

type user struct {
	Login string `json:"login"`
}

type pullRequest struct {
	Number      int64     `json:"number"`
	URL         string    `json:"html_url"`
	User        user      `json:"user"`
	State       string    `json:"state"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	Merged      bool      `json:"merged"`
	MergeCommit string    `json:"merge_commit_sha"`
	MergedAt    time.Time `json:"merged_at"`
	MergedBy    user      `json:"merged_by"`
	ClosedAt    time.Time `json:"closed_at"`
	Head        struct {
		// Label stays the branch's name when the branch is gone, unlike ref.
		Label  string `json:"label"`
		SHA    string `json:"sha"`
		RepoID int64  `json:"repo_id"`
	} `json:"head"`
	Base struct {
		RepoID int64 `json:"repo_id"`
	} `json:"base"`
}

func (p pullRequest) checked(doing string) (githost.PullRequest, error) {
	if u, err := url.Parse(p.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || p.Number <= 0 {
		return githost.PullRequest{}, errors.New(doing + ": the git host's answer has no valid number and URL")
	}
	out := githost.PullRequest{
		Number: p.Number, URL: p.URL, Author: p.User.Login, Title: p.Title, Body: p.Body,
		Head: plumbing.NewHash(p.Head.SHA),
	}
	if p.Head.RepoID == p.Base.RepoID {
		out.Branch = p.Head.Label
	}
	switch {
	case p.Merged:
		out.State, out.MergeCommit, out.MergedAt, out.MergedBy = githost.PullRequestMerged, p.MergeCommit, p.MergedAt, p.MergedBy.Login
	case p.State == "closed":
		out.State = githost.PullRequestClosed
	case p.State == "open":
		out.State = githost.PullRequestOpen
	default:
		return githost.PullRequest{}, errors.New(doing + ": the git host's answer has no known state")
	}
	return out, nil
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
		return githost.PullRequest{}, githost.ErrPullRequestExists
	}
	if err != nil {
		return githost.PullRequest{}, err
	}
	return out.checked(doing)
}

func (r *Repository) PullRequest(ctx context.Context, number int64) (githost.PullRequest, error) {
	return r.pullRequest(ctx, r.path("pulls", strconv.FormatInt(number, 10)))
}

func (r *Repository) PullRequestFrom(ctx context.Context, branch, target string) (githost.PullRequest, error) {
	return r.pullRequest(ctx, r.path("pulls", target, branch))
}

func (r *Repository) pullRequest(ctx context.Context, u *url.URL) (githost.PullRequest, error) {
	const doing = "read the pull request"
	var in pullRequest
	err := r.call(ctx, doing, http.MethodGet, u, nil, &in)
	if answered(err, http.StatusNotFound) {
		return githost.PullRequest{}, githost.ErrNoPullRequest
	}
	if err != nil {
		return githost.PullRequest{}, err
	}
	out, err := in.checked(doing)
	if err != nil {
		return githost.PullRequest{}, err
	}
	switch out.State {
	case githost.PullRequestMerged:
		out.ApprovedBy, err = r.approvers(ctx, out.Number)
	case githost.PullRequestClosed:
		out.ClosedBy, err = r.closer(ctx, out.Number, in.ClosedAt)
	}
	return out, err
}

// approvers leaves out an approval that Gitea doesn't count: one that was
// dismissed or replaced, or that a user without write access gave.
func (r *Repository) approvers(ctx context.Context, number int64) (out []string, err error) {
	type review struct {
		User      user   `json:"user"`
		State     string `json:"state"`
		Official  bool   `json:"official"`
		Dismissed bool   `json:"dismissed"`
	}
	err = pages(ctx, r, "list the reviews", r.path("pulls", strconv.FormatInt(number, 10), "reviews"), nil, func(page []review) bool {
		for _, v := range page {
			if v.State == "APPROVED" && v.Official && !v.Dismissed && !slices.Contains(out, v.User.Login) {
				out = append(out, v.User.Login)
			}
		}
		return false
	})
	return out, err
}

// closer is who closed the pull request at closedAt, which only its timeline
// says.
func (r *Repository) closer(ctx context.Context, number int64, closedAt time.Time) (login string, err error) {
	type event struct {
		Type string `json:"type"`
		User user   `json:"user"`
	}
	err = pages(ctx, r, "read the timeline", r.path("issues", strconv.FormatInt(number, 10), "timeline"), url.Values{"since": {closedAt.Format(time.RFC3339)}}, func(page []event) bool {
		for _, e := range page {
			if e.Type == "close" {
				login = e.User.Login
			}
		}
		return false
	})
	return login, err
}

// pages gives each page of a list to use, until use returns true. The host may
// cap a page below the limit asked for, so only an empty one is the last.
func pages[T any](ctx context.Context, r *Repository, doing string, u *url.URL, query url.Values, use func([]T) bool) error {
	for number := 1; ; number++ {
		q := url.Values{"page": {strconv.Itoa(number)}, "limit": {strconv.Itoa(perPage)}}
		for k, v := range query {
			q[k] = v
		}
		u.RawQuery = q.Encode()
		var page []T
		if err := r.call(ctx, doing, http.MethodGet, u, nil, &page); err != nil {
			return err
		}
		if len(page) == 0 || use(page) {
			return nil
		}
	}
}

// label returns the ID of the repository's label name. Gitea takes only IDs
// for a new pull request, and lets two labels have one name.
func (r *Repository) label(ctx context.Context, name string) (int64, error) {
	type label struct {
		ID   int64  `json:"id"`
		Name string `json:"name"`
	}
	var found int64
	if err := pages(ctx, r, "list the labels", r.path("labels"), nil, func(page []label) bool {
		i := slices.IndexFunc(page, func(l label) bool { return l.Name == name })
		if i >= 0 {
			found = page[i].ID
		}
		return i >= 0
	}); err != nil || found != 0 {
		return found, err
	}
	var made label
	err := r.call(ctx, "create the label", http.MethodPost, r.path("labels"), map[string]string{"name": name, "color": labelColor}, &made)
	return made.ID, err
}

func (r *Repository) SetPullRequestBody(ctx context.Context, pullRequest int64, body string) error {
	return r.call(ctx, "correct the pull request", http.MethodPatch,
		r.path("pulls", strconv.FormatInt(pullRequest, 10)), map[string]string{"body": body}, nil)
}

func (r *Repository) Comment(ctx context.Context, pullRequest int64, body string) error {
	return r.call(ctx, "comment on the pull request", http.MethodPost,
		r.path("issues", strconv.FormatInt(pullRequest, 10), "comments"), map[string]string{"body": body}, nil)
}

// CommentsSince asks once: Gitea sends all comments that changed since then.
func (r *Repository) CommentsSince(ctx context.Context, pullRequest int64, since time.Time) (out []githost.Comment, err error) {
	var comments []struct {
		User    user      `json:"user"`
		Body    string    `json:"body"`
		Created time.Time `json:"created_at"`
	}
	u := r.path("issues", strconv.FormatInt(pullRequest, 10), "comments")
	u.RawQuery = url.Values{"since": {since.Format(time.RFC3339)}}.Encode()
	if err := r.call(ctx, "list the comments", http.MethodGet, u, nil, &comments); err != nil {
		return nil, err
	}
	for _, c := range comments {
		if !c.Created.Before(since) {
			out = append(out, githost.Comment{Author: c.User.Login, Body: c.Body, At: c.Created})
		}
	}
	return out, nil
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

func (r *Repository) Status(ctx context.Context, sha plumbing.Hash, name string) (githost.Status, error) {
	for page := 1; ; page++ {
		u := r.path("commits", sha.String(), "status")
		u.RawQuery = url.Values{"page": {strconv.Itoa(page)}, "limit": {strconv.Itoa(perPage)}}.Encode()
		// The newest status of each name.
		var combined struct {
			Statuses []struct {
				Context     string    `json:"context"`
				State       string    `json:"status"`
				Description string    `json:"description"`
				Created     time.Time `json:"created_at"`
			} `json:"statuses"`
		}
		if err := r.call(ctx, "read the commit status", http.MethodGet, u, nil, &combined); err != nil {
			return githost.Status{}, err
		}
		for _, s := range combined.Statuses {
			if s.Context == name {
				return githost.Status{Context: name, State: githost.StatusState(s.State), Description: s.Description, At: s.Created}, nil
			}
		}
		if len(combined.Statuses) == 0 {
			return githost.Status{}, nil
		}
	}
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
