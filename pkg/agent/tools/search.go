package tools

import (
	"math"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

// Search limits (kaddie-tools tab §9.5).
const (
	MaxSearchQueryRunes = 200
	MaxSearchMatches    = 5
)

const (
	bm25K1 = 1.2
	bm25B  = 0.75
)

// Match is one tool a search found: its wire name and the first line of its
// own description.
type Match struct {
	WireName string
	Summary  string
}

// Index is a BM25 index over the catalog's deferred tools. Each tool is one
// document: its wire name, display name and own description, without the
// line kaddie-tools puts in front of every external one. Stopwords count
// neither in a document nor in a query.
type Index struct {
	docs   []doc
	df     map[string]int
	avgLen float64
}

type doc struct {
	tool api.ToolDef
	tf   map[string]int
	len  int
}

func NewIndex(tools []api.ToolDef) *Index {
	idx := &Index{df: map[string]int{}}
	total := 0
	for _, t := range tools {
		terms := terms(t.WireName + " " + t.DisplayName + " " + ownDescription(t))
		d := doc{tool: t, tf: map[string]int{}, len: len(terms)}
		for _, term := range terms {
			if d.tf[term] == 0 {
				idx.df[term]++
			}
			d.tf[term]++
		}
		idx.docs = append(idx.docs, d)
		total += d.len
	}
	if len(idx.docs) > 0 {
		idx.avgLen = float64(total) / float64(len(idx.docs))
	}
	return idx
}

// Search returns the best MaxSearchMatches tools for query, limited to source
// when it is not empty. Tools of equal score keep their catalog order. A query
// that is empty, holds no word or is longer than MaxSearchQueryRunes is
// refused with InvalidArguments; one of stopwords only matches nothing.
func (idx *Index) Search(query, source string) ([]Match, error) {
	if utf8.RuneCountInString(query) > MaxSearchQueryRunes {
		return nil, api.NewError(api.ReasonInvalidArguments, "the query is longer than 200 characters")
	}
	if len(tokens(query)) == 0 {
		return nil, api.NewError(api.ReasonInvalidArguments, "the query holds no word to search for")
	}
	terms := terms(query)
	slices.Sort(terms)
	terms = slices.Compact(terms)

	type scored struct {
		i     int
		score float64
	}
	var hits []scored
	n := float64(len(idx.docs))
	for i, d := range idx.docs {
		if source != "" && d.tool.Source != source {
			continue
		}
		var s float64
		for _, term := range terms {
			tf := float64(d.tf[term])
			if tf == 0 {
				continue
			}
			df := float64(idx.df[term])
			idf := math.Log(1 + (n-df+0.5)/(df+0.5))
			s += idf * tf * (bm25K1 + 1) / (tf + bm25K1*(1-bm25B+bm25B*float64(d.len)/idx.avgLen))
		}
		if s > 0 {
			hits = append(hits, scored{i, s})
		}
	}
	slices.SortStableFunc(hits, func(a, b scored) int {
		switch {
		case a.score > b.score:
			return -1
		case a.score < b.score:
			return 1
		}
		return 0
	})
	out := make([]Match, 0, min(len(hits), MaxSearchMatches))
	for _, h := range hits[:min(len(hits), MaxSearchMatches)] {
		t := idx.docs[h.i].tool
		out = append(out, Match{WireName: t.WireName, Summary: summaryLine(t)})
	}
	return out, nil
}

// ownDescription is the tool's description without the line kaddie-tools
// puts in front of every external one (§9.3), which is the same for every
// tool of a source.
func ownDescription(t api.ToolDef) string {
	if t.Source == "" {
		return t.Description
	}
	prefix, _ := catalog.ExternalDescription(t.Source, "")
	return strings.TrimPrefix(t.Description, prefix)
}

// summaryLine is the first non-empty line of the tool's own description.
func summaryLine(t api.ToolDef) string {
	for line := range strings.Lines(ownDescription(t)) {
		if line = strings.TrimSpace(line); line != "" {
			return line
		}
	}
	return ""
}

// stopwords match too many tools to say anything about one: common English
// words, and words every external tool's description uses.
var stopwords = map[string]bool{
	"a": true, "an": true, "the": true, "to": true, "of": true, "for": true, "in": true, "on": true,
	"and": true, "or": true, "from": true, "with": true, "by": true, "is": true, "are": true,
	"tool": true, "tools": true, "data": true, "source": true, "external": true, "read": true, "only": true,
}

// terms are text's tokens that aren't stopwords.
func terms(text string) []string {
	return slices.DeleteFunc(tokens(text), func(t string) bool { return stopwords[t] })
}

// tokens splits text into lower-case words at every character that is not a
// letter or digit, and inside camelCase names.
func tokens(text string) []string {
	var out []string
	var cur []rune
	flush := func() {
		if len(cur) > 0 {
			out = append(out, strings.ToLower(string(cur)))
			cur = cur[:0]
		}
	}
	prevLower := false
	for _, r := range text {
		switch {
		case unicode.IsUpper(r):
			if prevLower {
				flush()
			}
			cur = append(cur, r)
			prevLower = false
		case unicode.IsLetter(r) || unicode.IsDigit(r):
			cur = append(cur, r)
			prevLower = true
		default:
			flush()
			prevLower = false
		}
	}
	flush()
	return out
}
