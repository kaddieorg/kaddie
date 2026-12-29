// Package template writes everything kaddie-git-adapter says on a git host
// (GitOps §9.3). The text depends on the arguments alone, so a repeated push
// makes the same commit and finds its own pull request.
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
func PullRequest(p *v1alpha1.SREProposal, findings []gitproposal.Finding) (string, string) {
	edits := p.Spec.Git.Edits
	var b strings.Builder
	fmt.Fprintf(&b, "An AI agent drafted this change. %s approved it for a pull request in kaddie-ui", code(p.Status.Approval.ActedBy))
	if at := p.Status.Approval.ActedAt; at != nil {
		fmt.Fprintf(&b, " at %s", at.UTC().Format(time.RFC3339))
	}
	b.WriteString(". kaddie-git-adapter has checked only the paths and that the edits apply.\n")
	if len(findings) > 0 {
		b.WriteString("\n## High risk\n\n")
		for _, f := range findings {
			if f.Edit != gitproposal.NoEdit {
				fmt.Fprintf(&b, "- %s ", code(edits[f.Edit].Path))
			} else {
				b.WriteString("- ")
			}
			fmt.Fprintf(&b, "(%s): %s\n", f.Reason, f.Explanation)
		}
	}
	b.WriteString("\n## Files changed\n\n")
	for _, e := range edits {
		fmt.Fprintf(&b, "- %s %s\n", e.Operation, code(e.Path))
	}
	return title(p), b.String()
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
	s = oneLine(s)
	fence := "`"
	for strings.Contains(s, fence) {
		fence += "`"
	}
	if len(fence) > 1 {
		s = " " + s + " "
	}
	return fence + s + fence
}
