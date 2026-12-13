// Package docs checks the repository's deployment documents against what they
// point at.
package docs

import (
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

var (
	row        = regexp.MustCompile(`^\| (\d+) \|`)
	later      = regexp.MustCompile(`later release, T\d+\.\d+`)
	codePath   = regexp.MustCompile("`((?:charts|test|docs|deploy)/[^`\\s;]+)`")
	mdLink     = regexp.MustCompile(`\]\(([^)#]+\.md)(?:#[^)]*)?\)`)
	deployLink = regexp.MustCompile(`deployment\.md#([^)\s]+)\)`)
	localLink  = regexp.MustCompile(`\]\(#([^)\s]+)\)`)
	heading    = regexp.MustCompile(`^#{1,6} (.+)$`)
	notSlug    = regexp.MustCompile(`[^\p{L}\p{M}\p{N}\p{Pc} -]`)
)

// Every statement the specs require of the deployment docs is ticked or marked
// with the task of the release that covers it.
func TestDeploymentChecklist_EveryRowIsTickedOrNamesItsLaterRelease(t *testing.T) {
	raw := string(testutil.MustRead("test", "docs", "deployment-checklist.md"))
	rows := 0
	for _, line := range strings.Split(raw, "\n") {
		if !row.MatchString(line) {
			continue
		}
		rows++
		cells := strings.Split(line, "|")
		if len(cells) < 7 {
			t.Errorf("row has %d cells: %s", len(cells), line)
			continue
		}
		status := cells[4]
		ticked := strings.Contains(status, "[x]")
		if !ticked && !later.MatchString(status) {
			t.Errorf("row %s is neither ticked nor 'later release, T<n>.<n>': %s", strings.TrimSpace(cells[1]), strings.TrimSpace(status))
		}
	}
	if rows < 20 {
		t.Fatalf("the checklist has %d rows", rows)
	}
}

// Every file the deployment guide and its checklist name or link exists.
func TestDeploymentDocs_NamedFilesExist(t *testing.T) {
	for _, file := range [][]string{{"docs", "deployment.md"}, {"test", "docs", "deployment-checklist.md"}} {
		raw := string(testutil.MustRead(file...))
		name := strings.Join(file, "/")
		for _, m := range codePath.FindAllStringSubmatch(raw, -1) {
			if strings.ContainsAny(m[1], "*<") {
				continue
			}
			if _, err := os.Stat(testutil.Path(strings.Split(strings.TrimRight(m[1], "/"), "/")...)); err != nil {
				t.Errorf("%s names %s, which does not exist", name, m[1])
			}
		}
		dir := testutil.Path(file[:len(file)-1]...)
		for _, m := range mdLink.FindAllStringSubmatch(raw, -1) {
			if _, err := os.Stat(filepath.Join(dir, filepath.FromSlash(m[1]))); err != nil {
				t.Errorf("%s links %s, which does not exist", name, m[1])
			}
		}
	}
}

// Every link into the deployment guide, from the checklist or from the guide
// itself, names a heading the guide has.
func TestDeploymentDocs_AnchorsNameAHeading(t *testing.T) {
	anchors := headingAnchors(string(testutil.MustRead("docs", "deployment.md")))
	checks := []struct {
		file []string
		link *regexp.Regexp
	}{
		{[]string{"test", "docs", "deployment-checklist.md"}, deployLink},
		{[]string{"docs", "deployment.md"}, localLink},
	}
	for _, c := range checks {
		raw := string(testutil.MustRead(c.file...))
		for _, m := range c.link.FindAllStringSubmatch(raw, -1) {
			if !anchors[m[1]] {
				t.Errorf("%s links deployment.md#%s, which names no heading", strings.Join(c.file, "/"), m[1])
			}
		}
	}
}

// headingAnchors returns the anchors GitHub gives the headings of a Markdown
// file: lowercased, punctuation other than hyphens, spaces and underscores
// dropped, spaces turned into hyphens, and -1, -2... appended to repeats.
// Lines inside fenced code blocks are not headings.
func headingAnchors(md string) map[string]bool {
	anchors := map[string]bool{}
	seen := map[string]int{}
	fenced := false
	for _, line := range strings.Split(md, "\n") {
		line = strings.TrimRight(line, "\r")
		if strings.HasPrefix(strings.TrimSpace(line), "```") {
			fenced = !fenced
			continue
		}
		m := heading.FindStringSubmatch(line)
		if fenced || m == nil {
			continue
		}
		slug := strings.ReplaceAll(notSlug.ReplaceAllString(strings.ToLower(strings.TrimSpace(m[1])), ""), " ", "-")
		if n := seen[slug]; n > 0 {
			anchors[slug+"-"+strconv.Itoa(n)] = true
		} else {
			anchors[slug] = true
		}
		seen[slug]++
	}
	return anchors
}
