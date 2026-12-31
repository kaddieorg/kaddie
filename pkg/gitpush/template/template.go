// Package template writes everything kaddie-git-adapter says on a git host
// (GitOps §9.3). The text depends on the arguments alone. The commit message
// and the title depend on the proposal alone, so that a repeated push makes the
// same commit and finds its own pull request.
package template

import (
	"fmt"
	"strings"
	"time"
	"unicode"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/internal/texthygiene"
)

const shortUID = 8

func title(p *v1alpha1.SREProposal) string {
	uid := string(p.UID)
	return fmt.Sprintf("[kaddie-agent] %s: %d file(s) (proposal %s)", oneLine(p.Spec.Git.Repository), len(p.Spec.Git.Edits), uid[:min(shortUID, len(uid))])
}

// CommitMessage is the message of the one commit of an approved proposal.
func CommitMessage(p *v1alpha1.SREProposal) string {
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\n", title(p))
	for _, trailer := range [][2]string{
		{"Kaddie-Proposal", string(p.UID)},
		{"Kaddie-Session", p.Spec.SessionID},
		{"Kaddie-Base", p.Spec.Git.BaseSHA},
		{"Kaddie-Approved-By", p.Status.Approval.ActedBy},
	} {
		fmt.Fprintf(&b, "%s: %s\n", trailer[0], oneLine(trailer[1]))
	}
	return b.String()
}

// PullRequest is the title and the Markdown body of an approved proposal's
// pull request. findings are those of the risk checks.
//
// The agent wrote the justification, the risk explanation and the paths. The
// first two go into fenced blocks, the paths into code spans.
func PullRequest(p *v1alpha1.SREProposal, findings []gitproposal.Finding) (string, string) {
	g, approval := p.Spec.Git, p.Status.Approval
	var b strings.Builder
	fmt.Fprintf(&b, "> [!IMPORTANT]\n> An AI agent drafted this change. %s approved it for a pull request in kaddie-ui. kaddie-git-adapter has checked only the paths and that the edits apply.\n\n", code(approval.ActedBy))
	fmt.Fprintf(&b, "%s recorded by %s", code(string(approval.Phase)), code(approval.ActedBy))
	if at := approval.ActedAt; at != nil {
		fmt.Fprintf(&b, " at %s", at.UTC().Format(time.RFC3339))
	}
	fmt.Fprintf(&b, ".\n\n## Checks\n\n- Base commit: %s\n- Head tree: %s\n", code(g.BaseSHA), code(approval.HeadTreeSHA))
	if len(findings) > 0 {
		b.WriteString("\n## High risk\n\n> [!CAUTION]\n> kaddie-git-adapter's checks flagged these edits:\n>\n")
		for _, f := range findings {
			b.WriteString("> - ")
			if f.Edit != gitproposal.NoEdit {
				b.WriteString(code(g.Edits[f.Edit].Path) + " ")
			}
			fmt.Fprintf(&b, "(%s): %s\n", f.Reason, f.Explanation)
		}
		b.WriteString(">\n> This list leaves out what only kaddie-ui checks: the protections on the objects that the files declare and that the render produces, and whether a deploy path uses each file.\n")
		b.WriteString("\n### Model-generated risk explanation (untrusted)\n\n" + block(p.Spec.RiskExplanation))
	}
	writeRender(&b, p.Status.Render, g.BaseSHA)
	b.WriteString("\n## Files changed\n\n")
	for _, e := range g.Edits {
		fmt.Fprintf(&b, "- %s %s\n", e.Operation, code(e.Path))
	}
	b.WriteString("\n## Model-generated justification (untrusted)\n\n" + block(p.Spec.Justification))
	// GitLab drops the white space at the end, and the body is compared with
	// what the host holds.
	return title(p), strings.TrimRight(b.String(), "\n")
}

// writeRender writes what status.render says about each affected deploy path.
// The tool's error for one that didn't render can quote the repository, so it
// stays in kaddie-ui.
func writeRender(b *strings.Builder, r *v1alpha1.RenderStatus, baseSHA string) {
	if r == nil {
		r = &v1alpha1.RenderStatus{}
	}
	fmt.Fprintf(b, "\n## Render preview\n\nA preview against the base commit %s, not what a merge will do.\n\n", code(baseSHA))
	fmt.Fprintf(b, "- Phase: %s\n- Renderer: %s\n", code(string(r.Phase)), code(r.RendererVersion))
	if r.Reason == string(gitproposal.UnconsumedPath) {
		fmt.Fprintf(b, "- High risk (%s): at least one edited file was used by no deploy path that rendered, so what it does to the cluster is unknown.\n", gitproposal.UnconsumedPath)
	}
	for _, d := range r.DeployPaths {
		if d.Rendered == nil || !*d.Rendered {
			fmt.Fprintf(b, "- Deploy path %s: not rendered\n", code(d.Name))
			continue
		}
		verbs := map[v1alpha1.RequestVerb]int{}
		for _, i := range d.RequestIndexes {
			if i >= 0 && i < int64(len(r.Requests)) {
				verbs[r.Requests[i].Verb]++
			}
		}
		fmt.Fprintf(b, "- Deploy path %s: %d create(s), %d patch(es), %d delete(s)\n", code(d.Name),
			verbs[v1alpha1.RequestVerbCreate], verbs[v1alpha1.RequestVerbPatch], verbs[v1alpha1.RequestVerbDelete])
	}
	b.WriteString("\n## Affected deploy paths\n\n")
	if len(r.DeployPaths) == 0 {
		b.WriteString("None.\n")
	}
	for _, d := range r.DeployPaths {
		fmt.Fprintf(b, "- %s, namespace %s\n", code(d.Name), code(d.Namespace))
	}
}

// ChecksPassed describes the commit status of a pull request whose push
// preconditions hold. GitHub, for one, takes at most 140 characters.
func ChecksPassed(findings []gitproposal.Finding) string {
	s := "Paths and file types checked. The edits apply to the base commit and give the approved tree."
	if len(findings) > 0 {
		s += fmt.Sprintf(" %d risk finding(s), see High risk.", len(findings))
	}
	return s
}

// ChecksFailed describes the commit status of an open pull request that no
// longer passes the checks.
func ChecksFailed(reason string) string {
	return "Checked again. The change no longer passes: " + reason + "."
}

// PausedStatus describes the commit status while the mode is ExecutionPaused,
// and ForeignCommitStatus that of a commit that kaddie-git-adapter didn't push.
const (
	PausedStatus        = "kaddie is paused. This check runs again when the mode returns to Enabled."
	ForeignCommitStatus = "kaddie-git-adapter didn't push this commit."
)

// PausedComment explains PausedStatus.
func PausedComment() string {
	return "kaddie is paused: `SREConfig` has the mode `ExecutionPaused`. The check `kaddie/static-checks` fails until an operator sets the mode back to `Enabled`, and this pull request stays open until then.\n"
}

// ForeignCommitComment explains why a pull request is closed whose branch is
// at found instead of pushed.
func ForeignCommitComment(pushed, found string) string {
	return fmt.Sprintf("kaddie-git-adapter closed this pull request. It pushed only the commit %s, and the branch is now at %s, so the content no longer matches the proposal that an operator approved.\n", code(pushed), code(found))
}

// ForeignMergeComment warns that a pull request was merged from found instead
// of pushed.
func ForeignMergeComment(pushed, found string) string {
	return fmt.Sprintf("This pull request was merged with a commit that kaddie-git-adapter didn't push. It pushed only the commit %s, and the branch was at %s, so what was merged may not be the change that an operator approved. Review the merge.\n", code(pushed), code(found))
}

// oneLine replaces what could end the line or hide in it.
func oneLine(s string) string {
	return strings.Map(func(r rune) rune {
		if unicode.IsControl(r) || r == '\u2028' || r == '\u2029' || texthygiene.Invisible(string(r)) {
			return unicode.ReplacementChar
		}
		return r
	}, s)
}

// code is a Markdown code span, in which nothing of s is markup.
func code(s string) string {
	if s == "" {
		return "(none)"
	}
	s = oneLine(s)
	fence := fenceFor(s, "`")
	// Markdown takes one space off each end.
	if strings.Trim(s, "` ") != s {
		s = " " + s + " "
	}
	return fence + s + fence
}

// block is a Markdown fenced code block, in which nothing of s is markup. It
// holds s as written, but for NUL, which Markdown replaces and PostgreSQL
// can't store.
func block(s string) string {
	s = strings.ReplaceAll(s, "\x00", string(unicode.ReplacementChar))
	fence := fenceFor(s, "```")
	return fence + "\n" + strings.TrimSuffix(s, "\n") + "\n" + fence + "\n"
}

// fenceFor is fence, made longer than any run of backticks in s.
func fenceFor(s, fence string) string {
	for strings.Contains(s, fence) {
		fence += "`"
	}
	return fence
}
