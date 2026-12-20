package config

import (
	"encoding/json"
	"fmt"
	"path"
	"regexp"
	"strings"
	"unicode/utf8"

	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

var (
	// SourceNamePattern is §9.2's rule: no "_", so a wire name splits at its
	// first "__".
	SourceNamePattern = regexp.MustCompile(`^[a-z][a-z0-9-]{0,23}$`)
	dnsName           = regexp.MustCompile(`^[a-z0-9]([-a-z0-9]*[a-z0-9])?(\.[a-z0-9]([-a-z0-9]*[a-z0-9])?)*$`)
	secretKeyPattern  = regexp.MustCompile(`^[-._a-zA-Z0-9]{1,253}$`)
	headerNamePattern = regexp.MustCompile("^[!#$%&'*+\\-.^_`|~0-9A-Za-z]+$")
	inputNamePattern  = regexp.MustCompile(`^[a-zA-Z0-9_.-]{1,64}$`)
	placeholder       = regexp.MustCompile(`\{([^{}]*)\}`)
)

// forbiddenHeaders may not be set through headers (§8.1): kaddie-tools or the
// transport owns them. Any Mcp-* header is forbidden as well.
var forbiddenHeaders = []string{"Authorization", "Host", "Content-Length", "Transfer-Encoding", "Connection"}

// authKeys are the credential fields each auth type needs (§8.1).
var authKeys = map[AuthType][]string{
	AuthNone:   nil,
	AuthBearer: {"token"},
	AuthBasic:  {"password", "username"},
}

// MinHTTPDescription is the shortest description an http tool may have: the
// LLM has nothing else to go on (§7.3).
const MinHTTPDescription = 20

// MaxHTTPArrayItems caps an http array input (§7.3).
const MaxHTTPArrayItems = 20

func (r rawSource) resolve(p string, c *Config) (Source, error) {
	s := Source{Name: r.Name, Enabled: true, SecretDir: r.SecretDir}
	if !SourceNamePattern.MatchString(r.Name) {
		return s, bad(p+".name", "%q must match %s: lowercase letters, digits and -, up to 24 characters", r.Name, SourceNamePattern)
	}
	switch SourceType(r.Type) {
	case TypeHTTP, TypeMCP:
		s.Type = SourceType(r.Type)
	case "git":
		return s, bad(p+".type", "git sources arrive with v2 (implementation plan T12.1)")
	case "prometheus":
		return s, bad(p+".type", "there is no prometheus type: add a Prometheus-compatible server as an http source")
	default:
		return s, bad(p+".type", "must be mcp or http, got %q", r.Type)
	}
	if r.Enabled != nil {
		s.Enabled = *r.Enabled
	}
	var err error
	if s.URL, err = validURL(p+".url", r.URL, c.ClusterDomain); err != nil {
		return s, err
	}
	if err := mountedPath(p+".secretDir", r.SecretDir, r.SecretDir); err != nil {
		return s, err
	}
	if s.Auth, err = r.Auth.resolve(p+".auth", s.SecretDir != ""); err != nil {
		return s, err
	}
	if s.Headers, err = resolveHeaders(p+".headers", r.Headers, s.SecretDir != ""); err != nil {
		return s, err
	}
	if r.TLS != nil {
		s.TLS = TLS{CAFile: r.TLS.CAFile, ClientCertDir: r.TLS.ClientCertDir}
		if err := mountedPath(p+".tls.caFile", s.TLS.CAFile, path.Dir(s.TLS.CAFile)); err != nil {
			return s, err
		}
		if err := mountedPath(p+".tls.clientCertDir", s.TLS.ClientCertDir, s.TLS.ClientCertDir); err != nil {
			return s, err
		}
	}
	if s.Limits, err = r.Limits.resolve(p+".limits", c.Defaults); err != nil {
		return s, err
	}
	wires := map[string]int{}
	for i, rt := range r.Tools {
		tp := fmt.Sprintf("%s.tools[%d]", p, i)
		var t Tool
		if s.Type == TypeHTTP {
			t, err = rt.resolveHTTP(tp)
		} else {
			t, err = rt.resolveMCP(tp)
		}
		if err != nil {
			return s, err
		}
		wire := catalog.WireName(s.Name, t.Name)
		if j, dup := wires[wire]; dup {
			return s, bad(tp+".name", "%q has the wire name %s, as %s.tools[%d] does: wire names are unique", t.Name, wire, p, j)
		}
		if s.Type == TypeHTTP && !catalog.WireNamePattern.MatchString(wire) {
			return s, bad(tp+".name", "the wire name %s is %d characters: at most 64 are allowed (§9.2)", wire, len(wire))
		}
		wires[wire] = i
		s.Tools = append(s.Tools, t)
	}
	return s, nil
}

// SourcesRoot is where the chart mounts each source's Secret, CA bundle
// and client certificate. secretDir, tls.caFile's directory and
// tls.clientCertDir must be under it, so that a config can't make a source
// send another mounted file, such as the ServiceAccount token, as its
// credential.
const SourcesRoot = "/var/run/secrets/kaddie/sources"

var sourcesRoot = SourcesRoot

// SetSourcesRootForTest makes the rule of SourcesRoot use dir until restore
// is called. TESTS ONLY: a forbidigo rule bans it outside _test.go files.
func SetSourcesRootForTest(dir string) (restore func()) {
	prev := sourcesRoot
	sourcesRoot = dir
	return func() { sourcesRoot = prev }
}

// mountedPath checks v, a clean absolute path whose dir must be under
// sourcesRoot.
func mountedPath(p, v, dir string) error {
	if v == "" {
		return nil
	}
	if !path.IsAbs(v) || path.Clean(v) != v {
		return bad(p, "%q must be a clean absolute path", v)
	}
	if !strings.HasPrefix(dir, strings.TrimSuffix(sourcesRoot, "/")+"/") {
		return bad(p, "%q must be under %s/, where the chart mounts each source's files", v, sourcesRoot)
	}
	return nil
}

func (r *rawAuth) resolve(p string, hasSecret bool) (Auth, error) {
	if r == nil {
		return Auth{Type: AuthNone}, nil
	}
	a := Auth{Type: AuthType(r.Type), Keys: r.Keys}
	if a.Type == "" {
		a.Type = AuthNone
	}
	want, ok := authKeys[a.Type]
	switch {
	case a.Type == "oauth2":
		return a, bad(p+".type", "oauth2 arrives with v1.2: until then use a static token if the provider issues one")
	case !ok:
		return a, bad(p+".type", "must be none, bearer or basic, got %q", r.Type)
	}
	got := sortedKeys(a.Keys)
	if strings.Join(got, ",") != strings.Join(want, ",") {
		if len(want) == 0 {
			return a, bad(p+".keys", "auth type none takes no keys")
		}
		return a, bad(p+".keys", "auth type %s needs exactly the keys %s, got [%s]", a.Type, strings.Join(want, " and "), strings.Join(got, ", "))
	}
	for _, k := range got {
		if err := secretKey(p+".keys."+k, a.Keys[k], hasSecret); err != nil {
			return a, err
		}
	}
	return a, nil
}

func secretKey(p, key string, hasSecret bool) error {
	switch {
	case !secretKeyPattern.MatchString(key):
		return bad(p, "%q is not a Secret key name", key)
	case !hasSecret:
		return bad(p, "names the Secret key %q, but the source has no secret (secretDir)", key)
	}
	return nil
}

func resolveHeaders(p string, raw map[string]rawHeader, hasSecret bool) (map[string]HeaderValue, error) {
	if len(raw) == 0 {
		return nil, nil
	}
	out := make(map[string]HeaderValue, len(raw))
	for _, name := range sortedKeys(raw) {
		hp := p + "." + name
		if !headerNamePattern.MatchString(name) {
			return nil, bad(hp, "%q is not an HTTP header name", name)
		}
		for _, f := range forbiddenHeaders {
			if strings.EqualFold(name, f) {
				return nil, bad(hp, "%s may not be set through headers: use auth for credentials", name)
			}
		}
		if len(name) >= 4 && strings.EqualFold(name[:4], "mcp-") {
			return nil, bad(hp, "Mcp-* headers belong to the MCP transport and may not be set")
		}
		h := raw[name]
		switch {
		case (h.Value == nil) == (h.SecretKey == nil):
			return nil, bad(hp, "needs exactly one of value and secretKey")
		case h.Value != nil:
			if !validHeaderValue(*h.Value) {
				return nil, bad(hp+".value", "holds a control character")
			}
			out[name] = HeaderValue{Value: h.Value}
		default:
			if err := secretKey(hp+".secretKey", *h.SecretKey, hasSecret); err != nil {
				return nil, err
			}
			out[name] = HeaderValue{SecretKey: *h.SecretKey}
		}
	}
	return out, nil
}

func validHeaderValue(v string) bool {
	for i := range len(v) {
		if b := v[i]; (b < 0x20 && b != '\t') || b == 0x7f {
			return false
		}
	}
	return true
}

func (r rawTool) resolveMCP(p string) (Tool, error) {
	t := Tool{Name: r.Name, Inputs: r.Inputs}
	switch {
	case r.Name == "":
		return t, bad(p+".name", "is required: the name of the server's tool this entry overrides")
	case r.Request != nil:
		return t, bad(p+".request", "an mcp tool takes no request: the server defines how it is called")
	case len(r.Required) > 0:
		return t, bad(p+".required", "an mcp tool takes no required: the server's schema says what is required")
	}
	if r.Description != nil {
		t.Description = *r.Description
	}
	return t, nil
}

func (r rawTool) resolveHTTP(p string) (Tool, error) {
	t := Tool{Name: r.Name, Inputs: r.Inputs, Required: r.Required}
	if r.Name == "" {
		return t, bad(p+".name", "is required")
	}
	if r.Description != nil {
		t.Description = strings.TrimSpace(*r.Description)
	}
	if utf8.RuneCountInString(t.Description) < MinHTTPDescription {
		return t, bad(p+".description", "an http tool needs a description of at least %d characters: the LLM has nothing else to go on", MinHTTPDescription)
	}
	types := map[string]string{}
	for _, name := range sortedKeys(r.Inputs) {
		typ, err := httpInput(p+".inputs."+name, name, r.Inputs[name])
		if err != nil {
			return t, err
		}
		types[name] = typ
	}
	required := map[string]bool{}
	for i, name := range r.Required {
		rp := fmt.Sprintf("%s.required[%d]", p, i)
		if _, ok := types[name]; !ok {
			return t, bad(rp, "%q is not one of the tool's inputs", name)
		}
		if required[name] {
			return t, bad(rp, "%q is listed twice", name)
		}
		required[name] = true
	}
	if r.Request == nil {
		return t, bad(p+".request", "is required for an http tool: it says what kaddie-tools sends")
	}
	req, used, err := r.Request.resolve(p+".request", types, required)
	if err != nil {
		return t, err
	}
	for _, name := range sortedKeys(types) {
		if !used[name] {
			return t, bad(p+".inputs."+name, "is not used by the request: every input must appear in pathParams or queryParams")
		}
	}
	t.Request = req
	return t, nil
}

// httpInput checks one input against §7.3's types and returns its type.
func httpInput(p, name string, raw json.RawMessage) (string, error) {
	if !inputNamePattern.MatchString(name) {
		return "", bad(p, "%q is not an input name: letters, digits, _, . and -, up to 64", name)
	}
	var s struct {
		Type     any `json:"type"`
		MaxItems any `json:"maxItems"`
		Items    *struct {
			Type any `json:"type"`
		} `json:"items"`
	}
	if err := json.Unmarshal(raw, &s); err != nil {
		return "", bad(p, "must be a JSON Schema object")
	}
	typ, _ := s.Type.(string)
	switch typ {
	case "string", "integer", "number", "boolean":
		return typ, nil
	case "array":
		var item string
		if s.Items != nil {
			item, _ = s.Items.Type.(string)
		}
		if item != "string" && item != "integer" {
			return "", bad(p+".items", "an array input holds strings or integers")
		}
		n, ok := s.MaxItems.(float64)
		if !ok || n < 0 || n > MaxHTTPArrayItems || n != float64(int(n)) {
			return "", bad(p+".maxItems", "an array input needs maxItems of at most %d", MaxHTTPArrayItems)
		}
		return typ, nil
	}
	return "", bad(p+".type", "must be string, integer, number, boolean or array, got %v", s.Type)
}

func (r *rawRequest) resolve(p string, types map[string]string, required map[string]bool) (*Request, map[string]bool, error) {
	used := map[string]bool{}
	req := &Request{Path: r.Path}
	switch {
	case !strings.HasPrefix(r.Path, "/"):
		return nil, nil, bad(p+".path", "%q must start with /", r.Path)
	case strings.ContainsAny(r.Path, "?#"):
		return nil, nil, bad(p+".path", "%q may hold no query or fragment: use queryParams", r.Path)
	}
	inPath := map[string]bool{}
	for _, m := range placeholder.FindAllStringSubmatch(r.Path, -1) {
		if m[1] == "" {
			return nil, nil, bad(p+".path", "%q has an empty placeholder {}", r.Path)
		}
		inPath[m[1]] = true
	}
	if strings.ContainsAny(placeholder.ReplaceAllString(r.Path, ""), "{}") {
		return nil, nil, bad(p+".path", "%q has an unbalanced { or }", r.Path)
	}
	ref := func(rp string, rr rawRef) (ValueRef, error) {
		switch {
		case (rr.Input == nil) == (rr.Value == nil):
			return ValueRef{}, bad(rp, "needs exactly one of input and value")
		case rr.Value != nil:
			return ValueRef{Value: rr.Value}, nil
		}
		if _, ok := types[*rr.Input]; !ok {
			return ValueRef{}, bad(rp+".input", "%q is not one of the tool's inputs", *rr.Input)
		}
		used[*rr.Input] = true
		return ValueRef{Input: *rr.Input}, nil
	}
	for _, name := range sortedKeys(inPath) {
		if _, ok := r.PathParams[name]; !ok {
			return nil, nil, bad(p+".pathParams", "has no entry for the placeholder {%s} in path", name)
		}
	}
	if len(r.PathParams) > 0 {
		req.PathParams = map[string]ValueRef{}
	}
	for _, name := range sortedKeys(r.PathParams) {
		pp := p + ".pathParams." + name
		if !inPath[name] {
			return nil, nil, bad(pp, "path has no placeholder {%s}", name)
		}
		v, err := ref(pp, r.PathParams[name])
		if err != nil {
			return nil, nil, err
		}
		if v.Value != nil && (*v.Value == "" || *v.Value == "." || *v.Value == "..") {
			return nil, nil, bad(pp+".value", "is %q: a path segment can't be empty, \".\" or \"..\"", *v.Value)
		}
		if v.Input != "" {
			if !required[v.Input] {
				return nil, nil, bad(pp+".input", "%q fills a path segment, so it must be in required", v.Input)
			}
			if types[v.Input] == "array" {
				return nil, nil, bad(pp+".input", "%q is an array: a path segment takes one value", v.Input)
			}
		}
		req.PathParams[name] = v
	}
	if len(r.QueryParams) > 0 {
		req.QueryParams = map[string]ValueRef{}
	}
	for _, name := range sortedKeys(r.QueryParams) {
		qp := p + ".queryParams." + name
		if name == "" {
			return nil, nil, bad(p+".queryParams", "a query parameter needs a name")
		}
		v, err := ref(qp, r.QueryParams[name])
		if err != nil {
			return nil, nil, err
		}
		req.QueryParams[name] = v
	}
	return req, used, nil
}
