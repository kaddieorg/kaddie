package exec

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/ownership"
	"github.com/kaddieorg/kaddie/pkg/proposal"
)

// managedFindings flags request i of p when a reconciler deploys the object it
// patches or deletes from git (GitOps §7.4), read as the viewer. live is what
// observe read for the request; what it or an owner lookup couldn't read isn't
// flagged. A repository proposal is made for a marked SREConfig too (GitOps
// §13.5).
func (s *session) managedFindings(ctx context.Context, p *v1alpha1.SREProposal, i int, live []byte) ([]Finding, error) {
	req := p.Spec.API.Requests[i].RequestFields
	if req.Verb == v1alpha1.RequestVerbCreate || isSecret(req) || proposal.IsRepositoryProposal(p) {
		return nil, nil
	}
	if req.Subresource != "" {
		// The marks are on the object, and a subresource such as scale has none.
		req.Subresource = ""
		r, err := s.kube.do(ctx, http.MethodGet, callPath(req), nil, "", nil)
		if err != nil || !r.ok() {
			return nil, err
		}
		live = r.body
	}
	var obj metav1.PartialObjectMetadata
	if json.Unmarshal(live, &obj) != nil {
		return nil, nil
	}
	owner, ok, err := ownership.Managed(ctx, &obj, obj.GroupVersionKind(), s.readOwner)
	if err != nil || !ok {
		return nil, err
	}
	owner.Application = clip(owner.Application)
	return []Finding{{Reason: proposal.ReconcilerManaged, Request: i, Source: proposal.SourceRequest, Explanation: fmt.Sprintf(
		"%s deploys this object, or the object that owns it, from git. The reconciler will undo this change at its next sync.", owner)}}, nil
}

// readOwner is an ownership.Get with the viewer's calls.
func (s *session) readOwner(ctx context.Context, gvk schema.GroupVersionKind, namespace, name string) (metav1.Object, error) {
	req := v1alpha1.RequestFields{APIVersion: gvk.GroupVersion().String(), Namespace: namespace, Name: name}
	if len(proposal.AddressViolations(req)) > 0 {
		return nil, nil
	}
	list, err := s.disc.ServerResourcesForGroupVersion(req.APIVersion)
	if err != nil {
		return nil, nil
	}
	for _, t := range list.APIResources {
		if t.Kind != gvk.Kind {
			continue
		}
		req.Resource = t.Name
		if !t.Namespaced {
			req.Namespace = ""
		}
		if isSecret(req) || len(proposal.AddressViolations(req)) > 0 {
			continue
		}
		r, err := s.kube.do(ctx, http.MethodGet, callPath(req), nil, "", nil)
		if err != nil || !r.ok() {
			return nil, err
		}
		var obj metav1.PartialObjectMetadata
		if json.Unmarshal(r.body, &obj) != nil {
			return nil, nil
		}
		return &obj, nil
	}
	return nil, nil
}
