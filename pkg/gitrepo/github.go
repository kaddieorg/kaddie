package gitrepo

import (
	"net/url"
	"strings"
)

// GitHubAPI returns the root of GitHub's REST API for the repository at repo:
// https://api.github.com for github.com, and /api/v3 on the repository's
// origin for any other host, which is a GitHub Enterprise Server.
func GitHubAPI(repo *url.URL) *url.URL {
	if strings.EqualFold(repo.Hostname(), "github.com") {
		return &url.URL{Scheme: "https", Host: "api.github.com"}
	}
	return &url.URL{Scheme: repo.Scheme, Host: repo.Host, Path: "/api/v3"}
}
