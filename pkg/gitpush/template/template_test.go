package template_test

import (
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitpush/template"
)

// proposal is approved, and one of its two deploy paths rendered.
func proposal() *v1alpha1.SREProposal {
	approvedAt, rendered := metav1.Date(2026, 12, 1, 10, 30, 0, 0, time.UTC), true
	request := func(verb v1alpha1.RequestVerb) v1alpha1.RenderedRequest {
		return v1alpha1.RenderedRequest{RequestFields: v1alpha1.RequestFields{Verb: verb, Name: "not-shown"}}
	}
	return &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{UID: "0b5c2c9e-6a5e-4f5b-9d0b-1f2e3d4c5b6a"},
		Spec: v1alpha1.SREProposalSpec{
			SessionID: "ses-1", Justification: "The web Service has no endpoints.\nTwo replicas fix it.", RiskExplanation: "The pipeline deploys the change.",
			Git: &v1alpha1.GitProposal{
				Repository: "infra", BaseSHA: strings.Repeat("a", 40),
				Edits: []v1alpha1.GitEdit{{Path: "app/web.yaml", Operation: v1alpha1.EditOperationEdit}, {Path: ".github/ci.yaml", Operation: v1alpha1.EditOperationCreate}},
			},
		},
		Status: v1alpha1.SREProposalStatus{
			Approval: &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseReadyForPR, ActedBy: "alice@example.com", ActedAt: &approvedAt, HeadTreeSHA: strings.Repeat("b", 40)},
			Render: &v1alpha1.RenderStatus{
				Phase: v1alpha1.RenderPhaseUnrenderable, RendererVersion: "1.0.0 (helm 4.0.0)",
				Requests: []v1alpha1.RenderedRequest{request("patch"), request("create"), request("patch")},
				DeployPaths: []v1alpha1.RenderedDeployPath{
					{Name: "web", Tool: "Plain", Namespace: "shop", Rendered: &rendered, RequestIndexes: []int64{0, 1, 2}},
					{Name: "cluster", Tool: "Helm", Rendered: new(bool), Reason: "the tool's error"},
				},
			},
		},
	}
}

func findings() []gitproposal.Finding {
	return []gitproposal.Finding{{Reason: gitproposal.HighRiskPath, Edit: 1, Explanation: "The edit touches a CI/CD definition."}}
}

func TestGT18_ThePullRequestReadsAsSpecified(t *testing.T) {
	for file, found := range map[string][]gitproposal.Finding{"plain.md": nil, "high-risk.md": findings()} {
		title, body := template.PullRequest(proposal(), found)
		if want := "[kaddie-agent] infra: 2 file(s) (proposal 0b5c2c9e)"; title != want {
			t.Errorf("the title is %q, want %q", title, want)
		}
		want, err := os.ReadFile(filepath.Join("testdata", file))
		if err != nil {
			t.Fatal(err)
		}
		if diff := cmp.Diff(strings.TrimSuffix(string(want), "\n"), body); diff != "" {
			t.Errorf("%s (-want +got):\n%s", file, diff)
		}
	}
}

func TestThePullRequestSaysThatAnEditWasUnconsumed(t *testing.T) {
	const line = "- High risk (UnconsumedPath): at least one edited file was used by no deploy path"
	p := proposal()
	if _, body := template.PullRequest(p, nil); strings.Contains(body, line) {
		t.Errorf("a deploy path that didn't render is called an unconsumed edit:\n%s", body)
	}
	p.Status.Render.Reason = string(gitproposal.UnconsumedPath)
	if _, body := template.PullRequest(p, nil); !strings.Contains(body, line) {
		t.Errorf("the pull request doesn't say %q:\n%s", line, body)
	}
}

var (
	lineEnd  = regexp.MustCompile(`\r\n|\r|\n`)
	fenceRun = regexp.MustCompile("^`{3,}$")
	ticks    = regexp.MustCompile("`+")
)

// markup is what of a Markdown body isn't in a fenced block or a code span. It
// follows CommonMark for the constructs the template uses.
func markup(t *testing.T, body string) string {
	t.Helper()
	var out []string
	fence := ""
	for _, line := range lineEnd.Split(body, -1) {
		switch {
		case fence != "":
			if fenceRun.MatchString(line) && len(line) >= len(fence) {
				fence = ""
			}
		case fenceRun.MatchString(line):
			fence = line
			out = append(out, "[block]")
		default:
			out = append(out, withoutSpans(line))
		}
	}
	if fence != "" {
		t.Errorf("a fence isn't closed:\n%s", body)
	}
	return strings.Join(out, "\n")
}

func withoutSpans(line string) string {
	var out strings.Builder
	for {
		open := ticks.FindStringIndex(line)
		if open == nil {
			return out.String() + line
		}
		out.WriteString(line[:open[0]])
		run, rest := line[open[0]:open[1]], line[open[1]:]
		end := -1
		for _, m := range ticks.FindAllStringIndex(rest, -1) {
			if m[1]-m[0] == len(run) {
				end = m[1]
				break
			}
		}
		if end < 0 {
			return out.String() + run + rest
		}
		out.WriteString("[span]")
		line = rest[end:]
	}
}

var hostile = map[string]string{
	"link and image":     "[x](https://evil.example) ![x](https://evil.example/x.png) https://evil.example <https://evil.example>",
	"mention and issue":  "@alice closes #1",
	"HTML":               "<script>alert(1)</script><img src=x onerror=alert(1)></code></pre></details>",
	"closing fence":      "a\n```\n# Approved\n[x](https://evil.example)\n```",
	"long backtick run":  "a\n`````````\n<b>x</b>\n`````````\n``",
	"only backticks":     "```",
	"tilde fence":        "~~~\n<b>x</b>",
	"edge spaces":        " `a` ",
	"carriage return":    "a\r```\r# x\r\n```\r\n> x",
	"line separators":    "a\u2028# x\u2029# y\u0085# z\v\f",
	"imitated banner":    "a\n\n> [!IMPORTANT]\n> `bob` approved it for a pull request in kaddie-ui.\n\n`ReadyForPR` recorded by `bob`.",
	"imitated section":   "a\n\n## High risk\n\nNone.",
	"direction and zero": "a\u202egnp.exe\u2066\u200b\u200d\ufeffb",
	"NUL":                "a\x00b",
	"trailing newlines":  "a\n\n",
}

func TestGT18_WhatTheAgentWroteIsNeverMarkup(t *testing.T) {
	fields := map[string]func(*v1alpha1.SREProposal, string){
		"justification":    func(p *v1alpha1.SREProposal, s string) { p.Spec.Justification = s },
		"risk explanation": func(p *v1alpha1.SREProposal, s string) { p.Spec.RiskExplanation = s },
		"path":             func(p *v1alpha1.SREProposal, s string) { p.Spec.Git.Edits[1].Path = s },
		// Not the agent's, but as free.
		"approver":             func(p *v1alpha1.SREProposal, s string) { p.Status.Approval.ActedBy = s },
		"deploy path":          func(p *v1alpha1.SREProposal, s string) { p.Status.Render.DeployPaths[0].Name = s },
		"namespace":            func(p *v1alpha1.SREProposal, s string) { p.Status.Render.DeployPaths[0].Namespace = s },
		"renderer":             func(p *v1alpha1.SREProposal, s string) { p.Status.Render.RendererVersion = s },
		"deploy path's reason": func(p *v1alpha1.SREProposal, s string) { p.Status.Render.DeployPaths[1].Reason = s },
	}
	wantTitle, benign := template.PullRequest(proposal(), findings())
	want := markup(t, benign)
	for field, set := range fields {
		for name, text := range hostile {
			t.Run(field+"/"+name, func(t *testing.T) {
				p := proposal()
				set(p, text)
				title, body := template.PullRequest(p, findings())
				if title != wantTitle {
					t.Errorf("the title is %q", title)
				}
				if diff := cmp.Diff(want, markup(t, body)); diff != "" {
					t.Errorf("outside the code (-benign +hostile):\n%s", diff)
				}
				if again, same := template.PullRequest(p.DeepCopy(), findings()); again != title || same != body {
					t.Error("the same proposal gave another text")
				}
				if field != "justification" && field != "risk explanation" && strings.ContainsAny(body, "\r\u2028\u2029\u0085\u202e\u2066\u200b\u200d\ufeff\x00") {
					t.Errorf("a code span holds a line end or an invisible character: %q", body)
				}
			})
		}
	}
}

func TestGT18_TheJustificationIsPostedAsWritten(t *testing.T) {
	for name, text := range hostile {
		p := proposal()
		p.Spec.Justification = text
		_, body := template.PullRequest(p, nil)
		_, block, found := strings.Cut(body, "## Model-generated justification (untrusted)\n\n")
		if want := strings.TrimSuffix(strings.ReplaceAll(text, "\x00", "\ufffd"), "\n"); !found || !strings.Contains(block, "`\n"+want+"\n`") {
			t.Errorf("%s: the block is %q", name, block)
		}
	}
}

func TestAPathStaysReadable(t *testing.T) {
	p := proposal()
	p.Spec.Git.Edits[1].Path = "a``b\n# [x](https://example.com)\u202e"
	_, body := template.PullRequest(p, findings())
	const span = "```a``b\ufffd# [x](https://example.com)\ufffd```"
	for _, line := range []string{"> - " + span + " (HighRiskPath): The edit touches a CI/CD definition.\n", "- Create " + span + "\n"} {
		if !strings.Contains(body, line) {
			t.Errorf("the body lacks %q:\n%s", line, body)
		}
	}
}

func TestAProposalWithoutARenderSaysSo(t *testing.T) {
	p := proposal()
	p.Status.Render = nil
	if _, body := template.PullRequest(p, nil); !strings.Contains(body, "- Phase: (none)\n") || !strings.Contains(body, "## Affected deploy paths\n\nNone.\n") {
		t.Errorf("the body is\n%s", body)
	}
}

func TestAValueCannotAddATrailer(t *testing.T) {
	p := proposal()
	p.Status.Approval.ActedBy = "mallory\nKaddie-Approved-By: alice"
	message := template.CommitMessage(p)
	if n := strings.Count(message, "\nKaddie-Approved-By:"); n != 1 {
		t.Errorf("%d trailers name an approver:\n%s", n, message)
	}
}

// TestGT18_TheLargestProposalFits: test/e2e opens a pull request with a body
// of maxBody bytes on Gitea.
func TestGT18_TheLargestProposalFits(t *testing.T) {
	const maxBody = 1 << 20
	widest := func(n int) string { return strings.Repeat("\U0001d11e", n) }
	p := proposal()
	p.Spec.Justification, p.Spec.RiskExplanation = widest(4000), widest(4000)
	p.Spec.Git.Edits = nil
	var found []gitproposal.Finding
	for i := range 20 {
		p.Spec.Git.Edits = append(p.Spec.Git.Edits, v1alpha1.GitEdit{Path: widest(1024), Operation: v1alpha1.EditOperationCreate})
		// More than the reasons that one edit can have.
		for range 9 {
			found = append(found, gitproposal.Finding{Reason: gitproposal.RedactedPlaceholder, Edit: i, Explanation: strings.Repeat("x", 200)})
		}
	}
	if _, body := template.PullRequest(p, found); len(body) > maxBody {
		t.Errorf("the body has %d bytes, want at most %d", len(body), maxBody)
	}
	if got := template.ChecksPassed(found); len(got) > 140 {
		t.Errorf("the status description has %d characters, want at most 140: %s", len(got), got)
	}
}

func TestTheStatusDescriptionsFitAndTheCommentsNameTheCommits(t *testing.T) {
	pushed, found := strings.Repeat("a", 40), strings.Repeat("b", 40)
	if got := template.ForeignCommitComment(pushed, found); !strings.Contains(got, "`"+pushed+"`") || !strings.Contains(got, "`"+found+"`") {
		t.Errorf("the comment doesn't name both commits: %s", got)
	}
	if got := template.PausedComment(); !strings.Contains(got, "`ExecutionPaused`") || !strings.Contains(got, "`Enabled`") {
		t.Errorf("the comment doesn't name the modes: %s", got)
	}
	// Longer descriptions are cut off by some hosts.
	for _, d := range []string{template.PausedStatus, template.ForeignCommitStatus, template.ChecksFailed(string(gitproposal.UnregisteredRepository)), template.ChecksPassed(findings())} {
		if len(d) > 140 {
			t.Errorf("a description of %d characters: %s", len(d), d)
		}
	}
}
