package propose

import (
	"context"
	"encoding/json"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

type Redactor interface {
	RedactObject(ctx context.Context, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error)
}

var proposalGVK = v1alpha1.GroupVersion.WithKind("SREProposal")

func (d Deps) get(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a struct {
		Name string `json:"name"`
	}
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	var p v1alpha1.SREProposal
	if err := d.Cluster.Get(ctx, client.ObjectKey{Namespace: d.Namespace, Name: a.Name}, &p); err != nil {
		if apierrors.IsNotFound(err) {
			return catalog.Result{}, api.NewError(api.ReasonNotFound, "no proposal named "+a.Name)
		}
		return catalog.Result{}, err
	}
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(&p)
	if err != nil {
		return catalog.Result{}, err
	}
	raw["apiVersion"], raw["kind"] = v1alpha1.GroupVersion.String(), proposalGVK.Kind
	if md, ok := raw["metadata"].(map[string]any); ok {
		delete(md, "managedFields")
	}
	countRenderedRequests(raw)
	red, err := d.Redactor.RedactObject(ctx, proposalGVK, raw)
	if err != nil {
		return catalog.Result{}, err
	}
	out := proposalView{Outcome: StateOf(&p, d.Expiry, d.now()), Proposal: red}
	if p.Spec.Type == v1alpha1.ProposalTypeGit {
		out.Status = red["status"]
		delete(red, "status")
	}
	content, err := catalog.JSON(out)
	if err != nil {
		return catalog.Result{}, err
	}
	return catalog.Result{ContentType: contentJSON, Content: content, Attribution: namespacesOf(&p.Spec)}, nil
}

// proposalView is get_proposal's result. The server cuts a long result at its
// end, and the edits of a Git proposal can be longer than the limit, so its
// status comes before them.
type proposalView struct {
	Outcome  State          `json:"outcome"`
	Status   any            `json:"status,omitempty"`
	Proposal map[string]any `json:"proposal"`
}

// countRenderedRequests leaves only their number, per deploy path, of the
// requests in status.render, which can be 512 KiB.
func countRenderedRequests(proposal map[string]any) {
	status, _ := proposal["status"].(map[string]any)
	render, _ := status["render"].(map[string]any)
	delete(render, "requests")
	deployPaths, _ := render["deployPaths"].([]any)
	for _, d := range deployPaths {
		if d, ok := d.(map[string]any); ok {
			indexes, _ := d["requestIndexes"].([]any)
			delete(d, "requestIndexes")
			d["requests"] = int64(len(indexes))
		}
	}
}
