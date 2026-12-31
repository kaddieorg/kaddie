// Package gitlab is the githost.Repository of gitlab.com and of a GitLab on a
// host of its own. GitLab calls a pull request a merge request.
//
// Its credential is a personal, project or group access token with the scopes
// api and write_repository.
package gitlab

import (
	"bytes"
	"cmp"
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
	maxResponseBytes = 4 << 20
	// A comparison carries the diffs along with the commits, and they can't be
	// left out.
	maxCompareBytes = 32 << 20
	perPage         = 100

	// GitLab's name for githost.StatusFailure.
	statusFailed = "failed"

	// An older GitLab finds quick actions, such as /target_branch, inside a
	// code block that holds a shorter fence, and runs them as the token's
	// user. The pull request's text puts what the agent wrote in such blocks.
	minMajor, minMinor = 16, 7
)

type Repository struct {
	gitrepo.Remote
	apiRoot    *url.URL
	projectAPI *url.URL
}

var _ githost.Repository = (*Repository)(nil)

// New takes a remote whose URL's path is the project's full path: its groups and
// its name, with or without .git. A GitLab served below a path of its host is
// not supported.
func New(remote gitrepo.Remote) (*Repository, error) {
	path := strings.TrimSuffix(strings.Trim(remote.URL.Path, "/"), ".git")
	parts := strings.Split(path, "/")
	if len(parts) < 2 || slices.ContainsFunc(parts, func(p string) bool { return p == "" || p == "." || p == ".." }) {
		return nil, errors.New("the repository's URL has no valid group and project")
	}
	remote.API.Auth = gitrepo.APIBearer
	apiRoot := &url.URL{Scheme: remote.URL.Scheme, Host: remote.URL.Host, Path: "/api/v4"}
	// The project is one segment of the path, so its slashes are escaped.
	projectAPI := apiRoot.JoinPath("projects", url.PathEscape(path))
	return &Repository{Remote: remote, apiRoot: apiRoot, projectAPI: projectAPI}, nil
}

// Recognize fails with githost.ErrOtherHost unless the host has the API of a
// GitLab that is recent enough. GitLab tells its version only to a caller with
// a token.
func (r *Repository) Recognize(ctx context.Context) error {
	const doing = "read the git host's version"
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, r.apiRoot.JoinPath("version").String(), nil)
	if err != nil {
		return fmt.Errorf("%s: %w", doing, err)
	}
	req.Header.Set("Accept", "application/json")
	resp, err := r.Do(req)
	if err != nil {
		return fmt.Errorf("%s: %w", doing, err)
	}
	defer resp.Body.Close()
	switch {
	case resp.StatusCode == http.StatusUnauthorized, resp.StatusCode == http.StatusForbidden:
		return fmt.Errorf("%s: %w", doing, gitrepo.ErrUnauthorized)
	// A proxy in front of the host can answer 407 or 408.
	case resp.StatusCode >= http.StatusInternalServerError, resp.StatusCode == http.StatusTooManyRequests,
		resp.StatusCode == http.StatusProxyAuthRequired, resp.StatusCode == http.StatusRequestTimeout:
		return fmt.Errorf("%s: %w", doing, githost.StatusError(resp.StatusCode))
	case resp.StatusCode != http.StatusOK:
		return githost.ErrOtherHost
	}
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes))
	if err != nil {
		return fmt.Errorf("%s: %w", doing, err)
	}
	var answer struct {
		Version string `json:"version"`
	}
	var major, minor int
	if json.Unmarshal(body, &answer) != nil {
		return githost.ErrOtherHost
	}
	if n, _ := fmt.Sscanf(answer.Version, "%d.%d", &major, &minor); n != 2 {
		return githost.ErrOtherHost
	}
	if major < minMajor || major == minMajor && minor < minMinor {
		return fmt.Errorf("%w: its GitLab is older than %d.%d", githost.ErrOtherHost, minMajor, minMinor)
	}
	return nil
}

func (r *Repository) Distance(ctx context.Context, base, tip plumbing.Hash) (commits int, ancestor bool, err error) {
	var common struct {
		ID string `json:"id"`
	}
	u := r.path("repository", "merge_base")
	u.RawQuery = url.Values{"refs[]": {base.String(), tip.String()}}.Encode()
	err = r.call(ctx, "find the common ancestor", http.MethodGet, u, nil, &common)
	// A base that GitLab doesn't have, or one with no history in common.
	if answered(err, http.StatusBadRequest) || answered(err, http.StatusNotFound) {
		// Neither says that the tip and the project are there.
		return 0, false, r.call(ctx, "read the tip", http.MethodGet, r.path("repository", "commits", tip.String()), nil, nil)
	}
	if err != nil || common.ID != base.String() {
		return 0, false, err
	}
	const doing = "count the commits"
	var compared struct {
		Commits []struct{} `json:"commits"`
	}
	u = r.path("repository", "compare")
	u.RawQuery = url.Values{"from": {base.String()}, "to": {tip.String()}, "straight": {"true"}}.Encode()
	if err := r.decode(ctx, doing, http.MethodGet, u, nil, &compared, maxCompareBytes); err != nil {
		return 0, false, err
	}
	if compared.Commits == nil {
		return 0, false, errors.New(doing + ": the git host's answer has no commits")
	}
	return len(compared.Commits), true, nil
}

// refused is GitLab's githost.Refusal. Its hook also declines a push when it
// can't ask GitLab for the rules, and says "GitLab: Internal API ...".
func refused(status, said string) bool {
	return githost.HookDeclined(status, said) && !strings.Contains(said, "Internal API")
}

func (r *Repository) Push(ctx context.Context, branch string, commit *object.Commit, objects []plumbing.EncodedObject) (plumbing.Hash, error) {
	return githost.Push(ctx, r.Remote, branch, commit, objects, refused)
}

type user struct {
	Username string `json:"username"`
}

type mergeRequest struct {
	IID           int64     `json:"iid"`
	URL           string    `json:"web_url"`
	Author        user      `json:"author"`
	Title         string    `json:"title"`
	Description   string    `json:"description"`
	State         string    `json:"state"`
	SHA           string    `json:"sha"`
	SourceBranch  string    `json:"source_branch"`
	SourceProject int64     `json:"source_project_id"`
	TargetProject int64     `json:"target_project_id"`
	MergeCommit   string    `json:"merge_commit_sha"`
	SquashCommit  string    `json:"squash_commit_sha"`
	MergedAt      time.Time `json:"merged_at"`
	MergeUser     user      `json:"merge_user"`
	MergedBy      user      `json:"merged_by"`
	ClosedBy      user      `json:"closed_by"`
}

// The ID of a fork that is gone is null.
func (m mergeRequest) fromFork() bool { return m.SourceProject != m.TargetProject }

func (m mergeRequest) checked(doing string) (githost.PullRequest, error) {
	if u, err := url.Parse(m.URL); err != nil || (u.Scheme != "https" && u.Scheme != "http") || m.IID <= 0 {
		return githost.PullRequest{}, errors.New(doing + ": the git host's answer has no valid number and URL")
	}
	out := githost.PullRequest{
		Number: m.IID, URL: m.URL, Author: m.Author.Username, Title: m.Title, Body: m.Description,
		Head: plumbing.NewHash(m.SHA),
	}
	if !m.fromFork() {
		out.Branch = m.SourceBranch
	}
	switch m.State {
	case "merged":
		out.State, out.MergedAt = githost.PullRequestMerged, m.MergedAt
		// A fast-forward merge records neither commit: the head is what merged.
		out.MergeCommit = cmp.Or(m.MergeCommit, m.SquashCommit, m.SHA)
		out.MergedBy = cmp.Or(m.MergeUser.Username, m.MergedBy.Username)
	case "closed":
		out.State, out.ClosedBy = githost.PullRequestClosed, m.ClosedBy.Username
	// GitLab locks a merge request while it merges it.
	case "opened", "locked":
		out.State = githost.PullRequestOpen
	default:
		return githost.PullRequest{}, errors.New(doing + ": the git host's answer has no known state")
	}
	return out, nil
}

func (r *Repository) OpenPullRequest(ctx context.Context, pr githost.NewPullRequest) (githost.PullRequest, error) {
	const doing = "open the pull request"
	in := struct {
		Source      string `json:"source_branch"`
		Target      string `json:"target_branch"`
		Title       string `json:"title"`
		Description string `json:"description"`
		Labels      string `json:"labels"`
	}{pr.Branch, pr.Target, pr.Title, pr.Body, pr.Label}
	var out mergeRequest
	err := r.call(ctx, doing, http.MethodPost, r.path("merge_requests"), in, &out)
	if answered(err, http.StatusConflict) {
		return githost.PullRequest{}, githost.ErrPullRequestExists
	}
	if err != nil {
		return githost.PullRequest{}, err
	}
	return out.checked(doing)
}

func (r *Repository) PullRequest(ctx context.Context, number int64) (githost.PullRequest, error) {
	const doing = "read the pull request"
	in, err := r.mergeRequest(ctx, doing, number)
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
	if out.State == githost.PullRequestMerged {
		out.ApprovedBy, err = r.approvers(ctx, number)
	}
	return out, err
}

func (r *Repository) mergeRequest(ctx context.Context, doing string, number int64) (out mergeRequest, err error) {
	err = r.call(ctx, doing, http.MethodGet, r.mergeRequestPath(number), nil, &out)
	return out, err
}

// PullRequestFrom leaves out merge requests from forks, which GitLab also lists
// for a branch's name.
func (r *Repository) PullRequestFrom(ctx context.Context, branch, target string) (githost.PullRequest, error) {
	var number int64
	err := pages(ctx, r, "find the pull request", r.path("merge_requests"), url.Values{
		"source_branch": {branch}, "target_branch": {target},
		"state": {"all"}, "order_by": {"created_at"}, "sort": {"desc"},
	}, func(page []mergeRequest) bool {
		i := slices.IndexFunc(page, func(m mergeRequest) bool { return !m.fromFork() })
		if i >= 0 {
			number = page[i].IID
		}
		return i >= 0
	})
	if answered(err, http.StatusNotFound) || err == nil && number == 0 {
		return githost.PullRequest{}, githost.ErrNoPullRequest
	}
	if err != nil {
		return githost.PullRequest{}, err
	}
	return r.PullRequest(ctx, number)
}

func (r *Repository) approvers(ctx context.Context, number int64) (out []string, err error) {
	var approvals struct {
		ApprovedBy []struct {
			User user `json:"user"`
		} `json:"approved_by"`
	}
	if err := r.call(ctx, "list the approvals", http.MethodGet, r.mergeRequestPath(number, "approvals"), nil, &approvals); err != nil {
		return nil, err
	}
	for _, a := range approvals.ApprovedBy {
		out = append(out, a.User.Username)
	}
	return out, nil
}

func (r *Repository) SetPullRequestBody(ctx context.Context, pullRequest int64, body string) error {
	return r.call(ctx, "correct the pull request", http.MethodPut,
		r.mergeRequestPath(pullRequest), map[string]string{"description": body}, nil)
}

func (r *Repository) Comment(ctx context.Context, pullRequest int64, body string) error {
	return r.call(ctx, "comment on the pull request", http.MethodPost,
		r.mergeRequestPath(pullRequest, "notes"), map[string]string{"body": body}, nil)
}

// CommentsSince reads the newest notes first, up to one made before since:
// GitLab has no filter by time.
func (r *Repository) CommentsSince(ctx context.Context, pullRequest int64, since time.Time) (out []githost.Comment, err error) {
	type note struct {
		Author  user      `json:"author"`
		Body    string    `json:"body"`
		Created time.Time `json:"created_at"`
		// System marks what GitLab itself records, such as a new commit.
		System bool `json:"system"`
	}
	err = pages(ctx, r, "list the comments", r.mergeRequestPath(pullRequest, "notes"), url.Values{
		"activity_filter": {"only_comments"}, "order_by": {"created_at"}, "sort": {"desc"},
	}, func(page []note) bool {
		for _, n := range page {
			if n.Created.Before(since) {
				return true
			}
			if !n.System {
				out = append(out, githost.Comment{Author: n.Author.Username, Body: n.Body, At: n.Created})
			}
		}
		return false
	})
	if err != nil {
		return nil, err
	}
	slices.Reverse(out)
	return out, nil
}

// ClosePullRequest goes by the state of the merge request: GitLab can answer a
// request to close a merged one with success.
func (r *Repository) ClosePullRequest(ctx context.Context, pullRequest int64) error {
	const doing = "close the pull request"
	var after mergeRequest
	err := r.call(ctx, doing, http.MethodPut, r.mergeRequestPath(pullRequest),
		map[string]string{"state_event": "close"}, &after)
	if err != nil {
		var readErr error
		if after, readErr = r.mergeRequest(ctx, doing, pullRequest); readErr != nil {
			return err
		}
	}
	switch after.State {
	case "closed":
		return nil
	case "merged":
		return githost.ErrMerged
	}
	if err != nil {
		return err
	}
	return errors.New(doing + ": the git host left it open")
}

func (r *Repository) SetStatus(ctx context.Context, sha plumbing.Hash, status githost.Status) error {
	state := string(status.State)
	if status.State == githost.StatusFailure {
		state = statusFailed
	}
	return r.call(ctx, "set the commit status", http.MethodPost, r.path("statuses", sha.String()),
		map[string]string{"name": status.Context, "state": state, "description": status.Description}, nil)
}

// Status passes on a state that githost has no name for, such as pending, as
// GitLab words it: it is neither a success nor a failure.
func (r *Repository) Status(ctx context.Context, sha plumbing.Hash, name string) (githost.Status, error) {
	type status struct {
		State       string    `json:"status"`
		Description string    `json:"description"`
		Created     time.Time `json:"created_at"`
	}
	var newest status
	// GitLab lists one status of the name for each ref and pipeline.
	err := pages(ctx, r, "read the commit status", r.path("repository", "commits", sha.String(), "statuses"),
		url.Values{"name": {name}}, func(page []status) bool {
			for _, s := range page {
				if newest.State == "" || s.Created.After(newest.Created) {
					newest = s
				}
			}
			return false
		})
	if err != nil || newest.State == "" {
		return githost.Status{}, err
	}
	state := githost.StatusState(newest.State)
	if newest.State == statusFailed {
		state = githost.StatusFailure
	}
	return githost.Status{Context: name, State: state, Description: newest.Description, At: newest.Created}, nil
}

func pages[T any](ctx context.Context, r *Repository, doing string, u *url.URL, query url.Values, use func([]T) bool) error {
	q := maps.Clone(query)
	q.Set("per_page", strconv.Itoa(perPage))
	for number := 1; ; number++ {
		q.Set("page", strconv.Itoa(number))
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

func (r *Repository) path(segments ...string) *url.URL {
	escaped := make([]string, len(segments))
	for i, s := range segments {
		escaped[i] = url.PathEscape(s)
	}
	return r.projectAPI.JoinPath(escaped...)
}

func (r *Repository) mergeRequestPath(number int64, below ...string) *url.URL {
	return r.path(append([]string{"merge_requests", strconv.FormatInt(number, 10)}, below...)...)
}

func answered(err error, status int) bool {
	var e githost.StatusError
	return errors.As(err, &e) && int(e) == status
}

func (r *Repository) call(ctx context.Context, doing, method string, u *url.URL, in, out any) error {
	return r.decode(ctx, doing, method, u, in, out, maxResponseBytes)
}

func (r *Repository) decode(ctx context.Context, doing, method string, u *url.URL, in, out any, maxBytes int64) error {
	resp, err := r.send(ctx, doing, method, u, in)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(io.LimitReader(resp.Body, maxBytes)).Decode(out); err != nil {
		return fmt.Errorf("%s: read the git host's answer: %w", doing, err)
	}
	return nil
}

// GitLab answers a POST used here with 201 and the rest with 200; anything else,
// such as the page a redirect turned a write into, is an error.
func (r *Repository) send(ctx context.Context, doing, method string, u *url.URL, in any) (*http.Response, error) {
	want := http.StatusOK
	if method == http.MethodPost {
		want = http.StatusCreated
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
