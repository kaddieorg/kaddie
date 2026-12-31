package githost

import (
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/util/validation"
)

// Kind is the API a git host speaks.
type Kind string

const (
	// Gitea is Gitea and Forgejo.
	Gitea Kind = "gitea"
	// GitHub is github.com and GitHub Enterprise Server.
	GitHub Kind = "github"
	GitLab Kind = "gitlab"
)

var builtIn = map[string]Kind{"github.com": GitHub, "gitlab.com": GitLab}

// ErrNoKind: the configuration gives the host no kind.
var ErrNoKind = errors.New("the git host has no kind")

// Kinds says which kind each git host has. The zero value knows the built-in
// hosts.
type Kinds struct{ declared map[string]Kind }

// NewKinds adds declared, which maps a host name to its kind, to the built-in
// hosts. It refuses a key that isn't a lower-case host name without a port, an
// unknown kind and another kind for a built-in host.
func NewKinds(declared map[string]string) (Kinds, error) {
	k := Kinds{declared: map[string]Kind{}}
	for _, host := range slices.Sorted(maps.Keys(declared)) {
		kind := Kind(declared[host])
		if len(validation.IsDNS1123Subdomain(host)) != 0 {
			return Kinds{}, fmt.Errorf("%q is not a lower-case host name without a port", host)
		}
		if !slices.Contains([]Kind{Gitea, GitHub, GitLab}, kind) {
			return Kinds{}, fmt.Errorf("the kind of %s is %q, want %s, %s or %s", host, kind, Gitea, GitHub, GitLab)
		}
		if fixed, ok := builtIn[host]; ok && kind != fixed {
			return Kinds{}, fmt.Errorf("the kind of %s is always %s, not %s", host, fixed, kind)
		}
		k.declared[host] = kind
	}
	return k, nil
}

// Of takes a URL's host name, in any case.
func (k Kinds) Of(host string) (Kind, bool) {
	host = strings.ToLower(host)
	if kind, ok := builtIn[host]; ok {
		return kind, true
	}
	kind, ok := k.declared[host]
	return kind, ok
}
