package githost

import (
	"encoding/json"
	"fmt"
	"maps"
	"net/http"
	"os/exec"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"
)

// Bot is the login of the user whose token kaddie has.
const Bot = "kaddie"

// PullRequest is one opened through the host's Gitea API.
type PullRequest struct {
	Number      int64
	Repo        string // owner/name
	Head, Base  string
	Title, Body string
	Labels      []string
	State       string // open, closed or merged
	// ClosedBy is who closed or merged it last.
	ClosedBy    string
	MergeCommit string
	MergedAt    time.Time
	Reviews     []Review
	Comments    []Comment
}

// Review is an approval. Gitea calls one official when it counts.
type Review struct {
	User                string
	Official, Dismissed bool
}

type Comment struct {
	User, Body string
	At         time.Time
}

// Change changes a pull request as a person could.
func (h *Host) Change(number int64, change func(*PullRequest)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	change(&h.pulls[number-1])
}

// Status is a commit status set through the host's Gitea API.
type Status struct{ SHA, Context, State, Description string }

// Statuses are those of all repositories, oldest first.
func (h *Host) Statuses() []Status {
	h.mu.Lock()
	defer h.mu.Unlock()
	return append([]Status(nil), h.statuses...)
}

// PullRequests are those of all repositories, oldest first.
func (h *Host) PullRequests() []PullRequest {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := append([]PullRequest(nil), h.pulls...)
	for i := range out {
		out[i].Comments = append([]Comment(nil), out[i].Comments...)
	}
	return out
}

// version answers what Gitea tells anyone, and what a host without its API
// does.
func (h *Host) version(w http.ResponseWriter, r *http.Request) bool {
	if r.URL.Path != "/api/v1/version" {
		return false
	}
	if !h.Gitea {
		http.NotFound(w, r)
		return true
	}
	_, _ = w.Write([]byte(`{"version":"1.27.3"}`))
	return true
}

// gitea answers the part of Gitea's API that opening a pull request and
// following it take.
func (h *Host) gitea(w http.ResponseWriter, r *http.Request) bool {
	parts := strings.Split(strings.TrimPrefix(r.URL.Path, "/api/v1/repos/"), "/")
	if !strings.HasPrefix(r.URL.Path, "/api/v1/repos/") || len(parts) < 3 {
		return false
	}
	h.mu.Lock()
	defer h.mu.Unlock()
	repo := parts[0] + "/" + parts[1]
	switch r.Method + " " + parts[2] {
	case "GET commits":
		if len(parts) == 5 && parts[4] == "status" {
			h.combinedStatus(w, r, parts[3])
			return true
		}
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
		if pr := h.pull(repo, in.Base, in.Head); pr != nil && pr.State == "open" {
			answer(w, http.StatusConflict, map[string]string{"message": "pull request already exists"})
			return true
		}
		pr := PullRequest{Number: int64(len(h.pulls) + 1), Repo: repo, State: "open", Head: in.Head, Base: in.Base, Title: in.Title, Body: in.Body}
		for _, id := range in.Labels {
			pr.Labels = append(pr.Labels, h.labels[id-1])
		}
		h.pulls = append(h.pulls, pr)
		answer(w, http.StatusCreated, h.encode(pr))
	case "GET pulls":
		pr := h.numbered(repo, parts[3])
		if pr == nil {
			pr = h.pull(repo, parts[3], strings.Join(parts[4:], "/"))
		}
		switch {
		case pr == nil:
			http.NotFound(w, r)
		case len(parts) == 5 && parts[4] == "reviews":
			answer(w, http.StatusOK, onFirstPage(r, pr.Reviews, func(v Review) any {
				return map[string]any{"user": login(v.User), "state": "APPROVED", "official": v.Official, "dismissed": v.Dismissed}
			}))
		default:
			answer(w, http.StatusOK, h.encode(*pr))
		}
	case "PATCH pulls":
		pr := h.numbered(repo, parts[3])
		if pr == nil {
			http.NotFound(w, r)
			return true
		}
		var in struct{ State, Body string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		if in.State != "" {
			if pr.State == "merged" {
				answer(w, http.StatusPreconditionFailed, map[string]string{"message": "it was already merged"})
				return true
			}
			pr.State, pr.ClosedBy = in.State, Bot
		}
		if in.Body != "" {
			pr.Body = in.Body
		}
		answer(w, http.StatusCreated, h.encode(*pr))
	case "GET issues", "POST issues":
		pr := h.numbered(repo, parts[3])
		if pr == nil || len(parts) != 5 {
			http.NotFound(w, r)
			return true
		}
		h.issue(w, r, pr, parts[4])
	case "POST statuses":
		status := Status{SHA: parts[3]}
		_ = json.NewDecoder(r.Body).Decode(&status)
		h.statuses, h.statusTimes = append(h.statuses, status), append(h.statusTimes, h.tick())
		answer(w, http.StatusCreated, map[string]string{"context": status.Context})
	default:
		http.NotFound(w, r)
	}
	return true
}

// issue answers for the parts of a pull request that Gitea counts as an
// issue's.
func (h *Host) issue(w http.ResponseWriter, r *http.Request, pr *PullRequest, part string) {
	switch r.Method + " " + part {
	case "POST comments":
		var in struct{ Body string }
		_ = json.NewDecoder(r.Body).Decode(&in)
		pr.Comments = append(pr.Comments, Comment{Bot, in.Body, h.tick()})
		answer(w, http.StatusCreated, map[string]any{"id": len(pr.Comments)})
	case "GET comments":
		since, _ := time.Parse(time.RFC3339, r.URL.Query().Get("since"))
		out := []map[string]any{}
		for _, c := range pr.Comments {
			if !c.At.Before(since) {
				out = append(out, map[string]any{"user": login(c.User), "body": c.Body, "created_at": c.At})
			}
		}
		answer(w, http.StatusOK, out)
	case "GET timeline":
		answer(w, http.StatusOK, onFirstPage(r, []string{pr.ClosedBy}, func(user string) any {
			return map[string]any{"type": "close", "user": login(user)}
		}))
	default:
		http.NotFound(w, r)
	}
}

// tick is a new second for each event. Gitea's times have no fractions.
func (h *Host) tick() time.Time {
	h.clock++
	return time.Unix(1_800_000_000+h.clock, 0).UTC()
}

func login(user string) map[string]string { return map[string]string{"login": user} }

func onFirstPage[T any](r *http.Request, items []T, encode func(T) any) []any {
	out := []any{}
	if r.URL.Query().Get("page") == "1" {
		for _, item := range items {
			out = append(out, encode(item))
		}
	}
	return out
}

func (h *Host) combinedStatus(w http.ResponseWriter, r *http.Request, sha string) {
	newest := map[string]int{}
	for i, s := range h.statuses {
		if s.SHA == sha {
			newest[s.Context] = i
		}
	}
	answer(w, http.StatusOK, map[string]any{"statuses": onFirstPage(r, slices.Collect(maps.Values(newest)), func(i int) any {
		s := h.statuses[i]
		return map[string]any{"context": s.Context, "status": s.State, "description": s.Description, "created_at": h.statusTimes[i]}
	})})
}

func (h *Host) numbered(repo, number string) *PullRequest {
	n, _ := strconv.Atoi(number)
	if n < 1 || n > len(h.pulls) || h.pulls[n-1].Repo != repo {
		return nil
	}
	return &h.pulls[n-1]
}

// pull is the first one from head to base, whatever its state, as in Gitea.
func (h *Host) pull(repo, base, head string) *PullRequest {
	for i, pr := range h.pulls {
		if pr.Repo == repo && pr.Base == base && pr.Head == head {
			return &h.pulls[i]
		}
	}
	return nil
}

func (h *Host) encode(pr PullRequest) map[string]any {
	cmd := exec.Command("git", "rev-parse", "refs/heads/"+pr.Head)
	cmd.Dir = filepath.Join(h.root, filepath.FromSlash(pr.Repo)+".git")
	sha, _ := cmd.Output()
	out := map[string]any{
		"number": pr.Number, "html_url": fmt.Sprintf("%s/%s/pulls/%d", h.URL, pr.Repo, pr.Number), "user": login(Bot),
		"state": "open", "title": pr.Title, "body": pr.Body, "head": map[string]string{"label": pr.Head, "sha": strings.TrimSpace(string(sha))},
		"merged": pr.State == "merged", "merge_commit_sha": nil, "merged_by": nil, "closed_at": nil,
	}
	if pr.State != "open" {
		out["state"], out["closed_at"] = "closed", time.Unix(1_800_000_000, 0).UTC()
	}
	if pr.State == "merged" {
		out["merge_commit_sha"], out["merged_at"], out["merged_by"] = pr.MergeCommit, pr.MergedAt, login(pr.ClosedBy)
	}
	return out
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
