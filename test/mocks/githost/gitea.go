package githost

import (
	"encoding/json"
	"fmt"
	"net/http"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

// PullRequest is one opened through the host's Gitea API.
type PullRequest struct {
	Number      int64
	Head, Base  string
	Title, Body string
	Labels      []string
}

// Status is a commit status set through the host's Gitea API.
type Status struct{ SHA, Context, State, Description string }

// Statuses are those of all repositories, oldest first.
func (h *Host) Statuses() []Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Status(nil), h.statuses...)
}

// PullRequests are those of all repositories, oldest first. They stay open.
func (h *Host) PullRequests() []PullRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]PullRequest(nil), h.pulls...)
}

// giteaVersion answers what Gitea tells anyone.
func giteaVersion(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/api/v1/version" {
		return false
	}
	_, _ = w.Write([]byte(`{"version":"1.27.3"}`))
	return true
}

// gitea answers the part of Gitea's API that opening a pull request with its
// commit status takes.
func (h *Host) gitea(w http.ResponseWriter, r *http.Request) bool {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"), "/")
	if !strings.HasPrefix(r.URL.Path, "/api/v1/repos/") || len(parts) < 3 {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	switch r.Method + " " + parts[2] {
	case "GET commits":
		h.countCommits(w, r, filepath.Join(h.root, parts[0], parts[1]+".git"))
	case "GET labels":
		page := []map[string]any{}
		if r.URL.Query().Get("page") == "1" {
			for i, name := range h.labels {
				page = append(page, map[string]any{"id": i + 1, "name": name})
			}
		}
		answer(w, http.StatusOK, page)
	case "POST labels":
		var in struct{ Name string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		h.labels = append(h.labels, in.Name)
		answer(w, http.StatusCreated, map[string]any{"id": len(h.labels), "name": in.Name})
	case "POST pulls":
		var in struct {
			Head, Base, Title, Body string
			Labels                  []int
		}
		_ = json.NewDecoder(r.Body).Decode(&in)
		if h.pull(in.Base, in.Head) != nil {
			answer(w, http.StatusConflict, map[string]string{"message": "pull request already exists"})
			return true
		}
		pr := PullRequest{Number: int64(len(h.pulls) + 1), Head: in.Head, Base: in.Base, Title: in.Title, Body: in.Body}
		for _, id := range in.Labels {
			pr.Labels = append(pr.Labels, h.labels[id-1])
		}
		h.pulls = append(h.pulls, pr)
		answer(w, http.StatusCreated, h.encode(pr, parts))
	case "GET pulls":
		pr := h.pull(parts[3], strings.Join(parts[4:], "/"))
		if pr == nil {
			http.NotFound(w, r)
			return true
		}
		answer(w, http.StatusOK, h.encode(*pr, parts))
	case "PATCH pulls":
		number, _ := strconv.Atoi(parts[3])
		if number < 1 || number > len(h.pulls) {
			http.NotFound(w, r)
			return true
		}
		_ = json.NewDecoder(r.Body).Decode(&h.pulls[number-1])
		answer(w, http.StatusCreated, h.encode(h.pulls[number-1], parts))
	case "POST statuses":
		status := Status{SHA: parts[3]}
		_ = json.NewDecoder(r.Body).Decode(&status)
		h.statuses = append(h.statuses, status)
		answer(w, http.StatusCreated, map[string]string{"context": status.Context})
	default:
		http.NotFound(w, r)
	}
	return true
}

func (h *Host) pull(base, head string) *PullRequest {
	for i, pr := range h.pulls {
		if pr.Base == base && pr.Head == head {
			return &h.pulls[i]
		}
	}
	return nil
}

func (h *Host) encode(pr PullRequest, repo []string) map[string]any {
	return map[string]any{
		"number": pr.Number, "html_url": fmt.Sprintf("%s/%s/%s/pulls/%d", h.URL, repo[0], repo[1], pr.Number),
		"state": "open", "title": pr.Title, "body": pr.Body,
	}
}

func answer(w http.ResponseWriter, status int, body any) {
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

// countCommits answers with the number of commits reachable from sha and not
// from not, and 404 when the repository lacks one of them.
func (h *Host) countCommits(w http.ResponseWriter, r *http.Request, dir string) {
	q := r.URL.Query()
	cmd := exec.Command("git", "rev-list", "--count", q.Get("sha"), "^"+q.Get("not"))
	cmd.Dir = dir
	count, err := cmd.Output()
	if err != nil {
		http.NotFound(w, r)
		return
	}
	w.Header().Set("X-Total-Count", strings.TrimSpace(string(count)))
	_, _ = w.Write([]byte("[]"))
}
