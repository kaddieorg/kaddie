package exec

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strconv"
	"strings"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/client-go/discovery"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/ui/graph"
	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

const (
	graphPageSize  = 200
	graphMaxPages  = 10
	coreGroupToken = "core"
	clusterNSToken = "_"
)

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
	req := v1alpha1.RequestFields{APIVersion: apiVersionOf(group, version), Resource: resource, Namespace: ns, Name: name}
	if len(proposal.AddressViolations(req)) > 0 {
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, "the object address is not valid")
		return
	}
	if resource == "secrets" && group == "" {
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
	t, why, err := resolve(s.disc, req)
	if err != nil {
		e.fail(w, r, fmt.Errorf("%w: discovery: %w", errUnavailable, err), server.CodeUpstreamError)
		return
	}
	switch {
	case why != "" && !t.served:
		server.WriteError(w, r, http.StatusNotFound, server.CodeNotFound, why)
		return
	case why != "":
		server.WriteError(w, r, http.StatusBadRequest, server.CodeBadRequest, why)
		return
	}
	g, err := graph.Build(r.Context(), kubeReader{k: s.kube, disc: s.disc}, graph.Ref{Group: group, Version: version, Resource: resource, Kind: t.kind, Namespace: ns, Name: name})
	if err != nil {
		e.fail(w, r, err, server.CodeUpstreamError)
		return
	}
	server.WriteJSON(w, g)
}

// kubeReader implements graph.Reader with the viewer's calls.
type kubeReader struct {
	k    *kube
	disc discovery.DiscoveryInterface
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
	path := collectionPath(apiVersionOf(ref.Group, ref.Version), ref.Namespace, ref.Resource) + "/" + url.PathEscape(ref.Name)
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
	path := collectionPath(apiVersionOf(req.Group, req.Version), req.Namespace, req.Resource)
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
