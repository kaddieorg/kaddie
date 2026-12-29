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

	"github.com/kaddieorg/kaddie/pkg/githost"
	"github.com/kaddieorg/kaddie/pkg/githost/gitea"
	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

const token = "test-token"

var ask = githost.NewPullRequest{Branch: "kaddie/0b5c", Target: "main", Title: "a title", Body: "a body", Label: "kaddie-generated"}

// serve answers requests, keyed by method and URI below the repository's API,
// and returns the repository and what was asked.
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
		w.WriteHeader(status)
		_, _ = io.WriteString(w, answer[min(4, len(answer)):])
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
	cred, err := gitrepo.NewCredentials(dir).For("host")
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
		"POST pulls":                 `201 {"number":3,"html_url":"https://git.example.com/owner/app/pulls/3"}`,
	})
	got, err := repo.OpenPullRequest(context.Background(), ask)
	if want := (githost.PullRequest{Number: 3, URL: "https://git.example.com/owner/app/pulls/3"}); err != nil || got != want {
		t.Fatalf("OpenPullRequest = %+v, %v, want %+v", got, err, want)
	}
	if last := (*asked)[len(*asked)-1]; !strings.Contains(last, `"labels":[7]`) {
		t.Errorf("sent %s", last)
	}
}

func TestOpenPullRequest_WhenOneIsOpenAlready(t *testing.T) {
	for _, tc := range []struct {
		name, state, body string
		want              error
	}{
		{"from an earlier attempt", "open", ask.Body, nil},
		{"with other content", "open", "approved!", githost.ErrPullRequestExists},
		{"besides a closed one", "closed", ask.Body, githost.ErrPullRequestExists},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo, _ := serve(t, map[string]string{
				"GET labels?limit=50&page=1":   `200 [{"id":7,"name":"kaddie-generated"}]`,
				"POST pulls":                   `409 {"message":"pull request already exists"}`,
				"GET pulls/main/kaddie%2F0b5c": fmt.Sprintf(`200 {"number":3,"html_url":"https://git.example.com/3","state":%q,"title":%q,"body":%q}`, tc.state, ask.Title, tc.body),
			})
			got, err := repo.OpenPullRequest(context.Background(), ask)
			if !errors.Is(err, tc.want) || (tc.want == nil && got.Number != 3) {
				t.Errorf("OpenPullRequest = %+v, %v, want %v", got, err, tc.want)
			}
		})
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

func TestNew_RefusesAURLWithoutOwnerAndName(t *testing.T) {
	for _, path := range []string{"", "/", "/app.git", "/owner/.git", "/../app", "/owner//app"} {
		if _, err := gitea.New(gitrepo.Remote{URL: &url.URL{Scheme: "https", Host: "git.example.com", Path: path}}); err == nil {
			t.Errorf("New accepted the path %q", path)
		}
	}
}
