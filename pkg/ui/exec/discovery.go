package exec

import (
	"encoding/json"
	"fmt"
	"net/url"
	"strings"
	"sync"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/openapi"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/proxy"
)

// discoveryTTL is how long discovery and OpenAPI documents are shared across
// viewers (ui §8.4). Every authenticated identity may read them.
const discoveryTTL = 10 * time.Minute

type discoveryCache struct {
	now func() time.Time

	mu    sync.Mutex
	lists map[string]cached[*metav1.APIResourceList]
	docs  map[string]cached[[]byte]
}

type cached[T any] struct {
	v  T
	at time.Time
}

func newDiscoveryCache(now func() time.Time) *discoveryCache {
	return &discoveryCache{
		now:   now,
		lists: map[string]cached[*metav1.APIResourceList]{},
		docs:  map[string]cached[[]byte]{},
	}
}

func fetch[T any](c *discoveryCache, m map[string]cached[T], key string, get func() (T, error)) (T, error) {
	c.mu.Lock()
	e, ok := m[key]
	c.mu.Unlock()
	if ok && c.now().Sub(e.at) < discoveryTTL {
		return e.v, nil
	}
	v, err := get()
	if err != nil {
		var zero T
		return zero, err
	}
	c.mu.Lock()
	m[key] = cached[T]{v: v, at: c.now()}
	c.mu.Unlock()
	return v, nil
}

func (c *discoveryCache) through(d discovery.DiscoveryInterface) discovery.DiscoveryInterface {
	return cachedDiscovery{DiscoveryInterface: d, cache: c}
}

type cachedDiscovery struct {
	discovery.DiscoveryInterface
	cache *discoveryCache
}

func (d cachedDiscovery) ServerResourcesForGroupVersion(gv string) (*metav1.APIResourceList, error) {
	return fetch(d.cache, d.cache.lists, gv, func() (*metav1.APIResourceList, error) {
		return d.DiscoveryInterface.ServerResourcesForGroupVersion(gv)
	})
}

func (d cachedDiscovery) OpenAPIV3() openapi.Client {
	return cachedOpenAPI{inner: d.DiscoveryInterface.OpenAPIV3(), cache: d.cache}
}

type cachedOpenAPI struct {
	inner openapi.Client
	cache *discoveryCache
}

func (o cachedOpenAPI) Paths() (map[string]openapi.GroupVersion, error) {
	paths, err := o.inner.Paths()
	if err != nil {
		return nil, err
	}
	out := make(map[string]openapi.GroupVersion, len(paths))
	for p, gv := range paths {
		out[p] = cachedGroupVersion{GroupVersion: gv, cache: o.cache}
	}
	return out, nil
}

type cachedGroupVersion struct {
	openapi.GroupVersion
	cache *discoveryCache
}

// Schema caches by the server-relative URL, which carries the document's
// hash, so a changed document is a new key.
func (g cachedGroupVersion) Schema(contentType string) ([]byte, error) {
	return fetch(g.cache, g.cache.docs, g.ServerRelativeURL()+"|"+contentType, func() ([]byte, error) {
		return g.GroupVersion.Schema(contentType)
	})
}

// holds reports whether the resource list of gv would be served from the
// cache.
func (c *discoveryCache) holds(gv string) bool {
	c.mu.Lock()
	defer c.mu.Unlock()
	e, ok := c.lists[gv]
	return ok && c.now().Sub(e.at) < discoveryTTL
}

func (c *discoveryCache) forget(gv string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	delete(c.lists, gv)
}

// target is what discovery says about a request's resource. served is true
// when the cluster serves it, even if the request's scope does not fit.
type target struct {
	kind       string
	namespaced bool
	served     bool
}

func unsendable(req v1alpha1.RequestFields) string {
	if bad := proposal.AddressViolations(req); len(bad) > 0 {
		return bad[0]
	}
	if proxy.ForbiddenSubresource(req.Subresource) {
		return "kaddie-ui never sends " + req.Subresource + " requests"
	}
	switch req.Verb {
	case v1alpha1.RequestVerbCreate:
	case v1alpha1.RequestVerbPatch:
		if req.Name == "" {
			return "a patch needs a name"
		}
		if contentTypeOf(req) == "" {
			return "a patch needs a patch type of JSON Patch, JSON merge patch or strategic merge patch"
		}
	case v1alpha1.RequestVerbDelete:
		if req.Name == "" {
			return "a delete needs a name"
		}
	default:
		return "the verb is not create, patch or delete"
	}
	if req.Resource == "" {
		return "the resource is missing"
	}
	return ""
}

// resolve asks discovery about a request's resource. A cached list that lacks
// it is read again: a CRD may have added the kind to a group version that was
// already served.
func resolve(d discovery.DiscoveryInterface, req v1alpha1.RequestFields) (t target, reason string, err error) {
	c, cacheable := d.(cachedDiscovery)
	held := cacheable && c.cache.holds(req.APIVersion)
	t, reason, err = lookUp(d, req)
	if err == nil && !t.served && held {
		c.cache.forget(req.APIVersion)
		return lookUp(d, req)
	}
	return t, reason, err
}

func lookUp(d discovery.DiscoveryInterface, req v1alpha1.RequestFields) (t target, reason string, err error) {
	list, err := d.ServerResourcesForGroupVersion(req.APIVersion)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return target{}, fmt.Sprintf("the cluster does not serve %s", clip(req.APIVersion)), nil
		}
		return target{}, "", err
	}
	name := resourceName(req)
	for _, e := range list.APIResources {
		if e.Name != name {
			continue
		}
		t = target{kind: e.Kind, namespaced: e.Namespaced, served: true}
		return t, scopeMismatch(req, e.Namespaced), nil
	}
	return target{}, fmt.Sprintf("the cluster does not serve %s in %s", clip(name), clip(req.APIVersion)), nil
}

func resourceName(req v1alpha1.RequestFields) string {
	if req.Subresource != "" {
		return req.Resource + "/" + req.Subresource
	}
	return req.Resource
}

func scopeMismatch(req v1alpha1.RequestFields, namespaced bool) string {
	switch {
	case namespaced && req.Namespace == "":
		return fmt.Sprintf("%s is namespaced and the request names no namespace", clip(resourceName(req)))
	case !namespaced && req.Namespace != "":
		return fmt.Sprintf("%s is cluster-scoped and the request names a namespace", clip(resourceName(req)))
	}
	return ""
}

// definedBy finds the request among earlier that creates the CRD serving
// req's resource and version, and says whether that resource is namespaced.
func definedBy(earlier []v1alpha1.APIRequest, req v1alpha1.RequestFields) (index int, namespaced, ok bool) {
	for i, e := range earlier {
		if e.Verb != v1alpha1.RequestVerbCreate || e.APIVersion != "apiextensions.k8s.io/v1" ||
			e.Resource != "customresourcedefinitions" || e.Subresource != "" {
			continue
		}
		var crd struct {
			Spec struct {
				Group string `json:"group"`
				Scope string `json:"scope"`
				Names struct {
					Plural string `json:"plural"`
				} `json:"names"`
				Versions []struct {
					Name   string `json:"name"`
					Served bool   `json:"served"`
				} `json:"versions"`
			} `json:"spec"`
		}
		if json.Unmarshal([]byte(e.Body), &crd) != nil || crd.Spec.Names.Plural != req.Resource {
			continue
		}
		for _, v := range crd.Spec.Versions {
			if v.Served && req.APIVersion == apiVersionOf(crd.Spec.Group, v.Name) {
				return i, crd.Spec.Scope == "Namespaced", true
			}
		}
	}
	return 0, false, false
}

func clip(s string) string { return truncate(s, 80) }

// apiVersionOf joins a group and a version; the core group is empty.
func apiVersionOf(group, version string) string {
	if group == "" {
		return version
	}
	return group + "/" + version
}

// collectionPath is the path of a resource's collection, in a namespace when
// one is given: /api/v1 or /apis/{group}/{version}, then the namespace, then
// the resource.
func collectionPath(apiVersion, namespace, resource string) string {
	var b strings.Builder
	if apiVersion == "v1" {
		b.WriteString("/api/v1")
	} else {
		b.WriteString("/apis/" + apiVersion)
	}
	if namespace != "" {
		b.WriteString("/namespaces/" + url.PathEscape(namespace))
	}
	b.WriteString("/" + resource)
	return b.String()
}

func callPath(req v1alpha1.RequestFields) string {
	path := collectionPath(req.APIVersion, req.Namespace, req.Resource)
	if req.Name != "" && (req.Verb != v1alpha1.RequestVerbCreate || req.Subresource != "") {
		path += "/" + url.PathEscape(req.Name)
		if req.Subresource != "" {
			path += "/" + req.Subresource
		}
	}
	return path
}

func contentTypeOf(req v1alpha1.RequestFields) string {
	switch req.Verb {
	case v1alpha1.RequestVerbCreate:
		return "application/json"
	case v1alpha1.RequestVerbPatch:
		switch req.PatchType {
		case v1alpha1.PatchTypeJSONPatch, v1alpha1.PatchTypeMergePatch, v1alpha1.PatchTypeStrategicMergePatch:
			return string(req.PatchType)
		}
	}
	return ""
}

func httpMethod(verb v1alpha1.RequestVerb) string {
	switch verb {
	case v1alpha1.RequestVerbCreate:
		return "POST"
	case v1alpha1.RequestVerbPatch:
		return "PATCH"
	}
	return "DELETE"
}
