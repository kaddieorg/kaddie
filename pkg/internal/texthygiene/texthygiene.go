// Package texthygiene finds what must not be in text the agent drafted
// without a reviewer being told (base §6.2, GitOps §7.1.2 item 4).
package texthygiene

import (
	"strings"
	"unicode"
)

// redactedMarker starts every placeholder the redactor writes in place of a
// secret value.
const redactedMarker = "<redacted:"

// Redacted reports whether s holds a redaction placeholder.
func Redacted(s string) bool { return strings.Contains(s, redactedMarker) }

// Invisible reports whether s holds a Unicode format (Cf) or private use (Co)
// character. A byte-order mark is a Cf character.
func Invisible(s string) bool {
	return strings.ContainsFunc(s, func(r rune) bool {
		return unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Co, r)
	})
}
