package gitlab_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/go-git/go-git/v5/plumbing"
	"github.com/go-git/go-git/v5/plumbing/object"
	"github.com/google/go-cmp/cmp"

	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/githost/gitlab"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	mockhost "github.com/kaddieorg/kaddie/test/mocks/githost"
)

const (
	token   = "test-token"
	project = "/api/v4/projects/group%2Fsub%2Fapp/"
	sha     = "4377e0fc836d0686d1c687726fc9a20b84e19e47"
)

var ask = githost.NewPullRequest{Branch: "kaddie/0b5c", Target: "main", Title: "a title", Body: "a body", Label: "kaddie-generated"}

func serve(t *testing.T, answers map[string]string) (repo *gitlab.Repository, asked *[]string) {
	t.Helper()
	asked = &[]string{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		key := r.Method + " " + strings.TrimPrefix(r.RequestURI, project)
		*asked = append(*asked, strings.TrimSpace(key+" "+string(body)))
		answer, ok := answers[key]
		if !ok || r.Header.Get("Authorization") != "Bearer "+token {
			t.Errorf("unexpected or unauthenticated request %s", key)
		}
		var status int
		_, _ = fmt.Sscan(answer, &status)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer[min(4, len(answer)):])
	}))
	t.Cleanup(srv.Close)
	return newRepository(t, srv.URL+"/group/sub/app.git", token, srv.Client()), asked
}

func newRepository(t *testing.T, rawURL, secret string, c *http.Client) *gitlab.Repository {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "host"), []byte(secret), 0o600); err != nil {
		t.Fatal(err)
	}
	cred, err := gitrepo.NewCredentials(dir, "kaddie-git-credentials").For("host")
	if err != nil {
		t.Fatal(err)
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		t.Fatal(err)
	}
	repo, err := gitlab.New(gitrepo.Remote{URL: u, HTTP: c, Credential: cred})
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func mr(fields string) string {
	// null doesn't replace a value given before it.
	if !strings.Contains(fields, `"source_project_id"`) {
		fields += `,"source_project_id":7`
	}
	return `200 {"iid":3,"web_url":"https://git.example.com/3","author":{"username":"kaddie"},"title":"a title","description":"a body",` +
		`"sha":"` + sha + `","source_branch":"kaddie/0b5c","target_project_id":7,` + fields + `}`
}

var open = githost.PullRequest{
	Number: 3, URL: "https://git.example.com/3", Author: "kaddie", Title: "a title", Body: "a body",
	Branch: "kaddie/0b5c", Head: plumbing.NewHash(sha), State: githost.PullRequestOpen,
}

func TestPullRequest(t *testing.T) {
	const approvals = "GET merge_requests/3/approvals"
	mergedAt := time.Date(2026, 12, 29, 18, 17, 59, 0, time.UTC)
	merged := func(commit, by string, approvedBy ...string) func(*githost.PullRequest) {
		return func(p *githost.PullRequest) {
			p.State, p.MergeCommit, p.MergedAt, p.MergedBy, p.ApprovedBy = githost.PullRequestMerged, commit, mergedAt, by, approvedBy
		}
	}
	const mergedFields = `"state":"merged","merged_at":"2026-12-29T18:17:59Z",`
	for _, tc := range []struct {
		name      string
		fields    string
		approvals string
		want      func(*githost.PullRequest)
	}{
		{name: "open", fields: `"state":"opened","merge_commit_sha":null,"merged_at":null,"merge_user":null,"closed_by":null`,
			want: func(*githost.PullRequest) {}},
		{name: "being merged", fields: `"state":"locked"`, want: func(*githost.PullRequest) {}},
		{name: "closed", fields: `"state":"closed","closed_by":{"username":"dave"}`,
			want: func(p *githost.PullRequest) { p.State, p.ClosedBy = githost.PullRequestClosed, "dave" }},
		{name: "merged with a merge commit", fields: mergedFields + `"merge_commit_sha":"aaaa","squash_commit_sha":"bbbb","merge_user":{"username":"dave"},"merged_by":{"username":"erin"}`,
			approvals: `200 {"approved_by":[{"user":{"username":"dave"}},{"user":{"username":"heidi"}}]}`,
			want:      merged("aaaa", "dave", "dave", "heidi")},
		{name: "squashed", fields: mergedFields + `"merge_commit_sha":null,"squash_commit_sha":"bbbb","merge_user":null,"merged_by":{"username":"erin"}`,
			approvals: `200 {"approved_by":[]}`, want: merged("bbbb", "erin")},
		{name: "fast-forwarded", fields: mergedFields + `"merge_commit_sha":null,"squash_commit_sha":null`,
			approvals: `200 {"approved_by":[]}`, want: merged(sha, "")},
		{name: "from a fork", fields: `"state":"opened","source_project_id":8`,
			want: func(p *githost.PullRequest) { p.Branch = "" }},
		{name: "from a fork that is gone", fields: `"state":"opened","source_project_id":null`,
			want: func(p *githost.PullRequest) { p.Branch = "" }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			answers := map[string]string{"GET merge_requests/3": mr(tc.fields)}
			if tc.approvals != "" {
				answers[approvals] = tc.approvals
			}
			repo, _ := serve(t, answers)
			want := open
			tc.want(&want)
			got, err := repo.PullRequest(context.Background(), 3)
			if diff := cmp.Diff(want, got); err != nil || diff != "" {
				t.Errorf("PullRequest: %v (-want +got):\n%s", err, diff)
			}
		})
	}
}

func TestPullRequest_Errors(t *testing.T) {
	repo, _ := serve(t, map[string]string{
		"GET merge_requests/3": `404 {"message":"404 Not found"}`,
		"GET merge_requests/4": "500 {}",
		"GET merge_requests/5": `200 {"iid":5,"web_url":"javascript:alert(1)","state":"opened"}`,
		"GET merge_requests/6": `200 {"iid":6,"web_url":"https://git.example.com/6","state":"other"}`,
	})
	if _, err := repo.PullRequest(context.Background(), 3); !errors.Is(err, githost.ErrNoPullRequest) {
		t.Errorf("a missing merge request: %v, want ErrNoPullRequest", err)
	}
	for _, n := range []int64{4, 5, 6} {
		if got, err := repo.PullRequest(context.Background(), n); err == nil || errors.Is(err, githost.ErrNoPullRequest) {
			t.Errorf("%d: %+v, %v, want another error", n, got, err)
		}
	}
}

func TestPullRequestFrom(t *testing.T) {
	const list = "GET merge_requests?order_by=created_at&page=%d&per_page=100&sort=desc&source_branch=kaddie%%2F0b5c&state=all&target_branch=main"
	const fork = `{"iid":9,"source_project_id":8,"target_project_id":7}`
	t.Run("passes over one from a fork", func(t *testing.T) {
		repo, _ := serve(t, map[string]string{
			fmt.Sprintf(list, 1):   "200 [" + fork + "]",
			fmt.Sprintf(list, 2):   `200 [{"iid":3,"source_project_id":7,"target_project_id":7}]`,
			"GET merge_requests/3": mr(`"state":"opened"`),
		})
		got, err := repo.PullRequestFrom(context.Background(), "kaddie/0b5c", "main")
		if diff := cmp.Diff(open, got); err != nil || diff != "" {
			t.Errorf("PullRequestFrom: %v (-want +got):\n%s", err, diff)
		}
	})
	for name, answers := range map[string]map[string]string{
		"none":                  {fmt.Sprintf(list, 1): "200 []"},
		"only a fork's":         {fmt.Sprintf(list, 1): "200 [" + fork + "]", fmt.Sprintf(list, 2): "200 []"},
		"a project not visible": {fmt.Sprintf(list, 1): "404 {}"},
	} {
		t.Run(name, func(t *testing.T) {
			repo, _ := serve(t, answers)
			if got, err := repo.PullRequestFrom(context.Background(), "kaddie/0b5c", "main"); !errors.Is(err, githost.ErrNoPullRequest) {
				t.Errorf("PullRequestFrom = %+v, %v, want ErrNoPullRequest", got, err)
			}
		})
	}
}

func TestOpenPullRequest(t *testing.T) {
	repo, asked := serve(t, map[string]string{"POST merge_requests": "201" + strings.TrimPrefix(mr(`"state":"opened"`), "200")})
	got, err := repo.OpenPullRequest(context.Background(), ask)
	if diff := cmp.Diff(open, got); err != nil || diff != "" {
		t.Errorf("OpenPullRequest: %v (-want +got):\n%s", err, diff)
	}
	want := []string{`POST merge_requests {"source_branch":"kaddie/0b5c","target_branch":"main","title":"a title","description":"a body","labels":"kaddie-generated"}`}
	if diff := cmp.Diff(want, *asked); diff != "" {
		t.Errorf("sent (-want +got):\n%s", diff)
	}

	repo, _ = serve(t, map[string]string{"POST merge_requests": `409 {"message":["Another open merge request already exists for this source branch: !3"]}`})
	if _, err := repo.OpenPullRequest(context.Background(), ask); !errors.Is(err, githost.ErrPullRequestExists) {
		t.Errorf("err = %v, want ErrPullRequestExists", err)
	}
}

func TestSetPullRequestBodyAndComment(t *testing.T) {
	repo, asked := serve(t, map[string]string{"PUT merge_requests/3": "200 {}", "POST merge_requests/3/notes": "201 {}"})
	if err := repo.SetPullRequestBody(context.Background(), 3, "new body"); err != nil {
		t.Error(err)
	}
	if err := repo.Comment(context.Background(), 3, "hello"); err != nil {
		t.Error(err)
	}
	want := []string{`PUT merge_requests/3 {"description":"new body"}`, `POST merge_requests/3/notes {"body":"hello"}`}
	if diff := cmp.Diff(want, *asked); diff != "" {
		t.Errorf("sent (-want +got):\n%s", diff)
	}
}

func TestCommentsSince(t *testing.T) {
	const page = "GET merge_requests/3/notes?activity_filter=only_comments&order_by=created_at&page=%d&per_page=100&sort=desc"
	note := func(who, body, second string, system bool) string {
		return fmt.Sprintf(`{"author":{"username":%q},"body":%q,"created_at":"2026-12-29T18:18:%sZ","system":%t}`, who, body, second, system)
	}
	repo, _ := serve(t, map[string]string{
		fmt.Sprintf(page, 1): "200 [" + note("erin", "third", "09", false) + "," + note("erin", "added a commit", "08", true) + "]",
		fmt.Sprintf(page, 2): "200 [" + note("dave", "second", "06", false) + "," + note("dave", "too old", "05", false) + "]",
	})
	since := time.Date(2026, 12, 29, 18, 18, 6, 0, time.UTC)
	got, err := repo.CommentsSince(context.Background(), 3, since)
	want := []githost.Comment{{Author: "dave", Body: "second", At: since}, {Author: "erin", Body: "third", At: since.Add(3 * time.Second)}}
	if diff := cmp.Diff(want, got); err != nil || diff != "" {
		t.Errorf("CommentsSince: %v (-want +got):\n%s", err, diff)
	}
}

func TestClosePullRequest(t *testing.T) {
	const put, get = "PUT merge_requests/3", "GET merge_requests/3"
	for name, tc := range map[string]struct {
		answers map[string]string
		want    error
		fails   bool
	}{
		"closed":                        {answers: map[string]string{put: `200 {"state":"closed"}`}},
		"merged, answered with success": {answers: map[string]string{put: `200 {"state":"merged"}`}, want: githost.ErrMerged, fails: true},
		"merged, refused":               {answers: map[string]string{put: "405 {}", get: `200 {"state":"merged"}`}, want: githost.ErrMerged, fails: true},
		"closed already, refused":       {answers: map[string]string{put: "422 {}", get: `200 {"state":"closed"}`}},
		"refused and still open":        {answers: map[string]string{put: "422 {}", get: `200 {"state":"opened"}`}, want: githost.StatusError(422), fails: true},
		"left open":                     {answers: map[string]string{put: `200 {"state":"locked"}`}, fails: true},
		"no permission":                 {answers: map[string]string{put: "403 {}", get: "403 {}"}, want: gitrepo.ErrUnauthorized, fails: true},
	} {
		t.Run(name, func(t *testing.T) {
			repo, asked := serve(t, tc.answers)
			err := repo.ClosePullRequest(context.Background(), 3)
			if (err != nil) != tc.fails || tc.want != nil && !errors.Is(err, tc.want) {
				t.Errorf("err = %v, want %v", err, tc.want)
			}
			if sent := (*asked)[0]; sent != put+` {"state_event":"close"}` {
				t.Errorf("sent %s", sent)
			}
		})
	}
}

func TestSetStatus(t *testing.T) {
	for state, sent := range map[githost.StatusState]string{githost.StatusFailure: "failed", githost.StatusSuccess: "success"} {
		repo, asked := serve(t, map[string]string{"POST statuses/" + sha: "201 {}"})
		status := githost.Status{Context: "kaddie/static-checks", State: state, Description: "d"}
		if err := repo.SetStatus(context.Background(), plumbing.NewHash(sha), status); err != nil {
			t.Fatal(err)
		}
		want := []string{`POST statuses/` + sha + ` {"description":"d","name":"kaddie/static-checks","state":"` + sent + `"}`}
		if diff := cmp.Diff(want, *asked); diff != "" {
			t.Errorf("sent (-want +got):\n%s", diff)
		}
	}
}

func TestStatus(t *testing.T) {
	const name = "kaddie/static-checks"
	page := func(n int) string {
		return fmt.Sprintf("GET repository/commits/%s/statuses?name=kaddie%%2Fstatic-checks&page=%d&per_page=100", sha, n)
	}
	status := func(state, second string) string {
		return `{"status":"` + state + `","description":"d","created_at":"2026-12-29T18:18:` + second + `Z"}`
	}
	at := time.Date(2026, 12, 29, 18, 18, 6, 0, time.UTC)
	for _, tc := range []struct {
		name    string
		answers map[string]string
		want    githost.Status
	}{
		{"the newest is on a later page", map[string]string{
			page(1): "200 [" + status("success", "05") + "]",
			page(2): "200 [" + status("failed", "06") + "," + status("success", "04") + "]",
			page(3): "200 []",
		}, githost.Status{Context: name, State: githost.StatusFailure, Description: "d", At: at}},
		{"neither success nor failure", map[string]string{page(1): "200 [" + status("running", "06") + "]", page(2): "200 []"},
			githost.Status{Context: name, State: "running", Description: "d", At: at}},
		{"none", map[string]string{page(1): "200 []"}, githost.Status{}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := serve(t, tc.answers)
			if got, err := repo.Status(context.Background(), plumbing.NewHash(sha), name); err != nil || got != tc.want {
				t.Errorf("Status = %+v, %v, want %+v", got, err, tc.want)
			}
		})
	}
}

func TestDistance(t *testing.T) {
	base, tip := plumbing.NewHash(strings.Repeat("a", 40)), plumbing.NewHash(strings.Repeat("b", 40))
	mergeBase := fmt.Sprintf("GET repository/merge_base?refs%%5B%%5D=%s&refs%%5B%%5D=%s", base, tip)
	compare := fmt.Sprintf("GET repository/compare?from=%s&straight=true&to=%s", base, tip)
	readTip := "GET repository/commits/" + tip.String()
	isBase := `200 {"id":"` + base.String() + `"}`
	for _, tc := range []struct {
		name     string
		answers  map[string]string
		commits  int
		ancestor bool
		fails    bool
	}{
		{name: "an ancestor", answers: map[string]string{mergeBase: isBase, compare: `200 {"commits":[{},{},{}],"diffs":[{}]}`}, commits: 3, ancestor: true},
		{name: "not an ancestor", answers: map[string]string{mergeBase: `200 {"id":"` + sha + `"}`}},
		{name: "a base the host lacks", answers: map[string]string{mergeBase: "400 {}", readTip: "200 {}"}},
		{name: "no common history", answers: map[string]string{mergeBase: "404 {}", readTip: "200 {}"}},
		{name: "a tip the host lacks", answers: map[string]string{mergeBase: "400 {}", readTip: "404 {}"}, fails: true},
		{name: "a failing host", answers: map[string]string{mergeBase: "500 {}"}, fails: true},
		{name: "no commits in the comparison", answers: map[string]string{mergeBase: isBase, compare: "200 {}"}, fails: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := serve(t, tc.answers)
			commits, ancestor, err := repo.Distance(context.Background(), base, tip)
			if commits != tc.commits || ancestor != tc.ancestor || (err != nil) != tc.fails {
				t.Errorf("Distance = %d, %v, %v, want %d, %v, error %v", commits, ancestor, err, tc.commits, tc.ancestor, tc.fails)
			}
		})
	}
}

func TestErrors(t *testing.T) {
	for _, tc := range []struct {
		status string
		want   error
	}{
		{"401", gitrepo.ErrUnauthorized},
		{"403", gitrepo.ErrUnauthorized},
		{"429", githost.StatusError(429)},
		// A 200 is no answer to a POST: it is what a followed redirect gives.
		{"200", githost.StatusError(200)},
	} {
		repo, _ := serve(t, map[string]string{"POST merge_requests/3/notes": tc.status + " " + token})
		err := repo.Comment(context.Background(), 3, "hello")
		if !errors.Is(err, tc.want) || strings.Contains(err.Error(), token) {
			t.Errorf("HTTP %s: err = %v, want %v without the host's text", tc.status, err, tc.want)
		}
	}
}

func TestRecognize(t *testing.T) {
	for _, tc := range []struct {
		status int
		body   string
		want   error
	}{
		{200, `{"version":"18.7.0"}`, nil},
		{200, `{"version":"16.7.0-ee"}`, nil},
		{200, `{"version":"16.6.9"}`, githost.ErrOtherHost},
		{200, `{"version":"1.26.0+gitea"}`, githost.ErrOtherHost},
		{200, "{}", githost.ErrOtherHost},
		{200, "<html>", githost.ErrOtherHost},
		{404, "<html>", githost.ErrOtherHost},
		{401, "{}", gitrepo.ErrUnauthorized},
		{403, "{}", gitrepo.ErrUnauthorized},
		{407, "<html>", githost.StatusError(407)},
		{429, "<html>", githost.StatusError(429)},
		{502, "<html>", githost.StatusError(502)},
	} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.RequestURI != "/api/v4/version" || r.Header.Get("Authorization") != "Bearer "+token {
				t.Errorf("unexpected or unauthenticated request %s", r.RequestURI)
			}
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		err := newRepository(t, srv.URL+"/group/app", token, srv.Client()).Recognize(context.Background())
		srv.Close()
		if !errors.Is(err, tc.want) {
			t.Errorf("HTTP %d %s: err = %v, want %v", tc.status, tc.body, err, tc.want)
		}
	}
}

func TestTipFetchAndPush(t *testing.T) {
	host := mockhost.New(t)
	served := host.Repo(t, "group/app.git")
	base := served.Commit("a.txt", "one")
	repo := newRepository(t, host.URL+"/group/app.git", mockhost.Token, host.Client())
	ctx := context.Background()

	if tip, err := repo.Tip(ctx, "main"); err != nil || tip != base {
		t.Fatalf("Tip = %s, %v, want %s", tip, err, base)
	}
	dir := filepath.Join(t.TempDir(), "tree")
	if err := repo.Fetch(ctx, base, dir, 1<<20); err != nil {
		t.Fatal(err)
	}
	tree, objects := mockhost.AddFile(t, dir, base, "new.txt", "new")
	who := object.Signature{Name: "kaddie", Email: "kaddie@example.com", When: time.Unix(1_800_000_000, 0).UTC()}
	commit := &object.Commit{Author: who, Committer: who, Message: "change\n", TreeHash: tree, ParentHashes: []plumbing.Hash{base}}
	head, err := repo.Push(ctx, "kaddie/0b5c", commit, objects)
	if got := served.Git("rev-parse", "kaddie/0b5c"); err != nil || got != head.String() {
		t.Errorf("Push = %s, %v, the branch is at %s", head, err, got)
	}
	served.Hook("pre-receive", "echo 'GitLab: You are not allowed to push' >&2; exit 1")
	if _, err := repo.Push(ctx, "kaddie/other", commit, objects); !errors.Is(err, githost.ErrPushRejected) {
		t.Errorf("err = %v, want ErrPushRejected", err)
	}
	served.Hook("pre-receive", "echo 'GitLab: Internal API unreachable' >&2; exit 1")
	if _, err := repo.Push(ctx, "kaddie/other", commit, objects); !errors.Is(err, githost.ErrBranchNotMade) {
		t.Errorf("when GitLab can't check its rules: err = %v, want ErrBranchNotMade", err)
	}
}

func TestRecognize_AnAnswerThatWasCutOffSaysNothing(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"version":`)
	}))
	t.Cleanup(srv.Close)
	err := newRepository(t, srv.URL+"/group/app", token, srv.Client()).Recognize(context.Background())
	if err == nil || errors.Is(err, githost.ErrOtherHost) {
		t.Errorf("Recognize: %v, want an error that doesn't say what the host is", err)
	}
}

func TestNew_RefusesAURLWithoutGroupAndProject(t *testing.T) {
	for _, path := range []string{"", "/", "/app", "/app.git", "/group/.git", "/../app", "/group//app"} {
		if _, err := gitlab.New(gitrepo.Remote{URL: &url.URL{Scheme: "https", Host: "git.example.com", Path: path}}); err == nil {
			t.Errorf("New accepted the path %q", path)
		}
	}
}
