// Package config parses kaddie-tools' config.yaml, the ConfigMap the chart
// renders from tools.* (kaddie-tools tab §5). kaddie-tools trusts nothing Helm
// checked: Parse decodes strictly and repeats every structural rule of §5.3
// step 3, so a hand-edited or reconciled ConfigMap is held to the same rules
// at startup and on every reload. Problems that depend on the far side (a
// missing Secret, an unreachable server, a schema an MCP server sends) are
// not structural: the source registry reports them as unavailability.
//
// Every error is an *Error naming the key path, such as
// sources[0].tools[1].request.pathParams.
package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strings"
	"time"

	"sigs.k8s.io/yaml"
)

type SourceType string

const (
	TypeHTTP SourceType = "http"
	TypeMCP  SourceType = "mcp"
)

type AuthType string

const (
	AuthNone   AuthType = "none"
	AuthBearer AuthType = "bearer"
	AuthBasic  AuthType = "basic"
)

// Config is config.yaml after validation. Every source's limits are complete:
// a limit the file leaves out is the defaults'.
type Config struct {
	ClusterDomain string
	Defaults      Limits
	Sources       []Source
	AgentRead     AgentRead
	Proposals     Proposals
}

type AgentRead struct {
	// Ownership is cluster; git arrives with v2.
	Ownership string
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
	Name    string
	Type    SourceType
	Enabled bool
	// URL is an origin plus an optional base path, with no userinfo, query or
	// fragment.
	URL *url.URL
	// SecretDir is where the source's Secret is mounted; empty for none.
	SecretDir string
	Auth      Auth
	Headers   map[string]HeaderValue
	TLS       TLS
	Limits    Limits
	// Tools are the tools of an http source, or the overrides of an mcp source.
	Tools []Tool
}

// Auth maps each credential field to a key of the source's Secret: token for
// bearer, username and password for basic.
type Auth struct {
	Type AuthType
	Keys map[string]string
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
	// inputs, for mcp they are an overlay on the server's schema.
	Inputs   map[string]json.RawMessage
	Required []string
	// Request is an http tool's request; nil for mcp.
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

const (
	defaultClusterDomain = "cluster.local"
	// MinResultBytes leaves room for the truncation marker (§10.4).
	MinResultBytes = 1024
)

// Parse decodes and validates config.yaml. Unknown keys, duplicate keys and
// values of the wrong type are errors, as is anything §5.3 step 3 refuses.
func Parse(data []byte) (*Config, error) {
	js, err := yaml.YAMLToJSONStrict(data)
	if err != nil {
		return nil, &Error{Path: "(file)", Problem: err.Error()}
	}
	var generic any
	if err := json.Unmarshal(js, &generic); err != nil {
		return nil, &Error{Path: "(file)", Problem: err.Error()}
	}
	if generic != nil {
		if _, ok := generic.(map[string]any); !ok {
			return nil, &Error{Path: "(file)", Problem: "the document must be a mapping"}
		}
	}
	if path, ok := unknownKey(generic, reflect.TypeFor[rawConfig](), ""); ok {
		return nil, bad(path, "is not a known key")
	}
	var raw rawConfig
	dec := json.NewDecoder(bytes.NewReader(js))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&raw); err != nil && !errors.Is(err, io.EOF) {
		var te *json.UnmarshalTypeError
		if errors.As(err, &te) {
			return nil, bad(indexPath.ReplaceAllString(te.Field, "[$1]"), "must be a %s, not a JSON %s", te.Type, te.Value)
		}
		return nil, &Error{Path: "(file)", Problem: err.Error()}
	}
	return raw.resolve()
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
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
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
	if path == "" {
		return key
	}
	return path + "." + key
}

type rawConfig struct {
	ClusterDomain *string `json:"clusterDomain"`
	Defaults      struct {
		Limits rawLimits `json:"limits"`
	} `json:"defaults"`
	Sources   []rawSource `json:"sources"`
	AgentRead struct {
		Ownership *string `json:"ownership"`
	} `json:"agentRead"`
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

type rawSource struct {
	Name      string               `json:"name"`
	Type      string               `json:"type"`
	Enabled   *bool                `json:"enabled"`
	URL       string               `json:"url"`
	SecretDir string               `json:"secretDir"`
	Auth      *rawAuth             `json:"auth"`
	Headers   map[string]rawHeader `json:"headers"`
	TLS       *rawTLS              `json:"tls"`
	Limits    rawLimits            `json:"limits"`
	Tools     []rawTool            `json:"tools"`
}

type rawAuth struct {
	Type string            `json:"type"`
	Keys map[string]string `json:"keys"`
}

type rawHeader struct {
	Value     *string `json:"value"`
	SecretKey *string `json:"secretKey"`
}

type rawTLS struct {
	CAFile        string `json:"caFile"`
	ClientCertDir string `json:"clientCertDir"`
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
	c := &Config{ClusterDomain: defaultClusterDomain, AgentRead: AgentRead{Ownership: "cluster"}}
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
	if o := r.AgentRead.Ownership; o != nil {
		c.AgentRead.Ownership = *o
	}
	switch c.AgentRead.Ownership {
	case "cluster":
	case "git":
		return nil, bad("agentRead.ownership", "git ownership arrives with v2 (implementation plan T12.10); until then propose_read builds only cluster-mode read proposals")
	default:
		return nil, bad("agentRead.ownership", "must be cluster or git, got %q", c.AgentRead.Ownership)
	}
	if e := r.Proposals.ExpirySeconds; e != nil {
		if *e < 0 {
			return nil, bad("proposals.expirySeconds", "must not be negative, got %d", *e)
		}
		c.Proposals.Expiry = time.Duration(*e) * time.Second
	}
	names := map[string]int{}
	for i, rs := range r.Sources {
		path := fmt.Sprintf("sources[%d]", i)
		s, err := rs.resolve(path, c)
		if err != nil {
			return nil, err
		}
		if j, dup := names[s.Name]; dup {
			return nil, bad(path+".name", "%q is also the name of sources[%d]: source names are unique", s.Name, j)
		}
		names[s.Name] = i
		c.Sources = append(c.Sources, s)
	}
	if err := mountsOverlap(c.Sources); err != nil {
		return nil, err
	}
	return c, nil
}

// mountsOverlap refuses two sources whose mounted directories (secretDir,
// the directory of tls.caFile, tls.clientCertDir) are the same or nest: one
// source would read the other's credential. A source foo-ca and a source
// foo with a CA both resolve to .../sources/foo-ca/, for example.
func mountsOverlap(sources []Source) error {
	type mount struct {
		source int
		key    string
		dir    string
	}
	var mounts []mount
	for i, s := range sources {
		for key, dir := range map[string]string{"secretDir": s.SecretDir, "tls.caFile": dirOf(s.TLS.CAFile), "tls.clientCertDir": s.TLS.ClientCertDir} {
			if dir != "" {
				mounts = append(mounts, mount{i, key, dir})
			}
		}
	}
	sort.Slice(mounts, func(a, b int) bool {
		return mounts[a].source < mounts[b].source || mounts[a].source == mounts[b].source && mounts[a].key < mounts[b].key
	})
	for a, m := range mounts {
		for _, o := range mounts[:a] {
			if o.source != m.source && nests(o.dir, m.dir) {
				return bad(fmt.Sprintf("sources[%d].%s", m.source, m.key), "%s overlaps sources[%d].%s (%s): sources %q and %q would read each other's mounted files", m.dir, o.source, o.key, o.dir, sources[m.source].Name, sources[o.source].Name)
			}
		}
	}
	return nil
}

func dirOf(file string) string {
	if file == "" {
		return ""
	}
	return path.Dir(file)
}

func nests(a, b string) bool {
	return a == b || strings.HasPrefix(b, strings.TrimSuffix(a, "/")+"/") || strings.HasPrefix(a, strings.TrimSuffix(b, "/")+"/")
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
	case err != nil:
		return nil, bad(path, "%q is not a URL", raw)
	case u.Scheme != "https" && u.Scheme != "http":
		return nil, bad(path, "%q must start with https:// (or http:// for an in-cluster Service)", raw)
	case u.Opaque != "" || u.Host == "" || u.Hostname() == "":
		return nil, bad(path, "%q has no host", raw)
	case u.User != nil:
		return nil, bad(path, "%q holds userinfo: put credentials in the source's secret and auth", raw)
	case u.RawQuery != "" || u.ForceQuery:
		return nil, bad(path, "%q has a query: a tool's request adds query parameters", raw)
	case u.Fragment != "" || strings.Contains(raw, "#"):
		return nil, bad(path, "%q has a fragment", raw)
	case u.Scheme == "http" && !InCluster(u.Hostname(), clusterDomain):
		return nil, bad(path, "%q uses http:// to a host outside the cluster: only hosts ending in .svc or .svc.%s may use http://, anything else needs https://", raw, clusterDomain)
	}
	return u, nil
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
