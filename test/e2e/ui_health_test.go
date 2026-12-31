//go:build e2e

package e2e

import (
	"encoding/json"
	"net/http"
	"slices"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

func TestUIHealth_ToolsAndRepositoriesThroughKaddieUI(t *testing.T) {
	g := startGitea(t)
	tip := g.repository(t, "infra", newFile("deploy/app.yaml", "kind: Deployment\n"))
	g.giveCredentials(t)
	st := installUIStack(t)
	registerRepositories(t, g.entry("infra"))
	operator := st.operatorToken(t)

	want := api.RepositoryHealth{Name: "infra", URL: g.entry("infra").URL, TargetBranch: "main", Credential: true, TipReadable: true, TipSHA: tip}
	eventually(t, "/api/repositories to list the repository as readable", time.Minute, func() bool {
		code, body, _ := st.call(t, operator, http.MethodGet, "/api/repositories", nil)
		var out api.Repositories
		return code == http.StatusOK && json.Unmarshal(body, &out) == nil && out.CredentialsSecret == gitCredentials && !out.ReadAt.IsZero() &&
			slices.Equal(out.Repositories, []api.RepositoryHealth{want})
	})

	code, body, _ := st.call(t, operator, http.MethodGet, "/api/tools", nil)
	var cat api.Catalog
	if err := json.Unmarshal(body, &cat); err != nil || code != http.StatusOK || !slices.ContainsFunc(cat.Tools, func(d api.ToolDef) bool { return d.WireName == "list_repositories" }) {
		t.Errorf("/api/tools: %d %v %s", code, err, body)
	}

	stranger := st.signIn(t, "stranger@example.com", "e2e-strangers").IDToken
	for _, path := range []string{"/api/repositories", "/api/tools"} {
		if code, body, _ := st.call(t, stranger, http.MethodGet, path, nil); code != http.StatusForbidden {
			t.Errorf("%s for a viewer without sreconfigs: %d %s", path, code, body)
		}
	}
}
