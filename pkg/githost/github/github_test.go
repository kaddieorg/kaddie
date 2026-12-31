package github_test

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
	"github.com/kaddieorg/kaddie/pkg/githost/github"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
	mockhost "github.com/kaddieorg/kaddie/test/mocks/githost"
)

const token = "test-token"

var ask = githost.NewPullRequest{Branch: "kaddie/0b5c", Target: "main", Title: "a title", Body: "a body", Label: "kaddie-generated"}

func serve(t *testing.T, answers map[string]string) (repo *github.Repository, asked *[]string) {
	t.Helper()
	asked = &[]string{}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(r.Body)
		uri := strings.TrimPrefix(r.URL.RequestURI(), "/api/v3/")
		key := r.Method + " " + strings.TrimPrefix(uri, "repos/owner/app/")
		*asked = append(*asked, strings.TrimSpace(key+" "+string(body)))
		answer, ok := answers[key]
		if !ok || r.Header.Get("Authorization") != "Bearer "+token || r.Header.Get("User-Agent") != "kaddie-git-adapter" {
			t.Errorf("unexpected request %s, or its headers: %v", key, r.Header)
		}
		var status int
		_, _ = fmt.Sscan(answer, &status)
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer[min(4, len(answer)):])
	}))
	t.Cleanup(srv.Close)
	return newRepository(t, gitrepo.Remote{HTTP: srv.Client()}, srv.URL+"/owner/app.git"), asked
}

func newRepository(t *testing.T, remote gitrepo.Remote, rawURL string) *github.Repository {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "host"), []byte(token), 0o600); err != nil {
		t.Fatal(err)
	}
	var err error
	if remote.Credential, err = gitrepo.NewCredentials(dir, "kaddie-git-credentials").For("host"); err != nil {
		t.Fatal(err)
	}
	if remote.URL, err = url.Parse(rawURL); err != nil {
		t.Fatal(err)
	}
	repo, err := github.New(remote)
	if err != nil {
		t.Fatal(err)
	}
	return repo
}

type roundTrip func(*http.Request) (*http.Response, error)

func (f roundTrip) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestNew_UsesTheAPIOfGitHubCom(t *testing.T) {
	var sent string
	api := &http.Client{Transport: roundTrip(func(r *http.Request) (*http.Response, error) {
		sent = r.URL.String() + " " + r.Header.Get("Authorization")
		return &http.Response{StatusCode: http.StatusOK, Body: io.NopCloser(strings.NewReader("{}"))}, nil
	})}
	remote := gitrepo.Remote{HTTP: api, API: gitrepo.API{Origin: &url.URL{Scheme: "https", Host: "api.github.com"}, HTTP: api}}
	err := newRepository(t, remote, "https://github.com/owner/app").Recognize(context.Background())
	if want := "https://api.github.com/meta Bearer " + token; err != nil || sent != want {
		t.Errorf("Recognize sent %q, %v, want %q", sent, err, want)
	}
}

func TestNew_RefusesAURLThatIsNotOwnerAndName(t *testing.T) {
	for _, path := range []string{"", "/", "/app.git", "/group/owner/app", "/owner/.git", "/../app", "/owner//app"} {
		if _, err := github.New(gitrepo.Remote{URL: &url.URL{Scheme: "https", Host: "github.com", Path: path}}); err == nil {
			t.Errorf("New accepted the path %q", path)
		}
	}
}

func TestRecognize(t *testing.T) {
	for _, tc := range []struct {
		answer  string
		want    error
		unknown bool
	}{
		{answer: `200 {"verifiable_password_authentication":false}`},
		{answer: "404 {}", want: githost.ErrOtherHost},
		{answer: "200 <html>", want: githost.ErrOtherHost},
		{answer: "200 null", want: githost.ErrOtherHost},
		{answer: "401 {}", want: gitrepo.ErrUnauthorized, unknown: true},
		{answer: "403 {}", want: gitrepo.ErrUnauthorized, unknown: true},
		{answer: `403 {"message":"API rate limit exceeded"}`, unknown: true},
		{answer: "408 {}", unknown: true},
		{answer: "429 {}", unknown: true},
		{answer: "502 <html>", unknown: true},
	} {
		repo, _ := serve(t, map[string]string{"GET meta": tc.answer})
		err := repo.Recognize(context.Background())
		switch {
		case tc.want != nil:
			if !errors.Is(err, tc.want) {
				t.Errorf("%s: %v, want %v", tc.answer, err, tc.want)
			}
		case tc.unknown:
			if err == nil || errors.Is(err, githost.ErrOtherHost) || errors.Is(err, gitrepo.ErrUnauthorized) {
				t.Errorf("%s: %v, want an error of its own", tc.answer, err)
			}
		case err != nil:
			t.Errorf("%s: %v", tc.answer, err)
		}
	}
}

func TestRecognize_AnAnswerThatWasCutOffSaysNothing(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"hooks":`)
	}))
	t.Cleanup(srv.Close)
	err := newRepository(t, gitrepo.Remote{HTTP: srv.Client()}, srv.URL+"/owner/app.git").Recognize(context.Background())
	if err == nil || errors.Is(err, githost.ErrOtherHost) {
		t.Errorf("Recognize: %v, want an error that doesn't say what the host is", err)
	}
}

func TestErrors_ARateLimitIsNotARefusedToken(t *testing.T) {
	for _, tc := range []struct {
		name         string
		status       int
		header, body string
		refused      bool
	}{
		{name: "a bad token", status: 401, refused: true},
		{name: "no access", status: 403, body: `{"message":"Resource not accessible by integration"}`, refused: true},
		{name: "the primary limit", status: 403, header: "X-RateLimit-Remaining: 0"},
		{name: "a wait", status: 403, header: "Retry-After: 60"},
		{name: "a secondary limit without headers", status: 403, body: `{"message":"You have exceeded a secondary rate limit."}`},
		{name: "too many requests", status: 429, header: "Retry-After: 60"},
	} {
		srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if name, value, ok := strings.Cut(tc.header, ": "); ok {
				w.Header().Set(name, value)
			}
			w.WriteHeader(tc.status)
			_, _ = io.WriteString(w, tc.body)
		}))
		err := newRepository(t, gitrepo.Remote{HTTP: srv.Client()}, srv.URL+"/owner/app").Comment(context.Background(), 3, "hello")
		srv.Close()
		var status githost.StatusError
		if errors.Is(err, gitrepo.ErrUnauthorized) != tc.refused || errors.As(err, &status) == tc.refused {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestDistance(t *testing.T) {
	base, tip := plumbing.NewHash(strings.Repeat("a", 40)), plumbing.NewHash(strings.Repeat("b", 40))
	compare := "GET compare/" + base.String() + "..." + tip.String() + "?per_page=1"
	commit := "GET commits/" + tip.String()
	for _, tc := range []struct {
		name     string
		answers  map[string]string
		commits  int
		ancestor bool
		fails    bool
	}{
		{name: "the tip", answers: map[string]string{compare: `200 {"status":"identical","ahead_by":0}`}, ancestor: true},
		{name: "an ancestor", answers: map[string]string{compare: `200 {"status":"ahead","ahead_by":501}`}, commits: 501, ancestor: true},
		{name: "a descendant", answers: map[string]string{compare: `200 {"status":"behind","ahead_by":0}`}},
		{name: "beside the branch", answers: map[string]string{compare: `200 {"status":"diverged","ahead_by":2}`}},
		{name: "a base the host lacks", answers: map[string]string{compare: "404 {}", commit: "200 {}"}},
		{name: "a tip the host lacks", answers: map[string]string{compare: "404 {}", commit: "422 {}"}, fails: true},
		{name: "a repository the host lacks", answers: map[string]string{compare: "404 {}", commit: "404 {}"}, fails: true},
		{name: "no status", answers: map[string]string{compare: "200 {}"}, fails: true},
		{name: "a failure", answers: map[string]string{compare: "500 {}"}, fails: true},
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

const (
	getLabel    = "GET labels/kaddie-generated"
	openPulls   = "GET pulls?head=owner%3Akaddie%2F0b5c&page=1&per_page=100&state=open"
	pullsFrom   = "GET pulls?base=main&direction=desc&head=owner%3Akaddie%2F0b5c&page=1&per_page=100&sort=created&state=all"
	listed      = `{"number":%d,"head":{"repo":{"id":%d}},"base":{"repo":{"id":7}}}`
	createdPull = `201 {"number":3,"state":"open","html_url":"https://git.example.com/3"}`
)

func TestOpenPullRequest(t *testing.T) {
	const (
		post     = `POST pulls {"base":"main","body":"a body","head":"kaddie/0b5c","title":"a title"}`
		addLabel = `POST issues/3/labels {"labels":["kaddie-generated"]}`
		makeIt   = `POST labels {"color":"5319e7","name":"kaddie-generated"}`
	)
	for _, tc := range []struct {
		name, get, create string
		want              []string
	}{
		{"the label is missing", "404 {}", "201 {}", []string{getLabel, makeIt, post, addLabel}},
		{"another attempt made the label", "404 {}", "422 {}", []string{getLabel, makeIt, post, addLabel}},
		{"the label exists", "200 {}", "", []string{getLabel, post, addLabel}},
	} {
		repo, asked := serve(t, map[string]string{
			getLabel: tc.get, "POST labels": tc.create, "POST pulls": createdPull, "POST issues/3/labels": "200 []",
		})
		got, err := repo.OpenPullRequest(context.Background(), ask)
		if err != nil || got.Number != 3 || got.URL != "https://git.example.com/3" || got.State != githost.PullRequestOpen {
			t.Errorf("%s: OpenPullRequest = %+v, %v", tc.name, got, err)
		}
		if diff := cmp.Diff(tc.want, *asked); diff != "" {
			t.Errorf("%s: sent (-want +got):\n%s", tc.name, diff)
		}
	}
}

func TestOpenPullRequest_Refused(t *testing.T) {
	for _, tc := range []struct {
		name, list string
		exists     bool
	}{
		{"one is open already", "200 [" + fmt.Sprintf(listed, 2, 7) + "]", true},
		{"only a fork's is open", "200 [" + fmt.Sprintf(listed, 2, 8) + "]", false},
		{"for another fault", `200 []`, false},
	} {
		repo, _ := serve(t, map[string]string{
			getLabel: "200 {}", "POST pulls": "422 {}", openPulls: tc.list, strings.Replace(openPulls, "page=1", "page=2", 1): "200 []",
		})
		_, err := repo.OpenPullRequest(context.Background(), ask)
		var status githost.StatusError
		if errors.Is(err, githost.ErrPullRequestExists) != tc.exists || !tc.exists && (!errors.As(err, &status) || status != 422) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestPullRequest(t *testing.T) {
	const (
		sha  = "4377e0fc836d0686d1c687726fc9a20b84e19e47"
		pull = `200 {"number":3,"html_url":"https://git.example.com/3","user":{"login":"kaddie"},"title":"a title","body":"a body",` +
			`"head":{"ref":"kaddie/0b5c","sha":"` + sha + `","repo":{"id":7}},"base":{"repo":{"id":7}},`
		reviews = "GET pulls/3/reviews?page="
	)
	want := githost.PullRequest{Number: 3, URL: "https://git.example.com/3", Author: "kaddie", Title: "a title", Body: "a body", Branch: "kaddie/0b5c", Head: plumbing.NewHash(sha)}
	review := func(login, state string) string { return `{"user":{"login":"` + login + `"},"state":"` + state + `"}` }
	for _, tc := range []struct {
		name    string
		answers map[string]string
		want    func(*githost.PullRequest)
	}{
		{"open", map[string]string{
			"GET pulls/3": pull + `"state":"open","merged":false,"merged_by":null,"merged_at":null}`,
		}, func(p *githost.PullRequest) { p.State = githost.PullRequestOpen }},
		{"closed by someone", map[string]string{
			"GET pulls/3":  pull + `"state":"closed","merged":false}`,
			"GET issues/3": `200 {"closed_by":{"login":"dave"}}`,
		}, func(p *githost.PullRequest) { p.State, p.ClosedBy = githost.PullRequestClosed, "dave" }},
		{"merged", map[string]string{
			"GET pulls/3": pull + `"state":"closed","merged":true,"merge_commit_sha":"478762dc","merged_at":"2026-12-29T18:17:59Z","merged_by":{"login":"dave"}}`,
			reviews + "1&per_page=100": "200 [" + strings.Join([]string{
				review("dave", "CHANGES_REQUESTED"), review("erin", "APPROVED"), review("frank", "APPROVED"),
				review("grace", "APPROVED"), review("reader", "APPROVED"),
			}, ",") + "]",
			reviews + "2&per_page=100": "200 [" + strings.Join([]string{
				review("dave", "APPROVED"), review("erin", "COMMENTED"), review("frank", "CHANGES_REQUESTED"),
				review("grace", "DISMISSED"), review("gone", "APPROVED"), review("erin", "PENDING"),
			}, ",") + "]",
			reviews + "3&per_page=100":            "200 []",
			"GET collaborators/erin/permission":   `200 {"permission":"write"}`,
			"GET collaborators/reader/permission": `200 {"permission":"read"}`,
			"GET collaborators/dave/permission":   `200 {"permission":"admin"}`,
			"GET collaborators/gone/permission":   "404 {}",
		}, func(p *githost.PullRequest) {
			p.State, p.MergeCommit, p.MergedBy, p.ApprovedBy = githost.PullRequestMerged, "478762dc", "dave", []string{"erin", "dave"}
			p.MergedAt = time.Date(2026, 12, 29, 18, 17, 59, 0, time.UTC)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			// A fork that the owner has can hold a branch of the same name.
			tc.answers[pullsFrom] = "200 [" + fmt.Sprintf(listed, 9, 8) + "," + fmt.Sprintf(listed, 3, 7) + "]"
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
}

func TestPullRequest_FromAForkHasNoBranch(t *testing.T) {
	for _, head := range []string{`{"ref":"main","repo":{"id":8}}`, `{"ref":"main","repo":null}`} {
		repo, _ := serve(t, map[string]string{"GET pulls/3": `200 {"number":3,"html_url":"https://git.example.com/3","state":"open",` +
			`"head":` + head + `,"base":{"repo":{"id":7}}}`})
		if got, err := repo.PullRequest(context.Background(), 3); err != nil || got.Branch != "" {
			t.Errorf("%s: %+v, %v, want no branch", head, got, err)
		}
	}
}

func TestPullRequest_Missing(t *testing.T) {
	repo, _ := serve(t, map[string]string{
		"GET pulls/3": "404 {}",
		pullsFrom:     "200 []",
	})
	if _, err := repo.PullRequest(context.Background(), 3); !errors.Is(err, githost.ErrNoPullRequest) {
		t.Errorf("PullRequest: %v, want ErrNoPullRequest", err)
	}
	if _, err := repo.PullRequestFrom(context.Background(), "kaddie/0b5c", "main"); !errors.Is(err, githost.ErrNoPullRequest) {
		t.Errorf("PullRequestFrom: %v, want ErrNoPullRequest", err)
	}
}

func TestSetPullRequestBodyAndComment(t *testing.T) {
	repo, asked := serve(t, map[string]string{"PATCH pulls/3": "200 {}", "POST issues/3/comments": "201 {}"})
	if err := repo.SetPullRequestBody(context.Background(), 3, "new text"); err != nil {
		t.Error(err)
	}
	if err := repo.Comment(context.Background(), 3, "hello"); err != nil {
		t.Error(err)
	}
	want := []string{`PATCH pulls/3 {"body":"new text"}`, `POST issues/3/comments {"body":"hello"}`}
	if diff := cmp.Diff(want, *asked); diff != "" {
		t.Errorf("sent (-want +got):\n%s", diff)
	}
}

// GitHub also sends an older comment that was edited since.
func TestCommentsSince(t *testing.T) {
	const page = "GET issues/3/comments?page=%d&per_page=100&since=2026-12-29T18%%3A18%%3A06Z"
	repo, _ := serve(t, map[string]string{
		fmt.Sprintf(page, 1): `200 [{"user":{"login":"kaddie"},"body":"old","created_at":"2026-12-29T18:18:05Z"}]`,
		fmt.Sprintf(page, 2): `200 [{"user":{"login":"dave"},"body":"new","created_at":"2026-12-29T18:18:06Z"}]`,
		fmt.Sprintf(page, 3): `200 []`,
	})
	since := time.Date(2026, 12, 29, 18, 18, 6, 0, time.UTC)
	got, err := repo.CommentsSince(context.Background(), 3, since)
	if diff := cmp.Diff([]githost.Comment{{Author: "dave", Body: "new", At: since}}, got); err != nil || diff != "" {
		t.Errorf("CommentsSince: %v (-want +got):\n%s", err, diff)
	}
}

func TestClosePullRequest(t *testing.T) {
	for _, tc := range []struct {
		name, patch, get string
		want             error
		fails            bool
	}{
		{name: "closed", patch: `200 {"state":"closed","merged":false}`},
		{name: "merged", patch: `200 {"state":"closed","merged":true}`, want: githost.ErrMerged, fails: true},
		{name: "merged and refused", patch: "422 {}", get: `200 {"state":"closed","merged":true}`, want: githost.ErrMerged, fails: true},
		{name: "closed already and refused", patch: "422 {}", get: `200 {"state":"closed","merged":false}`},
		{name: "open and refused", patch: "422 {}", get: `200 {"state":"open","merged":false}`, fails: true},
	} {
		repo, _ := serve(t, map[string]string{"PATCH pulls/3": tc.patch, "GET pulls/3": tc.get})
		err := repo.ClosePullRequest(context.Background(), 3)
		if (err != nil) != tc.fails || tc.want != nil && !errors.Is(err, tc.want) {
			t.Errorf("%s: %v", tc.name, err)
		}
	}
}

func TestSetStatus(t *testing.T) {
	sha := plumbing.NewHash(strings.Repeat("a", 40))
	repo, asked := serve(t, map[string]string{"POST statuses/" + sha.String(): "201 {}"})
	err := repo.SetStatus(context.Background(), sha, githost.Status{Context: "kaddie/static-checks", State: githost.StatusFailure, Description: "d"})
	want := []string{"POST statuses/" + sha.String() + ` {"context":"kaddie/static-checks","description":"d","state":"failure"}`}
	if diff := cmp.Diff(want, *asked); err != nil || diff != "" {
		t.Errorf("SetStatus: %v (-want +got):\n%s", err, diff)
	}
}

func TestStatus_TakesTheNewestOfTheName(t *testing.T) {
	sha := plumbing.NewHash(strings.Repeat("a", 40))
	path := "GET commits/" + sha.String() + "/statuses?page="
	repo, _ := serve(t, map[string]string{
		path + "1&per_page=100": `200 [{"context":"ci","state":"pending"}]`,
		path + "2&per_page=100": `200 [{"context":"Kaddie/Static-Checks","state":"failure","description":"d","created_at":"2026-12-29T18:18:06Z"},` +
			`{"context":"kaddie/static-checks","state":"success","description":"older"}]`,
		path + "3&per_page=100": `200 []`,
	})
	want := githost.Status{Context: "kaddie/static-checks", State: githost.StatusFailure, Description: "d", At: time.Date(2026, 12, 29, 18, 18, 6, 0, time.UTC)}
	if got, err := repo.Status(context.Background(), sha, want.Context); err != nil || got != want {
		t.Errorf("Status = %+v, %v, want %+v", got, err, want)
	}
	if got, err := repo.Status(context.Background(), sha, "other"); err != nil || got != (githost.Status{}) {
		t.Errorf("Status of a missing name = %+v, %v", got, err)
	}
}

func reportRefusal(ref, status string) func(http.ResponseWriter, *http.Request) bool {
	pkt := func(s string) string { return fmt.Sprintf("%04x%s", len(s)+4, s) }
	return func(w http.ResponseWriter, r *http.Request) bool {
		if r.Method != http.MethodPost {
			return false
		}
		w.Header().Set("Content-Type", "application/x-git-receive-pack-result")
		report := pkt("unpack ok\n") + pkt("ng "+ref+" "+status+"\n") + "0000"
		_, _ = io.WriteString(w, pkt("\x01"+report)+"0000")
		return true
	}
}

func TestTipFetchAndPush(t *testing.T) {
	host := mockhost.New(t)
	made := host.Repo(t, "owner/app.git")
	base := made.Commit("a.txt", "one")
	repo := newRepository(t, gitrepo.Remote{HTTP: host.Client()}, host.URL+"/owner/app.git")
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

	for status, want := range map[string]error{
		"protected branch hook declined":                  githost.ErrPushRejected,
		"push declined due to repository rule violations": githost.ErrPushRejected,
		"failed to lock": githost.ErrBranchNotMade,
	} {
		host.Intercept = reportRefusal("refs/heads/kaddie/0b5c", status)
		if _, err := repo.Push(ctx, "kaddie/0b5c", commit, objects); !errors.Is(err, want) {
			t.Errorf("%q: %v, want %v", status, err, want)
		}
	}
	host.Intercept = nil
	head, err := repo.Push(ctx, "kaddie/0b5c", commit, objects)
	if err != nil || made.Git("rev-parse", "kaddie/0b5c") != head.String() {
		t.Errorf("Push = %s, %v", head, err)
	}
}
