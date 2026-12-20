// Package result bounds what a tool call returns to the model (kaddie-tools
// tab §10.4).
package result

import (
	"fmt"
	"strings"
	"unicode/utf8"
)

// Marker is §10.4's line, verbatim: omitted of total bytes were cut.
func Marker(omitted, total int) string {
	return fmt.Sprintf("[kaddie-tools: result truncated, %d of %d bytes omitted. Narrow the query (shorter range, more filters, a limit) to see the rest.]", omitted, total)
}

// Truncate cuts content to at most max bytes, marker included (§10.4). It
// cuts at the last whole UTF-8 character that leaves room for the marker and
// puts the marker on its own line. omitted is how many bytes of content were
// cut; zero means content came back unchanged.
func Truncate(content string, max int) (out string, omitted int) {
	total := len(content)
	if total <= max {
		return content, 0
	}
	room := max - len(Marker(total, total)) - 1
	if room < 0 {
		room = 0
	}
	keep := len(Cut(content, room))
	omitted = total - keep
	var b strings.Builder
	b.WriteString(content[:keep])
	b.WriteByte('\n')
	b.WriteString(Marker(omitted, total))
	return b.String(), omitted
}

// Cut shortens s to at most n bytes, at the last whole UTF-8 character.
func Cut(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}
