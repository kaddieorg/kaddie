package config

import (
	"encoding/json"
	"math"
	"regexp"
	"slices"
	"strings"
)

// keyword is a JSON Schema keyword an input in config.yaml may use, as the
// rule its value at path p must meet.
type keyword func(p string, v any) error

// httpInputKeywords are the keywords of an http tool's input (§7.3), and
// httpItemKeywords those of an array input's items.
var (
	httpItemKeywords = map[string]keyword{
		"type":        oneOf("string", "integer"),
		"description": text,
		"enum":        nonEmptyList,
		"maxLength":   count,
		"minLength":   count,
		"pattern":     pattern,
		"format":      text,
		"minimum":     number,
		"maximum":     number,
	}
	httpInputKeywords = map[string]keyword{
		"type":             oneOf("string", "integer", "number", "boolean", "array"),
		"description":      text,
		"enum":             nonEmptyList,
		"default":          anyValue,
		"maxLength":        count,
		"minLength":        count,
		"pattern":          pattern,
		"format":           text,
		"minimum":          number,
		"maximum":          number,
		"exclusiveMinimum": number,
		"exclusiveMaximum": number,
		"multipleOf":       positive,
		"items":            object(httpItemKeywords, "type"),
		"maxItems":         countUpTo(MaxHTTPArrayItems),
		"minItems":         count,
	}
)

// overlayKeywords are the keys of §7.2's overlay table. Whether an overlay
// tightens the server's schema needs the server: the registry checks that.
var overlayKeywords = map[string]keyword{
	"maxLength": count,
	"maxItems":  count,
	"minimum":   number,
	"maximum":   number,
	"pattern":   pattern,
	"enum":      nonEmptyList,
	"value":     anyValue,
}

// checkKeywords checks v, an input schema, against table: it is an object,
// every key is one of the table's keywords with a value its rule takes, and
// each of required is there.
func checkKeywords(p string, v any, table map[string]keyword, required ...string) error {
	m, ok := v.(map[string]any)
	if !ok {
		return bad(p, "must be a mapping of JSON Schema keywords")
	}
	for _, k := range sortedKeys(m) {
		rule, known := table[k]
		if !known {
			return bad(p+"."+k, "is not a keyword allowed here: use %s", strings.Join(sortedKeys(table), ", "))
		}
		if err := rule(p+"."+k, m[k]); err != nil {
			return err
		}
	}
	for _, k := range required {
		if _, ok := m[k]; !ok {
			return bad(p+"."+k, "is required")
		}
	}
	return nil
}

func anyValue(string, any) error { return nil }

func text(p string, v any) error {
	if _, ok := v.(string); !ok {
		return bad(p, "must be a string")
	}
	return nil
}

func number(p string, v any) error {
	if _, ok := v.(float64); !ok {
		return bad(p, "must be a number")
	}
	return nil
}

func positive(p string, v any) error {
	if n, ok := v.(float64); !ok || n <= 0 {
		return bad(p, "must be a number above 0")
	}
	return nil
}

func count(p string, v any) error {
	if n, ok := v.(float64); !ok || n < 0 || n != math.Trunc(n) {
		return bad(p, "must be a non-negative integer")
	}
	return nil
}

func countUpTo(maxN int) keyword {
	return func(p string, v any) error {
		if n, ok := v.(float64); !ok || n < 0 || n > float64(maxN) || n != math.Trunc(n) {
			return bad(p, "must be an integer from 0 to %d", maxN)
		}
		return nil
	}
}

func nonEmptyList(p string, v any) error {
	if l, ok := v.([]any); !ok || len(l) == 0 {
		return bad(p, "must be a non-empty list")
	}
	return nil
}

// pattern is a regular expression as the input schema compiler reads one:
// jsonschema/v6 compiles patterns with Go's regexp.
func pattern(p string, v any) error {
	s, ok := v.(string)
	if !ok {
		return bad(p, "must be a string")
	}
	if _, err := regexp.Compile(s); err != nil {
		return bad(p, "%q is not a regular expression: %v", s, err)
	}
	return nil
}

func oneOf(values ...string) keyword {
	return func(p string, v any) error {
		if s, ok := v.(string); !ok || !slices.Contains(values, s) {
			return bad(p, "must be one of %s, got %v", strings.Join(values, ", "), v)
		}
		return nil
	}
}

func object(table map[string]keyword, required ...string) keyword {
	return func(p string, v any) error { return checkKeywords(p, v, table, required...) }
}

// httpInput checks one input against §7.3 and returns its type.
func httpInput(p, name string, raw json.RawMessage) (string, error) {
	if !inputNamePattern.MatchString(name) {
		return "", bad(p, "%q is not an input name: letters, digits, _, . and -, up to 64", name)
	}
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", bad(p, "must be a mapping of JSON Schema keywords")
	}
	if err := checkKeywords(p, v, httpInputKeywords, "type"); err != nil {
		return "", err
	}
	m, _ := v.(map[string]any)
	typ, _ := m["type"].(string)
	if typ == "array" {
		for _, k := range []string{"items", "maxItems"} {
			if _, ok := m[k]; !ok {
				return "", bad(p+"."+k, "is required for an array input: items of type string or integer, and maxItems of at most %d", MaxHTTPArrayItems)
			}
		}
	}
	return typ, nil
}

// overlayInput checks one parameter's overlay in an mcp override.
func overlayInput(p string, raw json.RawMessage) error {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return bad(p, "must be a mapping of overlay keys")
	}
	return checkKeywords(p, v, overlayKeywords)
}
