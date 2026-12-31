package gitea_test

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
	"github.com/google/go-cmp/cmp"

	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/githost/gitea"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

const token = "test-token"

var ask = githost.NewPullRequest{Branch: "kaddie/0b5c", Target: "main", Title: "a title", Body: "a body", Label: "kaddie-generated"}

const totalCount = "X-Total-Count"

// serve answers requests, keyed by method and URI below the repository's API,
// and returns the repository and what was asked. An answer is a status and a
// body, or a status and the header X-Total-Count.
func serve(t *testing.T, answers map[string]string) (repo *gitea.Repository, asked *[]string) {
	t.Helper()
	asked = &[]string{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		key := r.Method + " " + strings.TrimPrefix(r.URL.RequestURI(), "/git/api/v1/repos/owner/app/")
		*asked = append(*asked, strings.TrimSpace(key+" "+string(body)))
		answer, ok := answers[key]
		if _, password, _ := r.BasicAuth(); !ok || password != token {
			t.Errorf("unexpected or unauthenticated request %s", key)
		}
		var status int
		_, _ = fmt.Sscan(answer, &status)
		content := answer[min(4, len(answer)):]
		if count, ok := strings.CutPrefix(content, totalCount+": "); ok {
			w.Header().Set(totalCount, count)
			content = "[]"
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, content)
	}))
	t.Cleanup(srv.Close)
	return newRepository(t, srv.URL+"/git/owner/app.git", srv.Client()), asked
}

func newRepository(t *testing.T, rawURL string, c *http.Client) *gitea.Repository {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "host"), []byte(token), 0o600); err != nil {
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
	repo, err := gitea.New(gitrepo.Remote{URL: u, HTTP: c, Credential: cred})
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

func TestOpenPullRequest_ReusesALabelOnALaterPage(t *testing.T) {
	repo, asked := serve(t, map[string]string{
		"GET labels?limit=50&page=1": `200 [{"id":1,"name":"bug"}]`,
		"GET labels?limit=50&page=2": `200 [{"id":7,"name":"kaddie-generated"}]`,
		"POST pulls":                 `201 {"number":3,"state":"open","html_url":"https://git.example.com/owner/app/pulls/3"}`,
	})
	got, err := repo.OpenPullRequest(context.Background(), ask)
	if err != nil || got.Number != 3 || got.URL != "https://git.example.com/owner/app/pulls/3" {
		t.Fatalf("OpenPullRequest = %+v, %v", got, err)
	}
	if last := (*asked)[len(*asked)-1]; !strings.Contains(last, `"labels":[7]`) {
		t.Errorf("sent %s", last)
	}
}

func TestOpenPullRequest_WhenOneIsOpenAlready(t *testing.T) {
	repo, _ := serve(t, map[string]string{
		"GET labels?limit=50&page=1": `200 [{"id":7,"name":"kaddie-generated"}]`,
		"POST pulls":                 `409 {"message":"pull request already exists"}`,
	})
	if got, err := repo.OpenPullRequest(context.Background(), ask); !errors.Is(err, githost.ErrPullRequestExists) {
		t.Errorf("OpenPullRequest = %+v, %v, want ErrPullRequestExists", got, err)
	}
}

// The answers are Gitea 1.27.3's, cut to what is read.
func TestPullRequest(t *testing.T) {
	const (
		sha   = "4377e0fc836d0686d1c687726fc9a20b84e19e47"
		pull  = `200 {"number":3,"html_url":"https://git.example.com/3","user":{"login":"kaddie"},"title":"a title","body":"a body","head":{"label":"kaddie/0b5c","ref":"refs/pull/3/head","sha":"` + sha + `"},`
		none  = "200 null"
		since = "&since=2026-12-29T18%3A18%3A01Z"
	)
	want := githost.PullRequest{Number: 3, URL: "https://git.example.com/3", Author: "kaddie", Title: "a title", Body: "a body", Branch: "kaddie/0b5c", Head: plumbing.NewHash(sha)}
	for _, tc := range []struct {
		name    string
		answers map[string]string
		want    func(*githost.PullRequest)
	}{
		{"open", map[string]string{
			"GET pulls/3": pull + `"state":"open","merged":false,"merge_commit_sha":null,"merged_by":null,"closed_at":null}`,
		}, func(p *githost.PullRequest) { p.State = githost.PullRequestOpen }},
		{"closed, reopened and closed", map[string]string{
			"GET pulls/3": pull + `"state":"closed","merged":false,"merge_commit_sha":null,"merged_by":null,"closed_at":"2026-12-29T18:18:01Z"}`,
			"GET issues/3/timeline?limit=50&page=1" + since: `200 [{"type":"close","user":{"login":"kaddie"}},{"type":"reopen","user":{"login":"erin"}},{"type":"close","user":{"login":"dave"}},{"type":"delete_branch","user":{"login":"erin"}}]`,
			"GET issues/3/timeline?limit=50&page=2" + since: none,
		}, func(p *githost.PullRequest) { p.State, p.ClosedBy = githost.PullRequestClosed, "dave" }},
		{"merged", map[string]string{
			"GET pulls/3": pull + `"state":"closed","merged":true,"merge_commit_sha":"478762dc","merged_at":"2026-12-29T18:17:59Z","merged_by":{"login":"dave"},"closed_at":"2026-12-29T18:18:01Z"}`,
			"GET pulls/3/reviews?limit=50&page=1": `200 [{"user":{"login":"erin"},"state":"APPROVED","official":false,"dismissed":false},` +
				`{"user":{"login":"dave"},"state":"APPROVED","official":false,"dismissed":true},{"user":{"login":"frank"},"state":"APPROVED","official":true,"dismissed":true},` +
				`{"user":{"login":"grace"},"state":"REQUEST_CHANGES","official":true,"dismissed":false},{"user":{"login":"dave"},"state":"APPROVED","official":true,"dismissed":false}]`,
			"GET pulls/3/reviews?limit=50&page=2": `200 [{"user":{"login":"heidi"},"state":"APPROVED","official":true,"dismissed":false}]`,
			"GET pulls/3/reviews?limit=50&page=3": none,
		}, func(p *githost.PullRequest) {
			p.State, p.MergeCommit, p.MergedBy, p.ApprovedBy = githost.PullRequestMerged, "478762dc", "dave", []string{"dave", "heidi"}
			p.MergedAt = time.Date(2026, 12, 29, 18, 17, 59, 0, time.UTC)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			tc.answers["GET pulls/main/kaddie%2F0b5c"] = tc.answers["GET pulls/3"]
			repo, _ := serve(t, tc.answers)
			want := want
			tc.want(&want)
			got, err := repo.PullRequest(context.Background(), 3)
			if diff := cmp.Diff(want, got); err != nil || diff != "" {
				t.Errorf("PullRequest: %v (-want +got):\n%s", err, diff)
			}
			got, err = repo.PullRequestFrom(context.Background(), "kaddie/0b5c", "main")
			if diff := cmp.Diff(want, got); err != nil || diff != "" {
				t.Errorf("PullRequestFrom: %v (-want +got):\n%s", err, diff)
			}
		})
	}
	repo, _ := serve(t, map[string]string{"GET pulls/3": `200 {"number":3,"html_url":"https://git.example.com/3","state":"open",` +
		`"head":{"label":"kaddie/0b5c","sha":"` + sha + `","repo_id":8},"base":{"label":"main","repo_id":7}}`})
	if got, err := repo.PullRequest(context.Background(), 3); err != nil || got.Branch != "" {
		t.Errorf("a pull request from a fork: %+v, %v, want no branch", got, err)
	}
	repo, _ = serve(t, map[string]string{"GET pulls/3": "404 {}", "GET pulls/4": "500 {}"})
	if _, err := repo.PullRequest(context.Background(), 3); !errors.Is(err, githost.ErrNoPullRequest) {
		t.Errorf("a missing pull request: %v, want ErrNoPullRequest", err)
	}
	if _, err := repo.PullRequest(context.Background(), 4); err == nil || errors.Is(err, githost.ErrNoPullRequest) {
		t.Errorf("HTTP 500: %v, want another error", err)
	}
}

func TestStatus_FindsTheNameAmongOthers(t *testing.T) {
	sha := plumbing.NewHash(strings.Repeat("a", 40))
	path := "GET commits/" + sha.String() + "/status?limit=50&page="
	repo, _ := serve(t, map[string]string{
		path + "1": `200 {"statuses":[{"context":"ci","status":"pending"}]}`,
		path + "2": `200 {"statuses":[{"context":"kaddie/static-checks","status":"failure","description":"d","created_at":"2026-12-29T18:18:06Z"}]}`,
		path + "3": `200 {"statuses":null}`,
	})
	want := githost.Status{Context: "kaddie/static-checks", State: githost.StatusFailure, Description: "d", At: time.Date(2026, 12, 29, 18, 18, 6, 0, time.UTC)}
	if got, err := repo.Status(context.Background(), sha, want.Context); err != nil || got != want {
		t.Errorf("Status = %+v, %v, want %+v", got, err, want)
	}
	if got, err := repo.Status(context.Background(), sha, "other"); err != nil || got != (githost.Status{}) {
		t.Errorf("Status of a missing name = %+v, %v", got, err)
	}
}

// Gitea also sends an older comment that was edited since.
func TestCommentsSince(t *testing.T) {
	repo, _ := serve(t, map[string]string{
		"GET issues/3/comments?since=2026-12-29T18%3A18%3A06Z": `200 [{"user":{"login":"kaddie"},"body":"old","created_at":"2026-12-29T18:18:05Z"},{"user":{"login":"dave"},"body":"new","created_at":"2026-12-29T18:18:06Z"}]`,
	})
	since := time.Date(2026, 12, 29, 18, 18, 6, 0, time.UTC)
	got, err := repo.CommentsSince(context.Background(), 3, since)
	if diff := cmp.Diff([]githost.Comment{{Author: "dave", Body: "new", At: since}}, got); err != nil || diff != "" {
		t.Errorf("CommentsSince: %v (-want +got):\n%s", err, diff)
	}
}

func TestOpenPullRequest_RefusesAnAnswerWithNoUsableURL(t *testing.T) {
	for _, answer := range []string{`{}`, `{"number":3,"html_url":"javascript:alert(1)"}`, `{"number":0,"html_url":"https://git.example.com/0"}`, `not JSON`} {
		repo, _ := serve(t, map[string]string{"GET labels?limit=50&page=1": `200 [{"id":7,"name":"kaddie-generated"}]`, "POST pulls": "201 " + answer})
		if got, err := repo.OpenPullRequest(context.Background(), ask); err == nil {
			t.Errorf("%s gave %+v", answer, got)
		}
	}
}

func TestWrites_MapTheHostsRefusals(t *testing.T) {
	for _, tc := range []struct {
		answer string
		want   error
	}{
		{"201 {}", nil},
		{"401 " + token, gitrepo.ErrUnauthorized},
		{"403 " + token, gitrepo.ErrUnauthorized},
		{"412 " + token, githost.ErrMerged},
	} {
		repo, _ := serve(t, map[string]string{"PATCH pulls/3": tc.answer})
		err := repo.ClosePullRequest(context.Background(), 3)
		if !errors.Is(err, tc.want) {
			t.Errorf("HTTP %.3s: err = %v, want %v", tc.answer, err, tc.want)
		}
	}
	// A 200 is no answer to a write: it is what a followed redirect gives.
	for _, status := range []string{"200", "404", "500"} {
		repo, _ := serve(t, map[string]string{"POST issues/3/comments": status + " " + token})
		if err := repo.Comment(context.Background(), 3, "hello"); err == nil || strings.Contains(err.Error(), token) {
			t.Errorf("HTTP %s: err = %v, want one without the host's text", status, err)
		}
	}
}

func TestDistance(t *testing.T) {
	base, tip := plumbing.NewHash(strings.Repeat("a", 40)), plumbing.NewHash(strings.Repeat("b", 40))
	count := func(sha, not plumbing.Hash) string {
		return fmt.Sprintf("GET commits?files=false&limit=1&not=%s&sha=%s&stat=false&verification=false", not, sha)
	}
	onlyInBase, onlyInTip, tipItself := count(base, tip), count(tip, base), count(tip, tip)
	const none = "200 X-Total-Count: 0"
	for _, tc := range []struct {
		name     string
		answers  map[string]string
		commits  int
		ancestor bool
		fails    bool
	}{
		{name: "the tip", answers: map[string]string{onlyInBase: none, onlyInTip: none}, ancestor: true},
		{name: "an ancestor", answers: map[string]string{onlyInBase: none, onlyInTip: "200 X-Total-Count: 501"}, commits: 501, ancestor: true},
		{name: "a commit beside the branch", answers: map[string]string{onlyInBase: "200 X-Total-Count: 1"}},
		{name: "a commit the host lacks", answers: map[string]string{onlyInBase: "404 {}", tipItself: none}},
		{name: "a repository the host lacks", answers: map[string]string{onlyInBase: "404 {}", tipItself: "404 {}"}, fails: true},
		{name: "a tip the host lacks", answers: map[string]string{onlyInBase: "500 {}"}, fails: true},
		{name: "no first count", answers: map[string]string{onlyInBase: "200 []"}, fails: true},
		{name: "no second count", answers: map[string]string{onlyInBase: none, onlyInTip: "200 []"}, fails: true},
		{name: "a count that is no number", answers: map[string]string{onlyInBase: "200 X-Total-Count: -1"}, fails: true},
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

func TestRecognize(t *testing.T) {
	const page = "<html>"
	for _, tc := range []struct {
		status int
		body   string
		// known: Gitea answers. other: another host does. Else it is unknown.
		known, other bool
	}{
		{status: 200, body: `{"version":"1.27.3"}`, known: true},
		{status: 403, body: `{"message":"Only signed in user is allowed to call APIs."}`, known: true},
		{status: 404, body: page, other: true},
		{status: 200, body: page, other: true},
		{status: 401, body: page},
		{status: 403, body: page},
		{status: 429, body: page},
		{status: 502, body: page},
	} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		err := newRepository(t, srv.URL+"/git/owner/app.git", srv.Client()).Recognize(context.Background())
		srv.Close()
		if (err == nil) != tc.known || errors.Is(err, githost.ErrOtherHost) != tc.other {
			t.Errorf("HTTP %d %s: err = %v", tc.status, tc.body, err)
		}
	}
}

func TestNew_RefusesAURLWithoutOwnerAndName(t *testing.T) {
	for _, path := range []string{"", "/", "/app.git", "/owner/.git", "/../app", "/owner//app"} {
		if _, err := gitea.New(gitrepo.Remote{URL: &url.URL{Scheme: "https", Host: "git.example.com", Path: path}}); err == nil {
			t.Errorf("New accepted the path %q", path)
		}
	}
}
