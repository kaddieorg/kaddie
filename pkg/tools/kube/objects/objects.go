// Package objects serves list_resources and get_resource (base §10.2): live
// reads through the dynamic client on kaddie-tools' own identity, limited to
// kinds discovery calls readable, shaped to summaries (design L12) or to one
// object without managedFields, marked with the reconciler that deploys them
// from git (GitOps §7.4), and redacted before they leave (base §10.3).
package objects

import (
	"context"
	"encoding/json"
	"fmt"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/dynamic"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/attribution"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/owners"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/readable"
)

type Types = readable.Types

type Redactor interface {
	RedactObject(ctx context.Context, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error)
}

type Deps struct {
	Dynamic  dynamic.Interface
	Types    Types
	Redactor Redactor
}

const (
	contentJSON = "application/json"

	// MaxLimit is list_resources' ceiling (base §10.2).
	MaxLimit     = 100
	defaultLimit = 50

	listDescription = "List objects of one kind and return redacted summaries: apiVersion, kind, " +
		"metadata (name, namespace, labels, ownerReferences, creationTimestamp, deletionTimestamp) and status. " +
		managedByDescription + " " +
		"`kind` is a Kind or a plural resource name, in any case (see list_api_resources); pass `group` when the name " +
		"exists in several groups. The kind must be `readable`. Omit `namespace` to list a namespaced kind across all " +
		"namespaces. `limit` is at most 100. Use get_resource for a whole object."

	getDescription = "Return one object, redacted, without managedFields. `kind` is a Kind or a plural resource name, " +
		"in any case; pass `group` when the name exists in several groups. The kind must be `readable`. " +
		"`namespace` is required for a namespaced kind and must be omitted for a cluster-scoped one. " +
		managedByDescription

	managedByDescription = "`managedBy` (`reconciler`, `application`) is on an object that a reconciler deploys from git, directly or through its owner: " +
		"change such an object with propose_git, not propose."

	nsPattern   = `^[a-z0-9]([-a-z0-9]*[a-z0-9])?$`
	namePattern = `^[A-Za-z0-9][-A-Za-z0-9_.:]*$`
)

func Tools(d Deps) []catalog.Builtin {
	kindProps := `"kind":{"type":"string","minLength":1,"maxLength":253,"description":"Kind or plural resource name, any case."},` +
		`"group":{"type":"string","maxLength":253,"description":"API group; empty for the core group. Omit to search every group."},`
	return []catalog.Builtin{
		{
			Def: api.ToolDef{
				WireName:    "list_resources",
				Description: listDescription,
				InputSchema: json.RawMessage(`{"type":"object","properties":{` + kindProps +
					`"namespace":{"type":"string","maxLength":63,"pattern":"` + nsPattern + `"},` +
					`"labelSelector":{"type":"string","maxLength":1024},` +
					`"limit":{"type":"integer","minimum":1,"maximum":` + fmt.Sprint(MaxLimit) + `,"description":"Default 50."}},` +
					`"required":["kind"]}`),
			},
			Handle: d.list,
		},
		{
			Def: api.ToolDef{
				WireName:    "get_resource",
				Description: getDescription,
				InputSchema: json.RawMessage(`{"type":"object","properties":{` + kindProps +
					`"namespace":{"type":"string","maxLength":63,"pattern":"` + nsPattern + `"},` +
					`"name":{"type":"string","minLength":1,"maxLength":253,"pattern":"` + namePattern + `"}},` +
					`"required":["kind","name"]}`),
			},
			Handle: d.get,
		},
	}
}

type listArgs struct {
	Kind          string  `json:"kind"`
	Group         *string `json:"group"`
	Namespace     string  `json:"namespace"`
	LabelSelector string  `json:"labelSelector"`
	Limit         int64   `json:"limit"`
}

type getArgs struct {
	Kind      string  `json:"kind"`
	Group     *string `json:"group"`
	Namespace string  `json:"namespace"`
	Name      string  `json:"name"`
}

func badArgs() error {
	return api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
}

func (d Deps) list(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a listArgs
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, badArgs()
	}
	t, err := d.Types.ResolveReadable(ctx, a.Kind, a.Group)
	if err != nil {
		return catalog.Result{}, err
	}
	if !t.Namespaced && a.Namespace != "" {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments,
			fmt.Sprintf("%s is cluster-scoped: omit namespace", t.Ref()))
	}
	if a.Limit == 0 {
		a.Limit = defaultLimit
	}
	var ri dynamic.ResourceInterface = d.Dynamic.Resource(t.GVR())
	if t.Namespaced && a.Namespace != "" {
		ri = d.Dynamic.Resource(t.GVR()).Namespace(a.Namespace)
	}
	list, err := ri.List(ctx, metav1.ListOptions{LabelSelector: a.LabelSelector, Limit: a.Limit})
	if err != nil {
		return catalog.Result{}, readable.KubeError(err, t.Ref(), func() { d.Types.Denied(t) })
	}
	// An aggregated API (metrics.k8s.io) may ignore limit. Cut before any
	// per-item work, and count what was cut as items that remain.
	hasMore, remaining := list.GetContinue() != "", list.GetRemainingItemCount()
	if cut := int64(len(list.Items)) - a.Limit; cut > 0 {
		list.Items = list.Items[:a.Limit]
		hasMore = true
		switch {
		case remaining != nil:
			n := *remaining + cut
			remaining = &n
		case list.GetContinue() == "":
			remaining = &cut
		}
	}
	items := make([]map[string]any, 0, len(list.Items))
	lookup := owners.New(d.Dynamic, d.Types)
	for i := range list.Items {
		shown := summarize(t, list.Items[i].Object)
		setManagedBy(ctx, lookup, t, &list.Items[i], shown)
		summary, err := d.Redactor.RedactObject(ctx, t.GVK(), shown)
		if err != nil {
			return catalog.Result{}, err
		}
		items = append(items, summary)
	}
	out := map[string]any{"apiVersion": apiVersion(t), "kind": t.Kind, "items": items, "hasMore": hasMore}
	if remaining != nil {
		out["remainingItemCount"] = *remaining
	}
	content, err := catalog.JSON(out)
	if err != nil {
		return catalog.Result{}, err
	}
	return catalog.Result{ContentType: contentJSON, Content: content, Attribution: attribution.List(t.Namespaced, a.Namespace)}, nil
}

func (d Deps) get(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a getArgs
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, badArgs()
	}
	t, err := d.Types.ResolveReadable(ctx, a.Kind, a.Group)
	if err != nil {
		return catalog.Result{}, err
	}
	switch {
	case t.Namespaced && a.Namespace == "":
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, fmt.Sprintf("%s is namespaced: pass namespace", t.Ref()))
	case !t.Namespaced && a.Namespace != "":
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, fmt.Sprintf("%s is cluster-scoped: omit namespace", t.Ref()))
	}
	var ri dynamic.ResourceInterface = d.Dynamic.Resource(t.GVR())
	if t.Namespaced {
		ri = d.Dynamic.Resource(t.GVR()).Namespace(a.Namespace)
	}
	obj, err := ri.Get(ctx, a.Name, metav1.GetOptions{})
	if err != nil {
		return catalog.Result{}, readable.KubeError(err, t.Ref(), func() { d.Types.Denied(t) })
	}
	body := obj.Object
	if md, ok := body["metadata"].(map[string]any); ok {
		delete(md, "managedFields")
	}
	body["apiVersion"], body["kind"] = apiVersion(t), t.Kind
	setManagedBy(ctx, owners.New(d.Dynamic, d.Types), t, obj, body)
	redacted, err := d.Redactor.RedactObject(ctx, t.GVK(), body)
	if err != nil {
		return catalog.Result{}, err
	}
	content, err := catalog.JSON(redacted)
	if err != nil {
		return catalog.Result{}, err
	}
	ref := session.ObjectRef{APIGroup: t.Group, Kind: t.Kind, Namespace: a.Namespace, Name: a.Name}
	return catalog.Result{ContentType: contentJSON, Content: content, Attribution: attribution.Object(ref, t.Namespaced)}, nil
}

// setManagedBy puts who deploys obj on shown, what the model sees of it. The
// field is kaddie-tools' own: one that obj itself has, as a custom resource
// may, never shows.
func setManagedBy(ctx context.Context, lookup *owners.Lookup, t discovery.Type, obj *unstructured.Unstructured, shown map[string]any) {
	owner, ok := lookup.Of(ctx, obj, t.GVK())
	delete(shown, "managedBy")
	if ok {
		shown["managedBy"] = map[string]any{"reconciler": owner.Reconciler, "application": owner.Application}
	}
}

func apiVersion(t discovery.Type) string {
	if t.Group == "" {
		return t.Version
	}
	return t.Group + "/" + t.Version
}

// summarize is design L12: apiVersion, kind, the identifying metadata and
// status. Redaction runs on the summary, so what it drops never reaches it.
func summarize(t discovery.Type, obj map[string]any) map[string]any {
	out := map[string]any{"apiVersion": apiVersion(t), "kind": t.Kind}
	if md, ok := obj["metadata"].(map[string]any); ok {
		kept := map[string]any{}
		for _, k := range []string{"name", "namespace", "labels", "ownerReferences", "creationTimestamp", "deletionTimestamp"} {
			if v, ok := md[k]; ok {
				kept[k] = v
			}
		}
		out["metadata"] = kept
	}
	if st, ok := obj["status"]; ok {
		out["status"] = st
	}
	return out
}
