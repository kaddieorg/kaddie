package http

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
)

var placeholder = regexp.MustCompile(`\{([^{}]*)\}`)

// target is a tool's request template (§7.3): the source's url, the path with
// its placeholders, and the query parameters.
type target struct {
	// prefix is the source's origin and base path, escaped, with no trailing /.
	prefix string
	path   []part
	query  map[string]config.ValueRef
	// defaults are the inputs' JSON Schema defaults, sent when the model
	// leaves an input out.
	defaults map[string]json.RawMessage
}

// part is an escaped piece of the path, or with input set, the input whose
// value fills a segment.
type part struct {
	literal string
	input   string
}

func newTarget(base *url.URL, t config.Tool) (target, error) {
	tg := target{
		prefix:   base.Scheme + "://" + base.Host + strings.TrimSuffix(base.EscapedPath(), "/"),
		query:    t.Request.QueryParams,
		defaults: map[string]json.RawMessage{},
	}
	path := t.Request.Path
	last := 0
	for _, m := range placeholder.FindAllStringSubmatchIndex(path, -1) {
		tg.path = append(tg.path, part{literal: escapeLiteral(path[last:m[0]])})
		ref := t.Request.PathParams[path[m[2]:m[3]]]
		if ref.Value != nil {
			if dotSegment(*ref.Value) {
				return tg, fmt.Errorf("the path parameter %s is %q: a path segment can't be empty, \".\" or \"..\"", path[m[2]:m[3]], *ref.Value)
			}
			tg.path = append(tg.path, part{literal: escapeSegment(*ref.Value)})
		} else {
			tg.path = append(tg.path, part{input: ref.Input})
		}
		last = m[1]
	}
	tg.path = append(tg.path, part{literal: escapeLiteral(path[last:])})
	for name, raw := range t.Inputs {
		var s struct {
			Default json.RawMessage `json:"default"`
		}
		if err := json.Unmarshal(raw, &s); err != nil {
			return tg, fmt.Errorf("input %s: %w", name, err)
		}
		if len(s.Default) > 0 && string(s.Default) != "null" {
			tg.defaults[name] = s.Default
		}
	}
	return tg, nil
}

// url is the request URL for one call's arguments.
func (tg target) url(args map[string]json.RawMessage) (string, error) {
	var b strings.Builder
	b.WriteString(tg.prefix)
	for _, p := range tg.path {
		if p.input == "" {
			b.WriteString(p.literal)
			continue
		}
		vals, err := tg.values(p.input, args)
		if err != nil {
			return "", err
		}
		if len(vals) != 1 || dotSegment(vals[0]) {
			return "", invalid(p.input, "fills a path segment, so it needs one value that isn't empty, . or ..")
		}
		b.WriteString(escapeSegment(vals[0]))
	}
	q := url.Values{}
	for name, ref := range tg.query {
		if ref.Value != nil {
			q.Add(name, *ref.Value)
			continue
		}
		vals, err := tg.values(ref.Input, args)
		if err != nil {
			return "", err
		}
		for _, v := range vals {
			q.Add(name, v)
		}
	}
	if len(q) > 0 {
		b.WriteString("?" + q.Encode())
	}
	return b.String(), nil
}

// values are the input's value as the model sent it, else its default, as
// strings: an array gives one per item, an input with neither gives none.
func (tg target) values(input string, args map[string]json.RawMessage) ([]string, error) {
	raw, ok := args[input]
	if !ok {
		if raw, ok = tg.defaults[input]; !ok {
			return nil, nil
		}
	}
	d := json.NewDecoder(bytes.NewReader(raw))
	d.UseNumber()
	var v any
	if err := d.Decode(&v); err != nil {
		return nil, invalid(input, "is not JSON")
	}
	items, isArray := v.([]any)
	if !isArray {
		items = []any{v}
	}
	out := make([]string, 0, len(items))
	for _, item := range items {
		s, err := scalar(item)
		if err != nil {
			return nil, invalid(input, err.Error())
		}
		out = append(out, s)
	}
	return out, nil
}

// plainDecimal is a JSON number without an exponent, which goes out as the
// model wrote it.
var plainDecimal = regexp.MustCompile(`^-?[0-9]+(\.[0-9]+)?$`)

func scalar(v any) (string, error) {
	switch x := v.(type) {
	case string:
		return x, nil
	case bool:
		return strconv.FormatBool(x), nil
	case json.Number:
		if plainDecimal.MatchString(x.String()) {
			return x.String(), nil
		}
		f, err := x.Float64()
		if err != nil {
			return "", fmt.Errorf("holds the number %s, which is out of range", x)
		}
		return strconv.FormatFloat(f, 'f', -1, 64), nil
	}
	return "", errors.New("must be a string, number, boolean or an array of them")
}

func invalid(input, problem string) *api.Error {
	return api.NewError(api.ReasonInvalidArguments, input+": "+problem)
}

func dotSegment(v string) bool { return v == "" || v == "." || v == ".." }

func unreserved(c byte) bool {
	return 'a' <= c && c <= 'z' || 'A' <= c && c <= 'Z' || '0' <= c && c <= '9' || c == '-' || c == '.' || c == '_' || c == '~'
}

func isHex(c byte) bool {
	return '0' <= c && c <= '9' || 'a' <= c && c <= 'f' || 'A' <= c && c <= 'F'
}

// escapeSegment percent-encodes every byte but RFC 3986's unreserved ones, so
// a value fills exactly one segment: /, ?, #, @ and % are all escaped.
func escapeSegment(v string) string {
	var b strings.Builder
	for i := range len(v) {
		if c := v[i]; unreserved(c) {
			b.WriteByte(c)
		} else {
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}

// escapeLiteral keeps the installer's path text as written where it is
// already a valid URL path, and escapes any byte that isn't.
func escapeLiteral(s string) string {
	var b strings.Builder
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '%' && i+2 < len(s) && isHex(s[i+1]) && isHex(s[i+2]),
			c == '/', unreserved(c), strings.IndexByte("!$&'()*+,;=:@", c) >= 0:
			b.WriteByte(c)
		default:
			fmt.Fprintf(&b, "%%%02X", c)
		}
	}
	return b.String()
}
