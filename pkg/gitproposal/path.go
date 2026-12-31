package gitproposal

import (
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"golang.org/x/text/unicode/norm"
)

const maxPathChars = 1024

// pathProblem says why p can't name a file in a repository, or "".
func pathProblem(p string) string {
	segments := strings.Split(p, "/")
	switch {
	case p == "":
		return "it is empty"
	case !utf8.ValidString(p):
		return "it is not valid UTF-8"
	case utf8.RuneCountInString(p) > maxPathChars:
		return "it is over 1024 characters"
	case strings.HasPrefix(p, "/"):
		return "it is absolute"
	case strings.Contains(p, `\`):
		return "it holds a backslash"
	case strings.ContainsFunc(p, unicode.IsControl):
		return "it holds a control character"
	case slices.Contains(segments, "."), slices.Contains(segments, ".."):
		return `it has a "." or ".." segment`
	case slices.Contains(segments, ""):
		return "it has an empty segment, or ends in a slash"
	case slices.ContainsFunc(segments, func(s string) bool { return strings.EqualFold(s, ".git") }):
		return "it has a .git segment, which git can't store"
	}
	return ""
}

// canonicalPath is the form in which paths are compared with each other and
// with the high-risk patterns, so that no spelling evades a check. Files are
// read and written at the path as it is given.
func canonicalPath(p string) string {
	p = path.Clean("/" + strings.ReplaceAll(p, `\`, "/"))
	return norm.NFC.String(strings.TrimPrefix(p, "/"))
}
