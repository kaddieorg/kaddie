package config

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/result"
	"github.com/kaddieorg/kaddie/pkg/tools/schema"
)

var (
	// SourceNamePattern is §9.2's rule: no "_", so a wire name splits at its
	// first "__", and no trailing "-", so the chart's volume name
	// source-<name> is a DNS-1123 label.
	SourceNamePattern = regexp.MustCompile(`^[a-z]([a-z0-9-]{0,22}[a-z0-9])?$`)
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
	AuthOAuth2: {"clientId", "clientSecret"},
}

// MinHTTPDescription is the shortest description an http tool may have: the
// LLM has nothing else to go on (§7.3).
const MinHTTPDescription = 20

// MaxHTTPArrayItems caps an http array input (§7.3).
const MaxHTTPArrayItems = 20

// addSources parses each entry of sources on its own. An entry with an error,
// or one that conflicts with another, goes to Invalid; the rest to Sources.
func (c *Config) addSources(entries []sourceEntry) {
	errs := make([]*Error, len(entries))
	sources := make([]Source, len(entries))
	generics := make([]any, len(entries))
	for i, e := range entries {
		generics[i] = e.generic
		if e.err != nil {
			errs[i] = e.err
			continue
		}
		p := fmt.Sprintf("sources[%d]", i)
		var err error
		sources[i], err = parseSource(p, e.js, e.generic, c)
		if err != nil {
			errs[i] = asError(p, err)
		}
	}
	conflicts(generics, errs)
	for i, e := range entries {
		if errs[i] != nil {
			name := entryName(e.generic, i)
			if e.err != nil && e.name != "" {
				name = result.Cut(e.name, catalog.MaxNameBytes)
			}
			c.Invalid = append(c.Invalid, InvalidSource{Index: i, Name: name, Type: entryType(e.generic), Err: errs[i]})
			continue
		}
		sources[i].Index = i
		c.Sources = append(c.Sources, sources[i])
	}
	if !slices.ContainsFunc(entries, sourceEntry.isGit) {
		c.Sources = append(c.Sources, Source{
			Index: len(entries), Name: GitName, Type: TypeGit, Enabled: true,
			Auth: Auth{Type: AuthNone}, Limits: c.Defaults, Options: gitDefaults(c.Defaults),
		})
	}
}

// isGit reports whether the entry stands for the git source, valid or not: a
// mistake in it takes the source offline instead of serving it without the
// installer's limits.
func (e sourceEntry) isGit() bool {
	m, _ := e.generic.(map[string]any)
	return e.name == GitName || m["name"] == GitName || m["type"] == string(TypeGit)
}

func asError(p string, err error) *Error {
	var ce *Error
	if errors.As(err, &ce) {
		return ce
	}
	return &Error{Path: p, Problem: err.Error()}
}

func parseSource(p string, js json.RawMessage, entry any, c *Config) (Source, error) {
	if _, ok := entry.(map[string]any); !ok {
		return Source{}, bad(p, "must be a mapping")
	}
	var r rawSource
	if err := decodeStrict(js, entry, &r, p); err != nil {
		return Source{}, err
	}
	return r.resolve(p, c)
}

// entryName is what the catalog and the logs call an entry: its name, or
// sources[i] when it has none.
func entryName(entry any, i int) string {
	if m, ok := entry.(map[string]any); ok {
		if n, ok := m["name"].(string); ok && n != "" {
			return result.Cut(n, catalog.MaxNameBytes)
		}
	}
	return fmt.Sprintf("sources[%d]", i)
}

func entryType(entry any) SourceType {
	m, _ := entry.(map[string]any)
	if t := m["type"]; t == string(TypeHTTP) || t == string(TypeMCP) {
		return SourceType(t.(string))
	}
	return ""
}

// conflicts sets the error of every entry that shares its name with another,
// or whose mounted directory is another's: one source would read the other's
// credential. A source foo-ca and a source foo with a CA both mount
// .../sources/foo-ca/, for example. It reads the entries as the chart's
// kaddie.tools.sourceMounts does, whether or not they are valid, so a
// directory the chart gave one entry is never another valid source's.
func conflicts(entries []any, errs []*Error) {
	byName := map[string][]int{}
	for i, e := range entries {
		if m, ok := e.(map[string]any); ok {
			if n, ok := m["name"].(string); ok && n != "" {
				byName[n] = append(byName[n], i)
			}
		}
	}
	for i, e := range entries {
		m, _ := e.(map[string]any)
		n, _ := m["name"].(string)
		same := byName[n]
		if len(same) < 2 || errs[i] != nil {
			continue
		}
		var others []string
		for _, j := range same {
			if j != i {
				others = append(others, fmt.Sprintf("sources[%d]", j))
			}
		}
		errs[i] = bad(fmt.Sprintf("sources[%d].name", i), "%q is also the name of %s: source names are unique, so none of them is served", n, strings.Join(others, ", "))
	}
	type owner struct {
		source int
		key    string
	}
	byDir := map[string][]owner{}
	var dirs []string
	for i, e := range entries {
		for _, m := range Mounts(e) {
			if byDir[m.Dir] == nil {
				dirs = append(dirs, m.Dir)
			}
			byDir[m.Dir] = append(byDir[m.Dir], owner{i, m.Key})
		}
	}
	for _, dir := range dirs {
		owners := byDir[dir]
		if len(owners) < 2 {
			continue
		}
		for _, o := range owners {
			if errs[o.source] != nil {
				continue
			}
			var others []string
			for _, x := range owners {
				if x.source != o.source {
					others = append(others, fmt.Sprintf("sources[%d].%s", x.source, x.key))
				}
			}
			errs[o.source] = bad(fmt.Sprintf("sources[%d].%s", o.source, o.key), "mounts at %s, as %s does: the sources would read each other's mounted files, so neither is served", dir, strings.Join(others, ", "))
		}
	}
}

// Mount is one directory the chart mounts for a source: Key is the values
// key that names the Secret or ConfigMap.
type Mount struct {
	Key string
	Dir string
}

// Mounts are the directories the chart's kaddie.tools.sourceMounts mounts for
// one entry of tools.sources, with the same guards: none for an entry that
// isn't a mapping or whose name breaks SourceNamePattern, and none for a
// Secret or ConfigMap name that isn't a Kubernetes object name.
func Mounts(entry any) []Mount {
	m, _ := entry.(map[string]any)
	name, _ := m["name"].(string)
	if !SourceNamePattern.MatchString(name) {
		return nil
	}
	dir := sourceDir(name)
	named := func(v any) bool {
		s, ok := v.(string)
		return ok && objectName(s)
	}
	var out []Mount
	if named(m["secret"]) {
		out = append(out, Mount{"secret", dir})
	}
	tls, _ := m["tls"].(map[string]any)
	switch {
	case named(tls["caConfigMap"]):
		out = append(out, Mount{"tls.caConfigMap", dir + "-ca"})
	case named(tls["caSecret"]):
		out = append(out, Mount{"tls.caSecret", dir + "-ca"})
	}
	if named(tls["clientCertSecret"]) {
		out = append(out, Mount{"tls.clientCertSecret", dir + "-client"})
	}
	return out
}

func sourceDir(name string) string {
	return strings.TrimSuffix(sourcesRoot, "/") + "/" + name
}

// objectName reports whether s is a Kubernetes object name (a DNS-1123
// subdomain), as a Secret or ConfigMap name must be.
func objectName(s string) bool {
	return len(s) <= 253 && dnsName.MatchString(s)
}

func checkObjectName(p, v string) error {
	if v != "" && !objectName(v) {
		return bad(p, "%q is not a Kubernetes object name: lowercase letters, digits, - and ., up to 253 characters", v)
	}
	return nil
}

// resolve checks a source and derives its mounted paths from its name, as
// the chart mounts them: the Secret at <root>/<name>, the CA bundle at
// <root>/<name>-ca/ca.crt and the client certificate in <root>/<name>-client.
func (r rawSource) resolve(p string, c *Config) (Source, error) {
	s := Source{Name: r.Name, Enabled: true}
	switch {
	case r.Name == "":
		return s, bad(p+".name", "is required")
	case !SourceNamePattern.MatchString(r.Name):
		return s, bad(p+".name", "%q must match %s: lowercase letters, digits and -, up to 24 characters, starting with a letter and not ending in -", r.Name, SourceNamePattern)
	}
	switch SourceType(r.Type) {
	case TypeHTTP, TypeMCP, TypeGit:
		s.Type = SourceType(r.Type)
	case "prometheus":
		return s, bad(p+".type", "there is no prometheus type: add a Prometheus-compatible server as an http source")
	default:
		return s, bad(p+".type", "must be mcp, http or git, got %q", r.Type)
	}
	if r.Enabled != nil {
		s.Enabled = *r.Enabled
	}
	if s.Type == TypeGit {
		return r.resolveGit(p, s, c.Defaults)
	}
	switch {
	case r.Name == GitName:
		return s, bad(p+".name", "%q is the name of the built-in git source: give this source another", r.Name)
	case r.Options != nil:
		return s, bad(p+".options", "is only for the git source")
	}
	var err error
	if s.URL, err = validURL(p+".url", r.URL, c.ClusterDomain); err != nil {
		return s, err
	}
	dir := sourceDir(r.Name)
	if err := checkObjectName(p+".secret", r.Secret); err != nil {
		return s, err
	}
	if r.Secret != "" {
		s.SecretDir = dir
	}
	if s.Auth, err = r.Auth.resolve(p+".auth", r.Secret != ""); err != nil {
		return s, err
	}
	if s.Headers, err = resolveHeaders(p+".headers", r.Headers, r.Secret != ""); err != nil {
		return s, err
	}
	if t := r.TLS; t != nil {
		for _, f := range []struct{ key, v string }{{"caConfigMap", t.CAConfigMap}, {"caSecret", t.CASecret}, {"clientCertSecret", t.ClientCertSecret}} {
			if err := checkObjectName(p+".tls."+f.key, f.v); err != nil {
				return s, err
			}
		}
		if t.CAConfigMap != "" && t.CASecret != "" {
			return s, bad(p+".tls.caSecret", "is set as well as tls.caConfigMap: give the CA bundle in one of them")
		}
		if t.CAConfigMap != "" || t.CASecret != "" {
			s.TLS.CAFile = dir + "-ca/ca.crt"
		}
		if t.ClientCertSecret != "" {
			s.TLS.ClientCertDir = dir + "-client"
		}
	}
	if s.Limits, err = r.Limits.resolve(p+".limits", c.Defaults); err != nil {
		return s, err
	}
	s.Tools, err = r.resolveTools(p, s)
	return s, err
}

// resolveGit checks the entry of the git source. Its hosts and credentials
// come from the git credentials Secret and its repositories from the
// SREConfig, so it takes none of the keys that name a destination.
func (r rawSource) resolveGit(p string, s Source, defaults Limits) (Source, error) {
	if r.Name != GitName {
		return s, bad(p+".name", "the git source is built in and named %q, got %q", GitName, r.Name)
	}
	for _, f := range []struct {
		key string
		set bool
	}{{"url", r.URL != ""}, {"secret", r.Secret != ""}, {"auth", r.Auth != nil}, {"headers", r.Headers != nil}, {"tls", r.TLS != nil}} {
		if f.set {
			return s, bad(p+"."+f.key, "is not for the git source: its credentials are the keys of the git credentials Secret and its repositories are registered in the SREConfig")
		}
	}
	s.Auth.Type = AuthNone
	var err error
	if s.Limits, err = r.Limits.resolve(p+".limits", defaults); err != nil {
		return s, err
	}
	if s.Options, err = r.Options.resolve(p+".options", s.Limits); err != nil {
		return s, err
	}
	s.Tools, err = r.resolveTools(p, s)
	return s, err
}

func gitDefaults(l Limits) GitOptions {
	o := defaultGitOptions
	o.MaxFileBytes = min(o.MaxFileBytes, l.MaxResultBytes)
	return o
}

func (r *rawGitOptions) resolve(p string, l Limits) (GitOptions, error) {
	o := gitDefaults(l)
	if r == nil {
		return o, nil
	}
	if v := r.MaxFileBytes; v != nil {
		switch {
		case *v < 1:
			return o, bad(p+".maxFileBytes", "must be at least 1, got %d", *v)
		case *v > l.MaxResultBytes:
			return o, bad(p+".maxFileBytes", "%d is over the source's limits.maxResultBytes of %d, which would cut a file", *v, l.MaxResultBytes)
		}
		o.MaxFileBytes = *v
	}
	if v := r.MaxEntries; v != nil {
		if *v < 1 {
			return o, bad(p+".maxEntries", "must be at least 1, got %d", *v)
		}
		o.MaxEntries = *v
	}
	return o, nil
}

func (r rawSource) resolveTools(p string, s Source) ([]Tool, error) {
	var tools []Tool
	wires := map[string]int{}
	for i, rt := range r.Tools {
		tp := fmt.Sprintf("%s.tools[%d]", p, i)
		var t Tool
		var err error
		if s.Type == TypeHTTP {
			t, err = rt.resolveHTTP(tp)
		} else {
			t, err = rt.resolveOverride(tp, s.Type)
		}
		if err != nil {
			return nil, err
		}
		wire := catalog.WireName(s.Name, t.Name)
		if j, dup := wires[wire]; dup {
			return nil, bad(tp+".name", "%q has the wire name %s, as %s.tools[%d] does: wire names are unique", t.Name, wire, p, j)
		}
		if s.Type == TypeHTTP && !catalog.WireNamePattern.MatchString(wire) {
			return nil, bad(tp+".name", "the wire name %s is %d characters: at most 64 are allowed (§9.2)", wire, len(wire))
		}
		wires[wire] = i
		tools = append(tools, t)
	}
	return tools, nil
}

// SourcesRoot is where the chart mounts each source's Secret, CA bundle
// and client certificate, one directory per source named after it.
const SourcesRoot = "/var/run/secrets/kaddie/sources"

var sourcesRoot = SourcesRoot

// SetSourcesRootForTest makes sources mount under dir until restore is
// called. TESTS ONLY: a forbidigo rule bans it outside _test.go files.
func SetSourcesRootForTest(dir string) (restore func()) {
	prev := sourcesRoot
	sourcesRoot = dir
	return func() { sourcesRoot = prev }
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
	if !ok {
		return a, bad(p+".type", "must be none, bearer, basic or oauth2, got %q", r.Type)
	}
	switch {
	case a.Type == AuthOAuth2 && r.OAuth2 == nil:
		return a, bad(p+".oauth2", "is required for auth type oauth2: it says where to request the token")
	case a.Type != AuthOAuth2 && r.OAuth2 != nil:
		return a, bad(p+".oauth2", "is only for auth type oauth2")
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
	if r.OAuth2 != nil {
		o, err := r.OAuth2.resolve(p + ".oauth2")
		if err != nil {
			return a, err
		}
		a.OAuth2 = o
	}
	return a, nil
}

// scopeToken is RFC 6749 §3.3's: printable ASCII but space, " and \.
var scopeToken = regexp.MustCompile(`^[\x21\x23-\x5b\x5d-\x7e]+$`)

func (r *rawOAuth2) resolve(p string) (*OAuth2, error) {
	u, err := tokenURL(p+".tokenUrl", r.TokenURL)
	if err != nil {
		return nil, err
	}
	o := &OAuth2{TokenURL: u, Scopes: r.Scopes, Audience: r.Audience, ClientAuth: ClientAuth(r.ClientAuth)}
	for i, s := range o.Scopes {
		if !scopeToken.MatchString(s) {
			return nil, bad(fmt.Sprintf("%s.scopes[%d]", p, i), "%q is not a scope: one scope per entry, with no spaces", s)
		}
	}
	switch o.ClientAuth {
	case "":
		o.ClientAuth = ClientAuthBasic
	case ClientAuthBasic, ClientAuthPost:
	default:
		return nil, bad(p+".clientAuth", "must be basic or post, got %q", r.ClientAuth)
	}
	return o, nil
}

// tokenURL checks an oauth2 tokenUrl. Unlike a source's url it is https even
// for a Service, since it carries the client secret, and it may hold a query.
// Its errors don't repeat the value, which may hold a credential.
func tokenURL(path, raw string) (*url.URL, error) {
	if raw == "" {
		return nil, bad(path, "is required: the https URL of the token endpoint")
	}
	u, err := url.Parse(raw)
	switch {
	case strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return nil, bad(path, "holds whitespace or a control character")
	case err != nil:
		return nil, bad(path, "is not a URL")
	case u.Scheme != "https":
		return nil, bad(path, "must start with https://, also for an in-cluster Service: the request carries the client secret")
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "" || !validHost(u) || !validPort(u):
		return nil, bad(path, "has no valid host and port")
	case u.User != nil:
		return nil, bad(path, "holds userinfo: put credentials in the source's secret and auth.keys")
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return nil, bad(path, "has a fragment")
	}
	return u, nil
}

func secretKey(p, key string, hasSecret bool) error {
	switch {
	case !secretKeyPattern.MatchString(key):
		return bad(p, "%q is not a Secret key name", key)
	case !hasSecret:
		return bad(p, "names the Secret key %q, but the source sets no secret", key)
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

// resolveOverride checks an entry that overrides a tool of an mcp server or
// of the git source.
func (r rawTool) resolveOverride(p string, typ SourceType) (Tool, error) {
	t := Tool{Name: r.Name, Inputs: r.Inputs}
	switch {
	case r.Name == "":
		return t, bad(p+".name", "is required: the name of the tool this entry overrides")
	case typ == TypeGit && r.Name != GitListRepoFiles && r.Name != GitReadRepoFile:
		return t, bad(p+".name", "%q is not a tool of the git source: it has %s and %s", r.Name, GitListRepoFiles, GitReadRepoFile)
	case r.Request != nil:
		return t, bad(p+".request", "is only for http tools: this tool already defines how it is called")
	case len(r.Required) > 0:
		return t, bad(p+".required", "is only for http tools: this tool's own schema says what is required")
	}
	if r.Description != nil {
		if *r.Description == "" {
			return t, bad(p+".description", "is empty: leave it out to keep the tool's own description")
		}
		t.Description = *r.Description
	}
	for _, name := range sortedKeys(r.Inputs) {
		if err := overlayInput(p+".inputs."+name, r.Inputs[name]); err != nil {
			return t, err
		}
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
	in, err := t.HTTPInputSchema()
	if err == nil {
		_, err = schema.CompileExternal(in)
	}
	if err != nil {
		return t, bad(p+".inputs", "%v", err)
	}
	return t, nil
}

// HTTPInputSchema is an http tool's input schema: its inputs, closed (§9.4).
func (t Tool) HTTPInputSchema() (json.RawMessage, error) {
	props := t.Inputs
	if props == nil {
		props = map[string]json.RawMessage{}
	}
	return json.Marshal(struct {
		Type                 string                     `json:"type"`
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required,omitempty"`
		AdditionalProperties bool                       `json:"additionalProperties"`
	}{"object", props, t.Required, false})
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
