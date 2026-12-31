package redact

import (
	"regexp"
	"slices"
	"strings"
	"unicode"
)

// verdict is what the key rule says about a key.
type verdict int

const (
	// plain: no term matches; a value under it takes the signatures only.
	plain verdict = iota
	// weak: a weak term matches; a value is redacted only when it is
	// credential-shaped (a signature matches or it passes the entropy test).
	weak
	// strong: a strong term matches; a value is redacted unless empty.
	strong
	// reference: the key names a Secret instead of holding one (last word
	// ref or name), or its last word describes the value (metadataWords).
	// Its value takes the signatures only, and so do the name and key fields
	// under it.
	reference
)

// strongTerms and weakTerms are the two tiers of base §10.3, as word lists.
var (
	strongTerms = [][]string{
		{"password"}, {"passwd"}, {"pwd"}, {"secret"}, {"token"}, {"credential"}, {"credentials"},
		{"private", "key"}, {"privatekey"}, {"apikey"}, {"api", "key"}, {"access", "key"},
		{"secret", "key"}, {"dsn"}, {"kubeconfig"}, {"connection", "string"},
	}
	weakTerms = [][]string{
		{"key"}, {"auth"}, {"authorization"}, {"cert"}, {"url"}, {"uri"}, {"webhook"}, {"conn"}, {"session"}, {"signing"}, {"salt"},
	}
	// referenceWords end a key that names a Secret: tokenSecretRef,
	// passwordSecretName, secretName.
	referenceWords = map[string]bool{"ref": true, "name": true}
	// metadataWords end a key that describes a credential without holding
	// it: cert-manager.io/private-key-algorithm, privateKey.size. Not in the
	// spec; it keeps the T32 non-secret corpus intact.
	metadataWords = map[string]bool{"algorithm": true, "encoding": true, "size": true, "type": true, "length": true, "policy": true}
)

// words splits key at camelCase, _, -, . and / boundaries, lower-cased.
// "tokenSecretRef" → token secret ref; "APIKey" → api key; "PGPASSWORD" →
// pgpassword. Any other non-alphanumeric rune separates words, and so does a
// letter/digit boundary.
func words(key string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	rs := []rune(key)
	for i, r := range rs {
		if !unicode.IsLetter(r) && !unicode.IsDigit(r) {
			flush()
			continue
		}
		if len(cur) > 0 {
			prev := cur[len(cur)-1]
			switch {
			case unicode.IsDigit(prev) != unicode.IsDigit(r):
				flush()
			case unicode.IsLower(prev) && unicode.IsUpper(r):
				flush()
			case unicode.IsUpper(prev) && unicode.IsUpper(r) && i+1 < len(rs) && unicode.IsLower(rs[i+1]):
				flush()
			}
		}
		cur = append(cur, r)
	}
	flush()
	return out
}

// strongSuffixes are the strong terms joined into one word (password,
// accesskey, secretkey). A key word ending with one is strong.
var strongSuffixes = func() []string {
	var out []string
	for _, t := range strongTerms {
		out = append(out, strings.Join(t, ""))
	}
	return out
}()

// classify applies the key rule's terms to key. A term matches consecutive
// words anywhere in the key; a word ending with a joined strong term matches too
// (PGPASSWORD, clientsecret, secretkey). Reference wins, then strong, then
// weak.
func classify(key string) verdict {
	ws := words(key)
	if len(ws) == 0 {
		return plain
	}
	last := ws[len(ws)-1]
	if referenceWords[last] || metadataWords[last] {
		return reference
	}
	for _, w := range ws {
		for _, t := range strongSuffixes {
			if strings.HasSuffix(w, t) {
				return strong
			}
		}
	}
	if matchesTerms(ws, strongTerms) {
		return strong
	}
	if matchesTerms(ws, weakTerms) {
		return weak
	}
	return plain
}

// matchesTerms reports whether any term appears as consecutive words of ws.
func matchesTerms(ws []string, terms [][]string) bool {
	for _, t := range terms {
		for i := 0; i+len(t) <= len(ws); i++ {
			if slices.Equal(ws[i:i+len(t)], t) {
				return true
			}
		}
	}
	return false
}

// urlValue matches a value that is a URL: scheme://...
var urlValue = regexp.MustCompile(`^[A-Za-z][A-Za-z0-9+.-]*://`)

// keyRule returns value as the key rule leaves it under key: a strong key
// replaces the whole value with a class tag, and a weak key does so when the
// value is credential-shaped (a signature matches or it passes the entropy
// test). Anything else takes the signatures only. A URL value loses only its
// userinfo password, unless it sits under a weak or strong key and a segment
// of its path passes the entropy test: webhook URLs carry their token in the
// path, so the whole URL is tagged. An empty value and a tag are kept. The
// tag hashes the original value.
func (s *run) keyRule(key, value string, class Class) string {
	return s.rule(classify(key), value, class)
}

// shapeRule is the key rule where a person picks the keys, such as the values
// of a Helm chart: a strong key counts as a weak one, so that the value has to
// be credential-shaped too. existingSecret=db-credentials and tokenTTL=30m
// stay readable.
func (s *run) shapeRule(key, value string, class Class) string {
	v := classify(key)
	if v == strong {
		v = weak
	}
	return s.rule(v, value, class)
}

func (s *run) rule(v verdict, value string, class Class) string {
	if value == "" || tagPattern.MatchString(value) {
		return value
	}
	if urlValue.MatchString(value) {
		if (v == weak || v == strong) && secretInPath(value) {
			return s.tag(class, value)
		}
		return s.signatures(value)
	}
	switch v {
	case strong:
		return s.tag(class, value)
	case weak:
		if matchesSignature(value) || highEntropy(value) {
			return s.tag(class, value)
		}
	}
	return s.signatures(value)
}

// secretInPath reports whether a segment of the URL's path, after the host and
// before any query or fragment, passes the entropy test.
func secretInPath(u string) bool {
	rest := u[strings.Index(u, "://")+3:]
	if i := strings.IndexAny(rest, "?#"); i >= 0 {
		rest = rest[:i]
	}
	segments := strings.Split(rest, "/")
	for _, seg := range segments[1:] {
		if highEntropy(seg) {
			return true
		}
	}
	return false
}
