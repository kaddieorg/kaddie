package proxy

import (
	"net/http"
	"net/url"
	"slices"
	"strings"
)

// Refusals. The names are stable: they are logged beside the NotAllowed code.
const (
	RefusedImpersonate    = "ImpersonateHeader"
	RefusedMethod         = "Method"
	RefusedPath           = "MalformedPath"
	RefusedUnknownPrefix  = "UnknownPrefix"
	RefusedSecrets        = "Secrets"
	RefusedSubresource    = "ForbiddenSubresource"
	RefusedDeleteColl     = "DeleteCollection"
	RefusedLegacy         = "LegacyPath"
	RefusedDryRun         = "DryRunValue"
	RefusedNotOnAllowlist = "NotOnAllowlist"
)

// Rules that admit a request, in the order they are tried.
const (
	RuleDiscovery    = "Discovery"
	RuleReadKaddie   = "ReadKaddie"
	RuleRead         = "Read"
	RuleAccessReview = "AccessReview"
	RuleDryRunEditor = "DryRunEditor"
	RuleWriteEditor  = "WriteEditor"
)

const (
	kaddieGroup   = "kaddie.org"
	rbacGroup     = "rbac.authorization.k8s.io"
	authzGroup    = "authorization.k8s.io"
	agentReadRole = "kaddie-agent-read"
)

// Kind says what a kube path addresses.
type Kind int

const (
	// KindDiscovery is /api, /apis, /api/v1, /apis/{group}, /apis/{group}/{version}.
	KindDiscovery Kind = iota + 1
	// KindOpenAPI is /openapi/v3 and below.
	KindOpenAPI
	// KindResource is a resource, a collection or a subresource.
	KindResource
)

// Target is a parsed kube path. Segments are the unescaped path segments the
// proxy forwards, so what is classified is exactly what is sent.
type Target struct {
	Kind        Kind
	Group       string // "" is the core group
	Version     string
	Namespace   string
	Resource    string
	Name        string // "" addresses the collection
	Subresource string
	Segments    []string
}

// Collection reports whether the path addresses a collection.
func (t Target) Collection() bool { return t.Kind == KindResource && t.Name == "" }

// Request is what Classify sees of an incoming request.
type Request struct {
	Method string
	// Path is the escaped kube path, for example /api/v1/namespaces/a/pods,
	// with the /api/k8s prefix already removed.
	Path   string
	Query  url.Values
	Header http.Header
}

// Decision is Classify's answer.
type Decision struct {
	Allowed bool
	// Rule names the rule that admitted the request, or the reason it was refused.
	Rule string
	// Message explains a refusal in plain text, with nothing from the request.
	Message string
	Target  Target
}

func refuse(rule, message string, t Target) Decision {
	return Decision{Rule: rule, Message: message, Target: t}
}

type dryRunMode int

const (
	dryRunNone dryRunMode = iota
	dryRunAll
	dryRunInvalid
)

func dryRunOf(q url.Values) dryRunMode {
	v, ok := q["dryRun"]
	switch {
	case !ok:
		return dryRunNone
	case len(v) == 1 && v[0] == "All":
		return dryRunAll
	}
	return dryRunInvalid
}

type rule struct {
	name    string
	methods []string
	dryRun  dryRunMode
	matches func(t Target, method string) bool
}

var forbiddenSubresources = []string{"exec", "attach", "portforward", "proxy"}

// ForbiddenSubresource reports whether the subresource is one kaddie-ui never
// sends to the kube-apiserver for anyone.
func ForbiddenSubresource(sub string) bool { return slices.Contains(forbiddenSubresources, sub) }

func editorTarget(t Target, method string) bool {
	if t.Kind != KindResource || t.Subresource != "" {
		return false
	}
	switch {
	case t.Group == kaddieGroup && (t.Resource == "sretriggers" || t.Resource == "sreconfigs") && t.Namespace == "":
		if method == http.MethodPost {
			return t.Name == ""
		}
		return t.Name != ""
	case t.Group == rbacGroup && t.Resource == "clusterroles" && t.Namespace == "" && t.Name == agentReadRole:
		// A POST names the role in its body, which the proxy cannot see.
		return method == http.MethodPut || method == http.MethodPatch
	}
	return false
}

var writeMethods = []string{http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}

var rules = []rule{
	{
		name: RuleDiscovery, methods: []string{http.MethodGet},
		matches: func(t Target, _ string) bool { return t.Kind == KindDiscovery || t.Kind == KindOpenAPI },
	},
	{
		name: RuleReadKaddie, methods: []string{http.MethodGet},
		matches: func(t Target, _ string) bool {
			return t.Kind == KindResource && t.Group == kaddieGroup && (t.Subresource == "" || t.Subresource == "status")
		},
	},
	{
		name: RuleRead, methods: []string{http.MethodGet},
		matches: func(t Target, _ string) bool {
			if t.Kind != KindResource {
				return false
			}
			switch t.Subresource {
			case "", "status":
				return true
			case "log":
				return t.Group == "" && t.Resource == "pods"
			}
			return false
		},
	},
	{
		name: RuleAccessReview, methods: []string{http.MethodPost},
		matches: func(t Target, _ string) bool {
			return t.Kind == KindResource && t.Group == authzGroup && t.Version == "v1" && t.Namespace == "" &&
				t.Name == "" && t.Subresource == "" && (t.Resource == "selfsubjectaccessreviews" || t.Resource == "selfsubjectrulesreviews")
		},
	},
	{name: RuleDryRunEditor, methods: writeMethods, dryRun: dryRunAll, matches: editorTarget},
	{name: RuleWriteEditor, methods: writeMethods, dryRun: dryRunNone, matches: editorTarget},
}

// Classify applies the allowlist of Appendix A to r.
func Classify(r Request) Decision {
	if hasImpersonation(r.Header) {
		return refuse(RefusedImpersonate, "Impersonate-* headers are never forwarded", Target{})
	}
	if !slices.Contains([]string{http.MethodGet, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete}, r.Method) {
		return refuse(RefusedMethod, "only GET, POST, PUT, PATCH and DELETE are forwarded", Target{})
	}
	t, ok := parsePath(r.Path)
	if !ok {
		return refuse(RefusedPath, "the path is not a Kubernetes API path this proxy forwards", Target{})
	}
	if t.Kind == KindOpenAPI || t.Kind == KindDiscovery {
		if r.Method != http.MethodGet {
			return refuse(RefusedNotOnAllowlist, "discovery and OpenAPI documents are read-only", t)
		}
	}
	if t.Kind == KindResource {
		switch {
		case t.Resource == "secrets":
			return refuse(RefusedSecrets, "secrets are never forwarded", t)
		case ForbiddenSubresource(t.Subresource):
			return refuse(RefusedSubresource, "exec, attach, portforward and proxy subresources are never forwarded", t)
		case t.Resource == "proxy" || t.Resource == "watch" || t.Resource == "redirect":
			return refuse(RefusedLegacy, "the legacy proxy, watch and redirect paths are never forwarded", t)
		case r.Method == http.MethodDelete && t.Collection():
			return refuse(RefusedDeleteColl, "deletecollection is never forwarded", t)
		}
	}
	dry := dryRunNone
	if slices.Contains(writeMethods, r.Method) {
		if dry = dryRunOf(r.Query); dry == dryRunInvalid {
			return refuse(RefusedDryRun, "dryRun, when present, must be exactly All", t)
		}
	}
	for _, ru := range rules {
		if !slices.Contains(ru.methods, r.Method) {
			continue
		}
		if slices.Contains(writeMethods, r.Method) && ru.dryRun != dry {
			continue
		}
		if ru.matches(t, r.Method) {
			return Decision{Allowed: true, Rule: ru.name, Target: t}
		}
	}
	return refuse(RefusedNotOnAllowlist, "this method on this path is not on the kube proxy allowlist", t)
}

func hasImpersonation(h http.Header) bool {
	for k := range h {
		if strings.HasPrefix(strings.ToLower(k), "impersonate-") {
			return true
		}
	}
	return false
}

func parsePath(escaped string) (Target, bool) {
	if !strings.HasPrefix(escaped, "/") {
		return Target{}, false
	}
	parts := strings.Split(escaped[1:], "/")
	segs := make([]string, len(parts))
	for i, p := range parts {
		s, err := url.PathUnescape(p)
		if err != nil || !safeSegment(s) {
			return Target{}, false
		}
		segs[i] = s
	}
	t := Target{Segments: segs}
	switch segs[0] {
	case "openapi":
		if len(segs) < 2 || segs[1] != "v3" {
			return Target{}, false
		}
		t.Kind = KindOpenAPI
		return t, true
	case "api":
		t.Kind = KindDiscovery
		if len(segs) == 1 {
			return t, true
		}
		if segs[1] != "v1" {
			return Target{}, false
		}
		t.Version = "v1"
		if len(segs) == 2 {
			return t, true
		}
		return resource(t, segs[2:])
	case "apis":
		t.Kind = KindDiscovery
		switch len(segs) {
		case 1:
			return t, true
		case 2:
			t.Group = segs[1]
			return t, true
		case 3:
			t.Group, t.Version = segs[1], segs[2]
			return t, true
		}
		t.Group, t.Version = segs[1], segs[2]
		return resource(t, segs[3:])
	}
	return Target{}, false
}

func safeSegment(s string) bool {
	if s == "" || s == "." || s == ".." {
		return false
	}
	for _, r := range s {
		if r < 0x20 || r == 0x7f || r == '/' || r == '\\' || r == '%' {
			return false
		}
	}
	return true
}

func resource(t Target, rest []string) (Target, bool) {
	t.Kind = KindResource
	if rest[0] == "namespaces" {
		switch len(rest) {
		case 1:
			t.Resource = "namespaces"
		case 2:
			t.Resource, t.Name = "namespaces", rest[1]
		case 3:
			if rest[2] == "status" || rest[2] == "finalize" {
				t.Resource, t.Name, t.Subresource = "namespaces", rest[1], rest[2]
			} else {
				t.Namespace, t.Resource = rest[1], rest[2]
			}
		case 4:
			t.Namespace, t.Resource, t.Name = rest[1], rest[2], rest[3]
		case 5:
			t.Namespace, t.Resource, t.Name, t.Subresource = rest[1], rest[2], rest[3], rest[4]
		default:
			return Target{}, false
		}
		return t, true
	}
	switch len(rest) {
	case 1:
		t.Resource = rest[0]
	case 2:
		t.Resource, t.Name = rest[0], rest[1]
	case 3:
		t.Resource, t.Name, t.Subresource = rest[0], rest[1], rest[2]
	default:
		return Target{}, false
	}
	return t, true
}
