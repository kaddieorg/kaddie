// Package github is the githost.Repository of github.com and GitHub Enterprise
// Server.
//
// Its credential is a token, or an installation token of a GitHub App, that may
// write the repository's contents, pull requests and commit statuses. GitHub
// counts labels and a pull request's comments as issues.
package github

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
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
	// maxResponseBytes holds a page of long comments, and a comparison, which
	// carries the patches of the changed files.
	maxResponseBytes = 16 << 20
	maxErrorBytes    = 64 << 10
	// GitHub takes a color without the leading #.
	labelColor = "5319e7"
	perPage    = 100
	// GitHub refuses a request without a User-Agent.
	userAgent = "kaddie-git-adapter"
)

type Repository struct {
	gitrepo.Remote
	api   *url.URL
	owner string
}

var _ githost.Repository = (*Repository)(nil)

// New takes a remote whose URL's path is /<owner>/<name> or
// /<owner>/<name>.git. The caller sets remote.API.Origin and remote.API.HTTP
// when the API is on another origin than the repository, as github.com's is.
func New(remote gitrepo.Remote) (*Repository, error) {
	parts := strings.Split(strings.Trim(remote.URL.Path, "/"), "/")
	if len(parts) != 2 {
		return nil, errors.New("the repository's URL is not of an owner and a name")
	}
	owner, name := parts[0], strings.TrimSuffix(parts[1], ".git")
	if slices.ContainsFunc([]string{owner, name}, func(p string) bool { return p == "" || p == "." || p == ".." }) {
		return nil, errors.New("the repository's URL has no valid owner and name")
	}
	remote.API.Auth = gitrepo.APIBearer
	return &Repository{Remote: remote, api: join(gitrepo.GitHubAPI(remote.URL), "repos", owner, name), owner: owner}, nil
}

func join(u *url.URL, segments ...string) *url.URL {
	escaped := make([]string, len(segments))
	for i, s := range segments {
		escaped[i] = url.PathEscape(s)
	}
	return u.JoinPath(escaped...)
}

func (r *Repository) Recognize(ctx context.Context) error {
	const doing = "read the git host's metadata"
	resp, err := r.send(ctx, doing, http.MethodGet, join(gitrepo.GitHubAPI(r.URL), "meta"), http.StatusOK, nil)
	var status githost.StatusError
	if errors.As(err, &status) && !errors.Is(err, errRateLimited) {
		switch {
		// A proxy in front of the host answers 407, and either side can answer 408.
		case status >= http.StatusInternalServerError, status == http.StatusProxyAuthRequired,
			status == http.StatusRequestTimeout:
			return err
		}
		return githost.ErrOtherHost
	}
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("%s: %w", doing, err)
	}
	var meta map[string]any
	if json.Unmarshal(body, &meta) != nil || meta == nil {
		return githost.ErrOtherHost
	}
	return nil
}

func (r *Repository) Distance(ctx context.Context, base, tip plumbing.Hash) (commits int, ancestor bool, err error) {
	const doing = "compare the commits"
	u := r.path("compare", base.String()+"..."+tip.String())
	u.RawQuery = url.Values{"per_page": {"1"}}.Encode()
	var compared struct {
		Status  string `json:"status"`
		AheadBy int    `json:"ahead_by"`
	}
	err = r.call(ctx, doing, http.MethodGet, u, http.StatusOK, nil, &compared)
	// GitHub says the same for a commit that it lacks, for two commits with no
	// common ancestor, and for a repository that it can't find.
	if answered(err, http.StatusNotFound) {
		return 0, false, r.call(ctx, "read the commit", http.MethodGet, r.path("commits", tip.String()), http.StatusOK, nil, nil)
	}
	if err != nil {
		return 0, false, err
	}
	switch compared.Status {
	case "identical":
		return 0, true, nil
	case "ahead":
		return compared.AheadBy, true, nil
	case "behind", "diverged":
		return 0, false, nil
	}
	return 0, false, errors.New(doing + ": the git host's answer has no known status")
}

// refused is GitHub's githost.Refusal: a branch protection rule declines in a
// hook, and a ruleset has words of its own.
func refused(status, _ string) bool {
	return strings.HasSuffix(status, "hook declined") || strings.Contains(status, "repository rule violations")
}

func (r *Repository) Push(ctx context.Context, branch string, commit *object.Commit, objects []plumbing.EncodedObject) (plumbing.Hash, error) {
	return githost.Push(ctx, r.Remote, branch, commit, objects, refused)
}

type user struct {
	Login string `json:"login"`
}

// side is the head or the base of a pull request. Repo is null for a deleted
// fork.
type side struct {
	Ref  string `json:"ref"`
	SHA  string `json:"sha"`
	Repo *struct {
		ID int64 `json:"id"`
	} `json:"repo"`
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
	Head        side      `json:"head"`
	Base        side      `json:"base"`
}

func (p pullRequest) fromFork() bool {
	return p.Head.Repo == nil || p.Base.Repo == nil || p.Head.Repo.ID != p.Base.Repo.ID
}

func (p pullRequest) checked(doing string) (githost.PullRequest, error) {
	if u, err := url.Parse(p.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || p.Number <= 0 {
		return githost.PullRequest{}, errors.New(doing + ": the git host's answer has no valid number and URL")
	}
	out := githost.PullRequest{
		Number: p.Number, URL: p.URL, Author: p.User.Login, Title: p.Title, Body: p.Body,
		Head: plumbing.NewHash(p.Head.SHA),
	}
	if !p.fromFork() {
		out.Branch = p.Head.Ref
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

// OpenPullRequest labels the pull request with a second request. When that one
// fails, the pull request is open without the label.
func (r *Repository) OpenPullRequest(ctx context.Context, pr githost.NewPullRequest) (githost.PullRequest, error) {
	const doing = "open the pull request"
	if err := r.ensureLabel(ctx, pr.Label); err != nil {
		return githost.PullRequest{}, err
	}
	in := map[string]string{"head": pr.Branch, "base": pr.Target, "title": pr.Title, "body": pr.Body}
	var made pullRequest
	err := r.call(ctx, doing, http.MethodPost, r.path("pulls"), http.StatusCreated, in, &made)
	// GitHub answers 422 for an open pull request and for other faults.
	if answered(err, http.StatusUnprocessableEntity) {
		open, findErr := r.find(ctx, url.Values{"head": {r.owner + ":" + pr.Branch}, "state": {"open"}})
		switch {
		case findErr != nil:
			return githost.PullRequest{}, findErr
		case open != 0:
			return githost.PullRequest{}, githost.ErrPullRequestExists
		}
	}
	if err != nil {
		return githost.PullRequest{}, err
	}
	out, err := made.checked(doing)
	if err != nil {
		return githost.PullRequest{}, err
	}
	err = r.call(ctx, "label the pull request", http.MethodPost, r.issue(out.Number, "labels"), http.StatusOK,
		map[string][]string{"labels": {pr.Label}}, nil)
	if err != nil {
		return githost.PullRequest{}, err
	}
	return out, nil
}

func (r *Repository) ensureLabel(ctx context.Context, name string) error {
	err := r.call(ctx, "read the label", http.MethodGet, r.path("labels", name), http.StatusOK, nil, nil)
	if !answered(err, http.StatusNotFound) {
		return err
	}
	err = r.call(ctx, "create the label", http.MethodPost, r.path("labels"), http.StatusCreated,
		map[string]string{"name": name, "color": labelColor}, nil)
	// Another attempt made it.
	if answered(err, http.StatusUnprocessableEntity) {
		return nil
	}
	return err
}

// GitHub's head filter names an owner, so it also matches the same branch of a
// fork that the owner has.
func (r *Repository) find(ctx context.Context, query url.Values) (number int64, err error) {
	err = pages(ctx, r, "list the pull requests", r.path("pulls"), query, func(page []pullRequest) bool {
		i := slices.IndexFunc(page, func(p pullRequest) bool { return !p.fromFork() })
		if i >= 0 {
			number = page[i].Number
		}
		return i >= 0
	})
	return number, err
}

func (r *Repository) PullRequest(ctx context.Context, number int64) (githost.PullRequest, error) {
	const doing = "read the pull request"
	var in pullRequest
	err := r.call(ctx, doing, http.MethodGet, r.pull(number), http.StatusOK, nil, &in)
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
		out.ClosedBy, err = r.closer(ctx, out.Number)
	}
	return out, err
}

func (r *Repository) PullRequestFrom(ctx context.Context, branch, target string) (githost.PullRequest, error) {
	found, err := r.find(ctx, url.Values{
		"head": {r.owner + ":" + branch}, "base": {target}, "state": {"all"}, "sort": {"created"}, "direction": {"desc"},
	})
	if answered(err, http.StatusNotFound) || err == nil && found == 0 {
		return githost.PullRequest{}, githost.ErrNoPullRequest
	}
	if err != nil {
		return githost.PullRequest{}, err
	}
	// The list leaves out whether and by whom it was merged.
	return r.PullRequest(ctx, found)
}

// approvers are the users with write access whose last review that takes a side
// is an approval. GitHub counts no others.
func (r *Repository) approvers(ctx context.Context, number int64) ([]string, error) {
	type review struct {
		User  user   `json:"user"`
		State string `json:"state"`
	}
	var approved []string
	err := pages(ctx, r, "list the reviews", r.path("pulls", strconv.FormatInt(number, 10), "reviews"), nil, func(page []review) bool {
		for _, v := range page {
			switch login := v.User.Login; v.State {
			case "APPROVED":
				if login != "" && !slices.Contains(approved, login) {
					approved = append(approved, login)
				}
			case "CHANGES_REQUESTED", "DISMISSED":
				approved = slices.DeleteFunc(approved, func(a string) bool { return a == login })
			}
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, login := range approved {
		var in struct {
			Permission string `json:"permission"`
		}
		err := r.call(ctx, "read the reviewer's permission", http.MethodGet, r.path("collaborators", login, "permission"), http.StatusOK, nil, &in)
		// An account that is gone has no access.
		if err != nil && !answered(err, http.StatusNotFound) {
			return nil, err
		}
		if in.Permission == "admin" || in.Permission == "write" {
			out = append(out, login)
		}
	}
	return out, nil
}

// closer is who closed the pull request last, which only its issue says.
func (r *Repository) closer(ctx context.Context, number int64) (string, error) {
	var in struct {
		ClosedBy user `json:"closed_by"`
	}
	err := r.call(ctx, "read who closed the pull request", http.MethodGet, r.path("issues", strconv.FormatInt(number, 10)), http.StatusOK, nil, &in)
	return in.ClosedBy.Login, err
}

func (r *Repository) SetPullRequestBody(ctx context.Context, pullRequest int64, body string) error {
	return r.call(ctx, "correct the pull request", http.MethodPatch, r.pull(pullRequest), http.StatusOK,
		map[string]string{"body": body}, nil)
}

func (r *Repository) Comment(ctx context.Context, pullRequest int64, body string) error {
	return r.call(ctx, "comment on the pull request", http.MethodPost, r.issue(pullRequest, "comments"), http.StatusCreated,
		map[string]string{"body": body}, nil)
}

func (r *Repository) CommentsSince(ctx context.Context, pullRequest int64, since time.Time) (out []githost.Comment, err error) {
	type comment struct {
		User    user      `json:"user"`
		Body    string    `json:"body"`
		Created time.Time `json:"created_at"`
	}
	// GitHub's since is about the last change, so an older comment can come too.
	err = pages(ctx, r, "list the comments", r.issue(pullRequest, "comments"), url.Values{"since": {since.UTC().Format(time.RFC3339)}}, func(page []comment) bool {
		for _, c := range page {
			if !c.Created.Before(since) {
				out = append(out, githost.Comment{Author: c.User.Login, Body: c.Body, At: c.Created})
			}
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	return out, nil
}

func (r *Repository) ClosePullRequest(ctx context.Context, pullRequest int64) error {
	const doing = "close the pull request"
	var out struct {
		State  string `json:"state"`
		Merged bool   `json:"merged"`
	}
	err := r.call(ctx, doing, http.MethodPatch, r.pull(pullRequest), http.StatusOK, map[string]string{"state": "closed"}, &out)
	if answered(err, http.StatusUnprocessableEntity) {
		if readErr := r.call(ctx, doing, http.MethodGet, r.pull(pullRequest), http.StatusOK, nil, &out); readErr != nil {
			return readErr
		}
		if !out.Merged && out.State == "closed" {
			return nil
		}
	}
	if out.Merged {
		return githost.ErrMerged
	}
	return err
}

func (r *Repository) SetStatus(ctx context.Context, sha plumbing.Hash, status githost.Status) error {
	return r.call(ctx, "set the commit status", http.MethodPost, r.path("statuses", sha.String()), http.StatusCreated,
		map[string]string{"context": status.Context, "state": string(status.State), "description": status.Description}, nil)
}

func (r *Repository) Status(ctx context.Context, sha plumbing.Hash, name string) (out githost.Status, err error) {
	type status struct {
		Context     string    `json:"context"`
		State       string    `json:"state"`
		Description string    `json:"description"`
		Created     time.Time `json:"created_at"`
	}
	// Newest first. GitHub doesn't tell contexts apart by case.
	err = pages(ctx, r, "read the commit status", r.path("commits", sha.String(), "statuses"), nil, func(page []status) bool {
		i := slices.IndexFunc(page, func(s status) bool { return strings.EqualFold(s.Context, name) })
		if i >= 0 {
			s := page[i]
			out = githost.Status{Context: name, State: githost.StatusState(s.State), Description: s.Description, At: s.Created}
		}
		return i >= 0
	})
	return out, err
}

func (r *Repository) path(segments ...string) *url.URL { return join(r.api, segments...) }

func (r *Repository) pull(number int64) *url.URL {
	return r.path("pulls", strconv.FormatInt(number, 10))
}

func (r *Repository) issue(number int64, part string) *url.URL {
	return r.path("issues", strconv.FormatInt(number, 10), part)
}

func pages[T any](ctx context.Context, r *Repository, doing string, u *url.URL, query url.Values, use func([]T) bool) error {
	for number := 1; ; number++ {
		q := url.Values{"page": {strconv.Itoa(number)}, "per_page": {strconv.Itoa(perPage)}}
		maps.Copy(q, query)
		u.RawQuery = q.Encode()
		var page []T
		if err := r.call(ctx, doing, http.MethodGet, u, http.StatusOK, nil, &page); err != nil {
			return err
		}
		if len(page) == 0 || use(page) {
			return nil
		}
	}
}

func answered(err error, status int) bool {
	var e githost.StatusError
	return errors.As(err, &e) && int(e) == status
}

func (r *Repository) call(ctx context.Context, doing, method string, u *url.URL, want int, in, out any) error {
	resp, err := r.send(ctx, doing, method, u, want, in)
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

// Any answer but want is an error, such as the page that a redirect turned a
// write into.
func (r *Repository) send(ctx context.Context, doing, method string, u *url.URL, want int, in any) (*http.Response, error) {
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
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("User-Agent", userAgent)
	resp, err := r.Do(req)
	if err != nil {
		return nil, fmt.Errorf("%s: %w", doing, err)
	}
	if resp.StatusCode == want {
		return resp, nil
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden && !rateLimited(resp):
		return nil, fmt.Errorf("%s: %w", doing, gitrepo.ErrUnauthorized)
	case resp.StatusCode == http.StatusForbidden, resp.StatusCode == http.StatusTooManyRequests:
		return nil, fmt.Errorf("%s: %w: %w", doing, errRateLimited, githost.StatusError(resp.StatusCode))
	}
	return nil, fmt.Errorf("%s: %w", doing, githost.StatusError(resp.StatusCode))
}

var errRateLimited = errors.New("the git host's rate limit is reached")

// rateLimited says whether a 403 is a rate limit, which says nothing about the
// token. A secondary limit can come with neither header, only its message.
func rateLimited(resp *http.Response) bool {
	if resp.Header.Get("X-RateLimit-Remaining") == "0" || resp.Header.Get("Retry-After") != "" {
		return true
	}
	said, _ := io.ReadAll(io.LimitReader(resp.Body, maxErrorBytes))
	return bytes.Contains(bytes.ToLower(said), []byte("rate limit"))
}
