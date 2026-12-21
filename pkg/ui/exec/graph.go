package exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/validation"
	"k8s.io/client-go/discovery"

	"github.com/kaddieorg/kaddie/pkg/ui/graph"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const (
	graphPageSize  = 200
	graphMaxPages  = 10
	coreGroupToken = "core"
	clusterNSToken = "_"
)

var versionRE = regexp.MustCompile(`^v[0-9]+((alpha|beta)[0-9]+)?$`)

// graph answers GET /api/resources/{group}/{version}/{resource}/{namespace}/{name}/graph
// with the dependents graph of one object, read as the viewer (ui §6.5). Nothing
// is cached: object bodies are read for the one request and dropped (U6).
func (e *Engine) graph(w http.ResponseWriter, r *http.Request) {
	group, version, resource := r.PathValue("group"), r.PathValue("version"), r.PathValue("resource")
	ns, name := r.PathValue("namespace"), r.PathValue("name")
	if group == coreGroupToken {
		group = ""
	}
	if ns == clusterNSToken {
		ns = ""
	}
	if !validRef(group, version, resource, ns, name) {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "the object address is not valid")
		return
	}
	if resource == "secrets" {
		server.WriteError(w, r, http.StatusForbidden, server.CodeNotAllowed, "secrets are never read by kaddie-ui")
		return
	}
	s, ok := e.viewerSession(w, r)
	if !ok {
		return
	}
	if err := e.slots.acquire(r.Context()); err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	defer e.slots.release()
	gv := version
	if group != "" {
		gv = group + "/" + version
	}
	list, err := s.disc.ServerResourcesForGroupVersion(gv)
	if err != nil {
		if apierrors.IsNotFound(err) {
			server.WriteError(w, r, http.StatusNotFound, server.CodeNotFound, "the cluster does not serve "+clip(gv))
			return
		}
		e.fail(w, r, fmt.Errorf("%w: %w", errUnavailable, err), server.CodeUpstreamError)
		return
	}
	root, found := resourceRef(list.APIResources, group, version, resource, ns, name)
	switch {
	case !found:
		server.WriteError(w, r, http.StatusNotFound, server.CodeNotFound, "the cluster does not serve "+clip(resource)+" in "+clip(gv))
		return
	case root.namespaced && ns == "":
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, resource+" is namespaced; the address names no namespace")
		return
	case !root.namespaced && ns != "":
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, resource+" is cluster-scoped; the address names a namespace")
		return
	}
	g, err := graph.Build(r.Context(), kubeReader{k: s.kube, disc: s.disc}, root.ref)
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	server.WriteJSON(w, g)
}

type resolved struct {
	ref        graph.Ref
	namespaced bool
}

func resourceRef(entries []metav1.APIResource, group, version, resource, ns, name string) (resolved, bool) {
	for _, e := range entries {
		if e.Name == resource {
			return resolved{
				ref:        graph.Ref{Group: group, Version: version, Resource: resource, Kind: e.Kind, Namespace: ns, Name: name},
				namespaced: e.Namespaced,
			}, true
		}
	}
	return resolved{}, false
}

func validRef(group, version, resource, ns, name string) bool {
	if group != "" && len(validation.IsDNS1123Subdomain(group)) > 0 {
		return false
	}
	if !versionRE.MatchString(version) || len(validation.IsDNS1123Label(resource)) > 0 {
		return false
	}
	if ns != "" && len(validation.IsDNS1123Label(ns)) > 0 {
		return false
	}
	return name != "" && name != "." && name != ".." && !strings.ContainsAny(name, "/?#%") && len(name) <= 253
}

// kubeReader implements graph.Reader with the viewer's calls.
type kubeReader struct {
	k    *kube
	disc discovery.DiscoveryInterface
}

func objectPath(group, version, resource, ns string) string {
	var b strings.Builder
	if group == "" {
		b.WriteString("/api/" + version)
	} else {
		b.WriteString("/apis/" + group + "/" + version)
	}
	if ns != "" {
		b.WriteString("/namespaces/" + url.PathEscape(ns))
	}
	b.WriteString("/" + resource)
	return b.String()
}

func readErr(r response, what string) error {
	switch r.status {
	case http.StatusForbidden:
		return graph.ErrForbidden
	case http.StatusNotFound:
		return graph.ErrNotFound
	}
	return fmt.Errorf("%w: reading %s: status %d", errUnavailable, what, r.status)
}

func (kr kubeReader) Get(ctx context.Context, ref graph.Ref) (*unstructured.Unstructured, error) {
	if ref.Resource == "secrets" && ref.Group == "" {
		return nil, graph.ErrForbidden
	}
	path := objectPath(ref.Group, ref.Version, ref.Resource, ref.Namespace) + "/" + url.PathEscape(ref.Name)
	r, err := kr.k.do(ctx, http.MethodGet, path, nil, "", nil)
	if err != nil {
		return nil, err
	}
	if !r.ok() {
		return nil, readErr(r, ref.Resource)
	}
	u := &unstructured.Unstructured{}
	if err := json.Unmarshal(r.body, &u.Object); err != nil {
		return nil, fmt.Errorf("%w: reading %s: %w", errUnavailable, ref.Resource, err)
	}
	return u, nil
}

func (kr kubeReader) List(ctx context.Context, req graph.ListRequest) ([]unstructured.Unstructured, bool, error) {
	if req.Namespace == "" {
		return nil, false, errors.New("refusing to list a kind across all namespaces")
	}
	path := objectPath(req.Group, req.Version, req.Resource, req.Namespace)
	var out []unstructured.Unstructured
	cont := ""
	for page := 0; page < graphMaxPages; page++ {
		q := url.Values{"limit": {strconv.Itoa(graphPageSize)}}
		if req.Selector != "" {
			q.Set("labelSelector", req.Selector)
		}
		if cont != "" {
			q.Set("continue", cont)
		}
		r, err := kr.k.do(ctx, http.MethodGet, path, q, "", nil)
		if err != nil {
			return nil, false, err
		}
		if !r.ok() {
			return nil, false, readErr(r, req.Resource)
		}
		var l struct {
			Metadata struct {
				Continue string `json:"continue"`
			} `json:"metadata"`
			Items []map[string]any `json:"items"`
		}
		if err := json.Unmarshal(r.body, &l); err != nil {
			return nil, false, fmt.Errorf("%w: listing %s: %w", errUnavailable, req.Resource, err)
		}
		for _, it := range l.Items {
			out = append(out, unstructured.Unstructured{Object: it})
		}
		if cont = l.Metadata.Continue; cont == "" {
			return out, false, nil
		}
	}
	return out, true, nil
}

func (kr kubeReader) Resolve(_ context.Context, apiVersion, kind string) (string, bool, error) {
	list, err := kr.disc.ServerResourcesForGroupVersion(apiVersion)
	if err != nil {
		if apierrors.IsNotFound(err) {
			return "", false, graph.ErrNotFound
		}
		return "", false, fmt.Errorf("%w: %w", errUnavailable, err)
	}
	for _, e := range list.APIResources {
		if e.Kind == kind && !strings.Contains(e.Name, "/") {
			if apiVersion == "v1" && e.Name == "secrets" {
				return e.Name, e.Namespaced, graph.ErrForbidden
			}
			return e.Name, e.Namespaced, nil
		}
	}
	return "", false, graph.ErrNotFound
}
