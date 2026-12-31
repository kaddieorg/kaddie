package githost_test

import (
	"testing"

	"github.com/kaddieorg/kaddie/pkg/githost"
)

func TestKinds(t *testing.T) {
	kinds, err := githost.NewKinds(map[string]string{"git.example.com": "gitea", "gitlab.com": "gitlab"})
	if err != nil {
		t.Fatal(err)
	}
	for host, want := range map[string]githost.Kind{
		"git.example.com": githost.Gitea, "Git.Example.COM": githost.Gitea,
		"github.com": githost.GitHub, "GitHub.com": githost.GitHub, "gitlab.com": githost.GitLab,
		"other.example.com": "",
	} {
		if got, ok := kinds.Of(host); got != want || ok != (want != "") {
			t.Errorf("Of(%s) = %q, %v, want %q", host, got, ok, want)
		}
	}
}

func TestNewKinds_Refuses(t *testing.T) {
	for name, declared := range map[string]map[string]string{
		"an unknown kind":         {"git.example.com": "bitbucket"},
		"no kind":                 {"git.example.com": ""},
		"another kind for github": {"github.com": "gitea"},
		"another kind for gitlab": {"gitlab.com": "github"},
		"an upper-case host":      {"Git.example.com": "gitea"},
		"a port":                  {"git.example.com:3000": "gitea"},
		"a URL":                   {"https://git.example.com": "gitea"},
	} {
		if _, err := githost.NewKinds(declared); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
