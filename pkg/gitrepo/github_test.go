package gitrepo_test

import (
	"net/url"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

func TestGitHubAPI(t *testing.T) {
	for repo, want := range map[string]string{
		"https://github.com/acme/infra.git":              "https://api.github.com",
		"https://GitHub.com/acme/infra":                  "https://api.github.com",
		"https://github.example.com:8443/acme/infra":     "https://github.example.com:8443/api/v3",
		"http://github.kaddie.svc.cluster.local/a/b.git": "http://github.kaddie.svc.cluster.local/api/v3",
	} {
		u, err := url.Parse(repo)
		if err != nil {
			t.Fatal(err)
		}
		if got := gitrepo.GitHubAPI(u).String(); got != want {
			t.Errorf("GitHubAPI(%s) = %s, want %s", repo, got, want)
		}
	}
}
