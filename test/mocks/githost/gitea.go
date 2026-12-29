package githost

import (
	"net/http"
	"os/exec"
	"path/filepath"
	"strings"
)

// GiteaCommits is an Intercept that answers Gitea's
// /api/v1/repos/<owner>/<name>/commits with the number of commits reachable
// from sha and not from not, and 404 when the repository lacks one of them.
func (h *Host) GiteaCommits(w http.ResponseWriter, r *http.Request) bool {
	repo, ok := strings.CutPrefix(r.URL.Path, "/api/v1/repos/")
	repo, isCommits := strings.CutSuffix(repo, "/commits")
	if !ok || !isCommits {
		return false
	}
	q := r.URL.Query()
	cmd := exec.Command("git", "rev-list", "--count", q.Get("sha"), "^"+q.Get("not"))
	cmd.Dir = filepath.Join(h.root, filepath.FromSlash(repo)+".git")
	count, err := cmd.Output()
	if err != nil {
		http.NotFound(w, r)
		return true
	}
	w.Header().Set("X-Total-Count", strings.TrimSpace(string(count)))
	_, _ = w.Write([]byte("[]"))
	return true
}
