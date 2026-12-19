// Package discovery is kaddie-tools' view of the cluster's API types and of
// which of them the agent may read (base §5.4.1, kaddie-tools tab §12.1).
// Types come from API discovery; access comes from SelfSubjectAccessReview on
// kaddie-tools' own identity, never from a list in code. The snapshot is
// rebuilt every 60 s, when a CustomResourceDefinition appears or goes, and
// when a read proposal changes.
package discovery

import (
	"strings"

	"k8s.io/apimachinery/pkg/runtime/schema"
)

// Status is how far the agent can see into a type (base §5.4.1).
type Status string

const (
	// Readable: instances may be listed and read.
	Readable Status = "readable"
	// TypeOnly: the type is discoverable, its instances are not readable.
	TypeOnly Status = "type-only"
	// ReadProposed: type-only, with an open read proposal naming it.
	ReadProposed Status = "read-proposed"
)

// Type is one API resource, at its group's preferred version.
type Type struct {
	Group      string   `json:"group"`
	Version    string   `json:"version"`
	Resource   string   `json:"resource"`
	Kind       string   `json:"kind"`
	Namespaced bool     `json:"namespaced"`
	ShortNames []string `json:"shortNames,omitempty"`
	// Versions lists every served version, preferred first.
	Versions []string `json:"-"`
	Status   Status   `json:"status"`
}

func (t Type) GVR() schema.GroupVersionResource {
	return schema.GroupVersionResource{Group: t.Group, Version: t.Version, Resource: t.Resource}
}

func (t Type) GVK() schema.GroupVersionKind {
	return schema.GroupVersionKind{Group: t.Group, Version: t.Version, Kind: t.Kind}
}

// Ref is how errors and candidate lists name the type: <resource>.<group>,
// or just the resource in the core group (design L13).
func (t Type) Ref() string {
	if t.Group == "" {
		return t.Resource
	}
	return t.Resource + "." + t.Group
}

func matchesKind(t Type, want string) bool {
	return strings.EqualFold(t.Kind, want) || strings.EqualFold(t.Resource, want)
}
