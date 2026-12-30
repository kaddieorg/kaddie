// Package config parses kaddie-tools' config.yaml, the ConfigMap the chart
// renders from tools.* (kaddie-tools tab §5). The chart copies tools.sources
// into it as written, and kaddie-tools alone checks them: Parse decodes
// strictly and applies every structural rule of §5.3, at startup and on every
// reload.
//
// A problem inside one source makes only that source invalid: Config.Invalid
// lists it and the registry reports it unavailable with ConfigInvalid. A
// problem anywhere else (the file, clusterDomain, defaults,
// proposals) is an error for the whole file. Problems that depend on the far
// side (a missing Secret, an unreachable server, a schema an MCP server
// sends) are not structural: the source registry reports them as
// unavailability.
//
// Every error is an *Error naming the key path, such as
// sources[0].tools[1].request.pathParams.
package config

import (
	"bytes"
	"cmp"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/url"
	"os"
	"reflect"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	yaml3 "go.yaml.in/yaml/v3"
	"sigs.k8s.io/yaml"
)

type SourceType string

const (
	TypeHTTP SourceType = "http"
	TypeMCP  SourceType = "mcp"
	// TypeGit is the built-in source that reads the registered repositories.
	TypeGit SourceType = "git"
)

// GitName is the name of the git source, the only one of its type.
const GitName = "git"

// The tools of the git source.
const (
	GitListRepoFiles = "list_repo_files"
	GitReadRepoFile  = "read_repo_file"
)

type AuthType string

const (
	AuthNone   AuthType = "none"
	AuthBearer AuthType = "bearer"
	AuthBasic  AuthType = "basic"
	AuthOAuth2 AuthType = "oauth2"
)

// ClientAuth is how an oauth2 source sends its client id and secret to the
// token endpoint (RFC 6749 §2.3.1).
type ClientAuth string

const (
	ClientAuthBasic ClientAuth = "basic"
	ClientAuthPost  ClientAuth = "post"
)

// Config is config.yaml after validation. Every source's limits are complete:
// a limit the file leaves out is the defaults'.
type Config struct {
	ClusterDomain string
	Defaults      Limits
	// Sources are the valid sources and Invalid the rest, each in file order.
	// The git source comes last when the file has no entry for it.
	Sources   []Source
	Invalid   []InvalidSource
	Proposals Proposals
}

// InvalidSource is a source with a structural error. It serves nothing.
type InvalidSource struct {
	// Index is the source's position in sources.
	Index int
	// Name is the source's name, cut to catalog.MaxNameBytes, or sources[i]
	// when it has none.
	Name string
	// Type is http or mcp, or empty when the entry doesn't say one of them.
	Type SourceType
	Err  *Error
}

type Proposals struct {
	// Expiry is proposals.expirySeconds; zero means proposals never expire.
	Expiry time.Duration
}

// Limits are the caps of §10.3.
type Limits struct {
	Timeout          time.Duration
	MaxConcurrent    int
	CallsPerMinute   int
	MaxResultBytes   int
	MaxResponseBytes int
	MaxArgumentBytes int
}

type Source struct {
	// Index is the source's position in sources.
	Index   int `json:"-"`
	Name    string
	Type    SourceType
	Enabled bool
	// URL is an origin plus an optional base path, with no userinfo, query or
	// fragment; nil for git.
	URL *url.URL
	// SecretDir is where the source's Secret is mounted; empty for none.
	SecretDir string
	Auth      Auth
	Headers   map[string]HeaderValue
	TLS       TLS
	Limits    Limits
	// Tools are the tools of an http source, or the overrides of an mcp or git
	// source.
	Tools []Tool
	// Options are set for git only.
	Options GitOptions
}

// GitOptions are the caps only the git source has.
type GitOptions struct {
	// MaxFileBytes is at most the source's MaxResultBytes, so a file is never
	// cut.
	MaxFileBytes int
	MaxEntries   int
}

// Auth maps each credential field to a key of the source's Secret: token for
// bearer, username and password for basic, clientId and clientSecret for
// oauth2.
type Auth struct {
	Type AuthType
	Keys map[string]string
	// OAuth2 is set exactly when Type is AuthOAuth2.
	OAuth2 *OAuth2
}

// OAuth2 is the client-credentials grant of a source (§8.5).
type OAuth2 struct {
	// TokenURL is https, with no userinfo or fragment.
	TokenURL   *url.URL
	Scopes     []string
	Audience   string
	ClientAuth ClientAuth
}

// HeaderValue is exactly one of a fixed Value and a key of the source's Secret.
type HeaderValue struct {
	Value     *string
	SecretKey string
}

type TLS struct {
	// CAFile is a PEM bundle added to the system roots; empty for none.
	CAFile string
	// ClientCertDir holds tls.crt and tls.key for mTLS; empty for none.
	ClientCertDir string
}

type Tool struct {
	Name        string
	Description string
	// Inputs are JSON Schema properties: for http they define the tool's
	// inputs, for mcp and git they are an overlay on the tool's own schema.
	Inputs   map[string]json.RawMessage
	Required []string
	// Request is an http tool's request; nil for the other types.
	Request *Request
}

type Request struct {
	Path        string
	PathParams  map[string]ValueRef
	QueryParams map[string]ValueRef
}

// ValueRef is exactly one of an input's name and a constant Value.
type ValueRef struct {
	Input string
	Value *string
}

// Error is a structural problem with the key it was found at.
type Error struct {
	Path    string
	Problem string
}

func (e *Error) Error() string { return "config key " + e.Path + ": " + e.Problem }

func bad(path, format string, args ...any) *Error {
	return &Error{Path: path, Problem: fmt.Sprintf(format, args...)}
}

// Defaults of tools.defaults.limits, used where the file leaves a limit out.
var defaultLimits = Limits{
	Timeout: 10 * time.Second, MaxConcurrent: 4, CallsPerMinute: 60,
	MaxResultBytes: 64 << 10, MaxResponseBytes: 8 << 20, MaxArgumentBytes: 16 << 10,
}

var defaultGitOptions = GitOptions{MaxFileBytes: 64 << 10, MaxEntries: 1000}

const (
	defaultClusterDomain = "cluster.local"
	// MinResultBytes leaves room for the truncation marker (§10.4).
	MinResultBytes = 1024
)

// Parse decodes and validates config.yaml. Unknown keys, duplicate keys and
// values of the wrong type are errors, as is anything §5.3 refuses. An error
// inside a source lands in Config.Invalid; any other is returned.
func Parse(data []byte) (*Config, error) {
	rest, nodes, split := splitSources(data)
	js, err := yaml.YAMLToJSONStrict(rest)
	if err != nil {
		return nil, &Error{Path: "(file)", Problem: err.Error()}
	}
	var generic any
	if err := json.Unmarshal(js, &generic); err != nil {
		return nil, &Error{Path: "(file)", Problem: err.Error()}
	}
	doc, isMap := generic.(map[string]any)
	if generic != nil && !isMap {
		return nil, &Error{Path: "(file)", Problem: "the document must be a mapping"}
	}
	entries, isList := doc["sources"].([]any)
	if doc["sources"] != nil && !isList {
		return nil, bad("sources", "must be a list of sources")
	}
	var raw rawConfig
	if err := decodeStrict(js, generic, &raw, ""); err != nil {
		return nil, err
	}
	c, err := raw.resolve()
	if err != nil {
		return nil, err
	}
	if !split {
		c.addSources(sourceEntries(raw.Sources, entries))
		return c, nil
	}
	c.addSources(convertEntries(nodes))
	return c, nil
}

// sourceEntry is one entry of sources: its JSON and generic form, or the
// error that converting it to JSON gave.
type sourceEntry struct {
	js      json.RawMessage
	generic any
	err     *Error
	// name is the entry's name when it didn't convert.
	name string
}

func sourceEntries(raws []json.RawMessage, generics []any) []sourceEntry {
	out := make([]sourceEntry, len(raws))
	for i := range raws {
		out[i] = sourceEntry{js: raws[i], generic: generics[i]}
	}
	return out
}

// convertEntries converts each entry as YAML decoding of the whole file
// would, so that a conversion error is only that entry's.
func convertEntries(nodes []*yaml3.Node) []sourceEntry {
	out := make([]sourceEntry, len(nodes))
	for i, n := range nodes {
		p := fmt.Sprintf("sources[%d]", i)
		e := &out[i]
		e.name = nodeName(n)
		doc, err := entryYAML(n)
		if err == nil {
			e.js, err = yaml.YAMLToJSONStrict(doc)
		}
		if err == nil {
			err = json.Unmarshal(e.js, &e.generic)
		}
		if err != nil {
			e.err = bad(p, "is not valid YAML for a source: %v", err)
		}
	}
	return out
}

// decodeStrict decodes js, whose generic form is generic, into v. An error
// names the key under prefix.
func decodeStrict(js []byte, generic, v any, prefix string) *Error {
	if path, ok := unknownKey(generic, reflect.TypeOf(v), prefix); ok {
		return bad(path, "is not a known key")
	}
	dec := json.NewDecoder(bytes.NewReader(js))
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil && !errors.Is(err, io.EOF) {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			return bad(join(prefix, indexPath.ReplaceAllString(te.Field, "[$1]")), "must be a %s, not a JSON %s", te.Type, te.Value)
		}
		return &Error{Path: cmp.Or(prefix, "(file)"), Problem: err.Error()}
	}
	return nil
}

// indexPath turns encoding/json's "sources.0.url" into "sources[0].url".
var indexPath = regexp.MustCompile(`\.(\d+)\b`)

// unknownKey walks a decoded document against the type it decodes into and
// returns the path of the first key that type doesn't declare.
func unknownKey(v any, t reflect.Type, path string) (string, bool) {
	for t.Kind() == reflect.Pointer {
		t = t.Elem()
	}
	if t == reflect.TypeFor[json.RawMessage]() {
		return "", false
	}
	switch x := v.(type) {
	case map[string]any:
		keys := sortedKeys(x)
		switch t.Kind() {
		case reflect.Map:
			for _, k := range keys {
				if p, ok := unknownKey(x[k], t.Elem(), join(path, k)); ok {
					return p, true
				}
			}
		case reflect.Struct:
			fields := map[string]reflect.Type{}
			for i := range t.NumField() {
				f := t.Field(i)
				name, _, _ := strings.Cut(f.Tag.Get("json"), ",")
				fields[name] = f.Type
			}
			for _, k := range keys {
				ft, known := fields[k]
				if !known {
					return join(path, k), true
				}
				if p, ok := unknownKey(x[k], ft, join(path, k)); ok {
					return p, true
				}
			}
		}
	case []any:
		if t.Kind() == reflect.Slice {
			for i, e := range x {
				if p, ok := unknownKey(e, t.Elem(), fmt.Sprintf("%s[%d]", path, i)); ok {
					return p, true
				}
			}
		}
	}
	return "", false
}

func join(path, key string) string {
	switch {
	case path == "":
		return key
	case key == "" || strings.HasPrefix(key, "["):
		return path + key
	}
	return path + "." + key
}

type rawConfig struct {
	ClusterDomain *string `json:"clusterDomain"`
	Defaults      struct {
		Limits rawLimits `json:"limits"`
	} `json:"defaults"`
	Sources   []json.RawMessage `json:"sources"`
	Proposals struct {
		ExpirySeconds *int `json:"expirySeconds"`
	} `json:"proposals"`
}

type rawLimits struct {
	Timeout          *string `json:"timeout"`
	MaxConcurrent    *int    `json:"maxConcurrent"`
	CallsPerMinute   *int    `json:"callsPerMinute"`
	MaxResultBytes   *int    `json:"maxResultBytes"`
	MaxResponseBytes *int    `json:"maxResponseBytes"`
	MaxArgumentBytes *int    `json:"maxArgumentBytes"`
}

// rawSource is one entry of tools.sources as the installer wrote it in
// values.
type rawSource struct {
	Name    string               `json:"name"`
	Type    string               `json:"type"`
	Enabled *bool                `json:"enabled"`
	URL     string               `json:"url"`
	Secret  string               `json:"secret"`
	Auth    *rawAuth             `json:"auth"`
	Headers map[string]rawHeader `json:"headers"`
	TLS     *rawTLS              `json:"tls"`
	Limits  rawLimits            `json:"limits"`
	Tools   []rawTool            `json:"tools"`
	Options *rawGitOptions       `json:"options"`
}

type rawGitOptions struct {
	MaxFileBytes *int `json:"maxFileBytes"`
	MaxEntries   *int `json:"maxEntries"`
}

type rawAuth struct {
	Type   string            `json:"type"`
	Keys   map[string]string `json:"keys"`
	OAuth2 *rawOAuth2        `json:"oauth2"`
}

type rawOAuth2 struct {
	TokenURL   string   `json:"tokenUrl"`
	Scopes     []string `json:"scopes"`
	Audience   string   `json:"audience"`
	ClientAuth string   `json:"clientAuth"`
}

type rawHeader struct {
	Value     *string `json:"value"`
	SecretKey *string `json:"secretKey"`
}

type rawTLS struct {
	CAConfigMap      string `json:"caConfigMap"`
	CASecret         string `json:"caSecret"`
	ClientCertSecret string `json:"clientCertSecret"`
}

type rawTool struct {
	Name        string                     `json:"name"`
	Description *string                    `json:"description"`
	Inputs      map[string]json.RawMessage `json:"inputs"`
	Required    []string                   `json:"required"`
	Request     *rawRequest                `json:"request"`
}

type rawRequest struct {
	Path        string            `json:"path"`
	PathParams  map[string]rawRef `json:"pathParams"`
	QueryParams map[string]rawRef `json:"queryParams"`
}

type rawRef struct {
	Input *string `json:"input"`
	Value *string `json:"value"`
}

func (r *rawConfig) resolve() (*Config, error) {
	c := &Config{ClusterDomain: defaultClusterDomain}
	if r.ClusterDomain != nil {
		c.ClusterDomain = *r.ClusterDomain
		if !dnsName.MatchString(c.ClusterDomain) {
			return nil, bad("clusterDomain", "%q is not a DNS name such as cluster.local", c.ClusterDomain)
		}
	}
	var err error
	if c.Defaults, err = r.Defaults.Limits.resolve("defaults.limits", defaultLimits); err != nil {
		return nil, err
	}
	if e := r.Proposals.ExpirySeconds; e != nil {
		if *e < 0 {
			return nil, bad("proposals.expirySeconds", "must not be negative, got %d", *e)
		}
		c.Proposals.Expiry = time.Duration(*e) * time.Second
	}
	return c, nil
}

func (r rawLimits) resolve(path string, base Limits) (Limits, error) {
	l := base
	if r.Timeout != nil {
		d, err := time.ParseDuration(*r.Timeout)
		if err != nil {
			return l, bad(path+".timeout", "%q is not a duration such as 10s", *r.Timeout)
		}
		if d <= 0 {
			return l, bad(path+".timeout", "must be positive, got %s", *r.Timeout)
		}
		l.Timeout = d
	}
	ints := []struct {
		key string
		v   *int
		dst *int
		min int
	}{
		{"maxConcurrent", r.MaxConcurrent, &l.MaxConcurrent, 1},
		{"callsPerMinute", r.CallsPerMinute, &l.CallsPerMinute, 1},
		{"maxResultBytes", r.MaxResultBytes, &l.MaxResultBytes, MinResultBytes},
		{"maxResponseBytes", r.MaxResponseBytes, &l.MaxResponseBytes, 1},
		{"maxArgumentBytes", r.MaxArgumentBytes, &l.MaxArgumentBytes, 1},
	}
	for _, f := range ints {
		if f.v == nil {
			continue
		}
		if *f.v < f.min {
			return l, bad(path+"."+f.key, "must be at least %d, got %d", f.min, *f.v)
		}
		*f.dst = *f.v
	}
	return l, nil
}

// InCluster reports whether host is a Service name, which alone may be
// reached over plain http (§10.1): it ends in .svc or .svc.<clusterDomain>.
func InCluster(host, clusterDomain string) bool {
	h := strings.TrimSuffix(strings.ToLower(host), ".")
	for _, suffix := range []string{".svc", ".svc." + clusterDomain} {
		if rest, ok := strings.CutSuffix(h, suffix); ok && rest != "" {
			return true
		}
	}
	return false
}

func validURL(path, raw, clusterDomain string) (*url.URL, error) {
	if raw == "" {
		return nil, bad(path, "is required: the source's origin plus an optional base path")
	}
	u, err := url.Parse(raw)
	switch {
	case strings.IndexFunc(raw, func(r rune) bool { return unicode.IsSpace(r) || unicode.IsControl(r) }) >= 0:
		return nil, bad(path, "%q holds whitespace or a control character", raw)
	case err != nil:
		return nil, bad(path, "%q is not a URL", raw)
	case u.Scheme != "https" && u.Scheme != "http":
		return nil, bad(path, "%q must start with https:// (or http:// for an in-cluster Service)", raw)
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		return nil, bad(path, "%q has no host", raw)
	case u.User != nil:
		return nil, bad(path, "%q holds userinfo: put credentials in the source's secret and auth", raw)
	case !validHost(u):
		return nil, bad(path, "%q has the host %q: a host is a DNS name or an IP address", raw, u.Hostname())
	case !validPort(u):
		return nil, bad(path, "%q has the port %q: a port is a number from 1 to 65535", raw, u.Port())
	case u.RawQuery != "" || u.ForceQuery:
		return nil, bad(path, "%q has a query: a tool's request adds query parameters", raw)
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return nil, bad(path, "%q has a fragment", raw)
	case u.Scheme == "http" && !InCluster(u.Hostname(), clusterDomain):
		return nil, bad(path, "%q uses http:// to a host outside the cluster: only hosts ending in .svc or .svc.%s may use http://, anything else needs https://", raw, clusterDomain)
	}
	return u, nil
}

// urlHostName is a DNS name of any case, which takes in an IPv4 address.
var urlHostName = regexp.MustCompile(`^[A-Za-z0-9]([-A-Za-z0-9]*[A-Za-z0-9])?(\.[A-Za-z0-9]([-A-Za-z0-9]*[A-Za-z0-9])?)*$`)

func validHost(u *url.URL) bool {
	h := u.Hostname()
	if strings.HasPrefix(u.Host, "[") {
		ip := net.ParseIP(h)
		return ip != nil && strings.Contains(h, ":")
	}
	return urlHostName.MatchString(h)
}

func validPort(u *url.URL) bool {
	if strings.HasSuffix(u.Host, ":") {
		return false
	}
	p := u.Port()
	if p == "" {
		return true
	}
	n, err := strconv.Atoi(p)
	return err == nil && n >= 1 && n <= 65535
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}

// File is config.yaml as read: its path, the sha256 of its bytes and what
// they parse to.
type File struct {
	Path   string
	Hash   [sha256.Size]byte
	Config *Config
}

// Load reads and parses the file at path.
func Load(path string) (*File, error) {
	data, err := os.ReadFile(path) //nolint:gosec // G304: the path is the --config flag, set by the operator.
	if err != nil {
		return nil, fmt.Errorf("config: %w (the chart renders it from tools.* into the ConfigMap kaddie-tools)", err)
	}
	c, err := Parse(data)
	if err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	return &File{Path: path, Hash: sha256.Sum256(data), Config: c}, nil
}
