package schema

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"math"
	"slices"
	"sort"
	"strconv"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
)

// Overlaid is a tool's own schema with an installer's overlay applied
// (kaddie-tools tab §7.2, D13).
type Overlaid struct {
	// Schema is the effective schema the LLM sees, in the server's property
	// order. Fixed parameters are not in it.
	Schema json.RawMessage
	// Fixed are the parameters the overlay sets with value: MergeFixed puts
	// them into every call's arguments.
	Fixed map[string]json.RawMessage
	// Changed names the parameters the overlay touched, sorted.
	Changed []string
}

// MergeFixed is a call's arguments, the JSON object the agent sent, with an
// overlay's fixed values set. Empty or null args mean {}.
func MergeFixed(args json.RawMessage, fixed map[string]json.RawMessage) (json.RawMessage, error) {
	merged := map[string]json.RawMessage{}
	if len(bytes.TrimSpace(args)) > 0 {
		if err := json.Unmarshal(args, &merged); err != nil {
			return nil, errors.New("arguments must be a JSON object")
		}
	}
	if merged == nil {
		merged = map[string]json.RawMessage{}
	}
	maps.Copy(merged, fixed)
	return json.Marshal(merged)
}

// LoosensError is an overlay that would loosen the server's schema, or that
// uses a key §7.2's overlay table doesn't have: the tool is unavailable with
// OverlayLoosens.
type LoosensError struct {
	Param   string
	Problem string
}

func (e *LoosensError) Error() string {
	return fmt.Sprintf("overlay of parameter %s: %s", e.Param, e.Problem)
}

// overlayKeys are the keys of §7.2's overlay table.
var overlayKeys = []string{"enum", "maxItems", "maxLength", "maximum", "minimum", "pattern", "value"}

// ApplyOverlay tightens server, the inputSchema an MCP server sends or a git
// tool's from code, with inputs, a tool entry's per-parameter overlay. Every
// tightening is at or inside the server's own bound; maxItems without one is
// held to DefaultMaxItems, the cap the server's schema gets anyway. A pattern
// is checked as well as the server's. A value must pass the server's schema
// with the rest of the overlay applied; the parameter then leaves the schema
// and goes into Fixed.
// A loosening is a *LoosensError; any other error (a schema or overlay that
// isn't the JSON it must be) makes the tool SchemaInvalid.
func ApplyOverlay(server json.RawMessage, inputs map[string]json.RawMessage) (Overlaid, error) {
	if len(inputs) == 0 {
		return Overlaid{Schema: server}, nil
	}
	root, err := parseObject(server)
	if err != nil {
		return Overlaid{}, fmt.Errorf("the server's input schema: %w", err)
	}
	var props object
	if raw, ok := root.get("properties"); ok {
		if props, err = parseObject(raw); err != nil {
			return Overlaid{}, fmt.Errorf("the server's input schema properties: %w", err)
		}
	}
	out := Overlaid{Fixed: map[string]json.RawMessage{}}
	params := make([]string, 0, len(inputs))
	for p := range inputs {
		params = append(params, p)
	}
	sort.Strings(params)
	for _, p := range params {
		raw, ok := props.get(p)
		if !ok {
			return Overlaid{}, &LoosensError{p, "the server's schema has no such parameter"}
		}
		prop, err := propertyObject(raw)
		if err != nil {
			return Overlaid{}, fmt.Errorf("the server's parameter %s: %w", p, err)
		}
		value, fixed, err := tighten(p, prop, inputs[p])
		if err != nil {
			return Overlaid{}, err
		}
		props.set(p, mustMarshal(value))
		if fixed != nil {
			if err := checkFixed(root, props, p, fixed); err != nil {
				return Overlaid{}, err
			}
			out.Fixed[p] = fixed
		}
		out.Changed = append(out.Changed, p)
	}
	for p := range out.Fixed {
		props.del(p)
	}
	root.set("properties", mustMarshal(props))
	if len(out.Fixed) > 0 {
		if err := dropRequired(&root, out.Fixed); err != nil {
			return Overlaid{}, err
		}
	}
	out.Schema = mustMarshal(root)
	return out, nil
}

// tighten applies one parameter's overlay to the server's property and
// returns the property and the fixed value, if any.
func tighten(p string, prop object, raw json.RawMessage) (object, json.RawMessage, error) {
	ov, err := parseObject(raw)
	if err != nil {
		return nil, nil, fmt.Errorf("the overlay of parameter %s: %w", p, err)
	}
	var fixed json.RawMessage
	for _, m := range ov {
		switch m.key {
		case "maxLength", "maxItems":
			n, err := count(m.val)
			if err != nil {
				return nil, nil, fmt.Errorf("the overlay of parameter %s: %s %w", p, m.key, err)
			}
			bound, has := prop.get(m.key)
			limit := float64(DefaultMaxItems)
			if has {
				if limit, err = number(bound); err != nil {
					return nil, nil, fmt.Errorf("the server's parameter %s: %s %w", p, m.key, err)
				}
			} else if m.key == "maxLength" {
				limit = math.Inf(1)
			}
			if n > limit {
				return nil, nil, &LoosensError{p, fmt.Sprintf("%s %g is above the server's bound %g", m.key, n, limit)}
			}
		case "minimum", "maximum":
			n, err := number(m.val)
			if err != nil {
				return nil, nil, fmt.Errorf("the overlay of parameter %s: %s %w", p, m.key, err)
			}
			if bound, has := prop.get(m.key); has {
				b, err := number(bound)
				if err != nil {
					return nil, nil, fmt.Errorf("the server's parameter %s: %s %w", p, m.key, err)
				}
				if (m.key == "minimum" && n < b) || (m.key == "maximum" && n > b) {
					return nil, nil, &LoosensError{p, fmt.Sprintf("%s %g is outside the server's bound %g", m.key, n, b)}
				}
			}
		case "pattern":
			var s string
			if json.Unmarshal(m.val, &s) != nil {
				return nil, nil, fmt.Errorf("the overlay of parameter %s: pattern must be a string", p)
			}
			if _, has := prop.get("pattern"); has {
				allOf := []json.RawMessage{}
				if existing, ok := prop.get("allOf"); ok && json.Unmarshal(existing, &allOf) != nil {
					return nil, nil, fmt.Errorf("the server's parameter %s: allOf must be an array", p)
				}
				prop.set("allOf", mustMarshal(append(allOf, mustMarshal(map[string]json.RawMessage{"pattern": m.val}))))
				continue
			}
		case "enum":
			var vals []json.RawMessage
			if json.Unmarshal(m.val, &vals) != nil || len(vals) == 0 {
				return nil, nil, fmt.Errorf("the overlay of parameter %s: enum must be a non-empty array", p)
			}
			if existing, has := prop.get("enum"); has {
				if err := subset(p, vals, existing); err != nil {
					return nil, nil, err
				}
			}
		case "value":
			fixed = m.val
			continue
		default:
			return nil, nil, &LoosensError{p, fmt.Sprintf("%s can't be overlaid: only %s can", m.key, strings.Join(overlayKeys, ", "))}
		}
		prop.set(m.key, m.val)
	}
	return prop, fixed, nil
}

// checkFixed validates a fixed value against the server's schema with the
// overlay applied, as the only argument.
func checkFixed(root, props object, p string, fixed json.RawMessage) error {
	probe := slices.Clone(root)
	probe.set("properties", mustMarshal(props))
	probe.set("required", mustMarshal([]string{p}))
	s, err := Compile(mustMarshal(probe))
	if err != nil {
		return fmt.Errorf("the server's input schema: %w", err)
	}
	if err := s.Validate(mustMarshal(map[string]json.RawMessage{p: fixed}), 0); err != nil {
		return &LoosensError{p, "value does not pass the server's schema: " + err.Error()}
	}
	return nil
}

func dropRequired(root *object, fixed map[string]json.RawMessage) error {
	raw, ok := root.get("required")
	if !ok {
		return nil
	}
	var req []string
	if err := json.Unmarshal(raw, &req); err != nil {
		return errors.New("the server's input schema: required must be an array of strings")
	}
	req = slices.DeleteFunc(req, func(r string) bool { _, f := fixed[r]; return f })
	root.set("required", mustMarshal(req))
	return nil
}

func subset(p string, vals []json.RawMessage, server json.RawMessage) error {
	var allowed []json.RawMessage
	if json.Unmarshal(server, &allowed) != nil {
		return fmt.Errorf("the server's parameter %s: enum must be an array", p)
	}
	canon := map[string]bool{}
	for _, a := range allowed {
		c, err := canonicaljson.Transform(a)
		if err != nil {
			return fmt.Errorf("the server's parameter %s: enum: %w", p, err)
		}
		canon[string(c)] = true
	}
	for _, v := range vals {
		c, err := canonicaljson.Transform(v)
		if err != nil || !canon[string(c)] {
			return &LoosensError{p, fmt.Sprintf("enum value %s is not in the server's enum", bytes.TrimSpace(v))}
		}
	}
	return nil
}

func number(raw json.RawMessage) (float64, error) {
	var n json.Number
	if json.Unmarshal(raw, &n) != nil {
		return 0, errors.New("must be a number")
	}
	f, err := strconv.ParseFloat(n.String(), 64)
	if err != nil {
		return 0, errors.New("must be a number")
	}
	return f, nil
}

func count(raw json.RawMessage) (float64, error) {
	f, err := number(raw)
	if err != nil || f < 0 || f != math.Trunc(f) {
		return 0, errors.New("must be a non-negative integer")
	}
	return f, nil
}

// propertyObject reads a property schema; the boolean schema true is {}.
func propertyObject(raw json.RawMessage) (object, error) {
	if bytes.Equal(bytes.TrimSpace(raw), []byte("true")) {
		return object{}, nil
	}
	return parseObject(raw)
}

// object is a JSON object that keeps its members' order, so an overlaid
// schema lists its parameters as the server does.
type object []member

type member struct {
	key string
	val json.RawMessage
}

func parseObject(raw json.RawMessage) (object, error) {
	dec := json.NewDecoder(bytes.NewReader(raw))
	if t, err := dec.Token(); err != nil || t != json.Delim('{') {
		return nil, errors.New("must be a JSON object")
	}
	var o object
	for dec.More() {
		t, err := dec.Token()
		if err != nil {
			return nil, err
		}
		key, _ := t.(string)
		var v json.RawMessage
		if err := dec.Decode(&v); err != nil {
			return nil, err
		}
		if _, dup := o.get(key); dup {
			return nil, fmt.Errorf("repeats the key %q", key)
		}
		o = append(o, member{key, v})
	}
	if _, err := dec.Token(); err != nil {
		return nil, err
	}
	return o, nil
}

func (o object) get(key string) (json.RawMessage, bool) {
	for _, m := range o {
		if m.key == key {
			return m.val, true
		}
	}
	return nil, false
}

func (o *object) set(key string, val json.RawMessage) {
	for i := range *o {
		if (*o)[i].key == key {
			(*o)[i].val = val
			return
		}
	}
	*o = append(*o, member{key, val})
}

func (o *object) del(key string) {
	*o = slices.DeleteFunc(*o, func(m member) bool { return m.key == key })
}

func (o object) MarshalJSON() ([]byte, error) {
	var b bytes.Buffer
	b.WriteByte('{')
	for i, m := range o {
		if i > 0 {
			b.WriteByte(',')
		}
		k, err := json.Marshal(m.key)
		if err != nil {
			return nil, err
		}
		b.Write(k)
		b.WriteByte(':')
		if err := json.Compact(&b, m.val); err != nil {
			return nil, err
		}
	}
	b.WriteByte('}')
	return b.Bytes(), nil
}

// mustMarshal marshals values built from parsed JSON, which can't fail.
func mustMarshal(v any) json.RawMessage {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
