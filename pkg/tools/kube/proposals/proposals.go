// Package proposals is kaddie-tools' view of SREProposals in kaddie-system
// (kaddie-tools tab §12.1, §12.4): a cache indexed on spec.sessionId and
// spec.runId for the harness's reads of its own proposals, and the open read
// proposals discovery reports as read-proposed. Everything it returns is
// redacted like any other read.
package proposals

import (
	"context"
	"encoding/json"
	"fmt"
	"sort"

	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/rest"
	toolscache "k8s.io/client-go/tools/cache"
	"sigs.k8s.io/controller-runtime/pkg/cache"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/server"
)

const (
	IndexSession = "spec.sessionId"
	IndexRun     = "spec.runId"
)

type Redactor interface {
	RedactObject(ctx context.Context, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error)
}

type Store struct {
	Reader    client.Reader
	Namespace string
	Redactor  Redactor
}

var proposalGVK = v1alpha1.GroupVersion.WithKind("SREProposal")

func (s *Store) List(ctx context.Context, by server.ProposalBy, id string) (api.Proposals, error) {
	field := IndexSession
	if by == server.ByRun {
		field = IndexRun
	}
	var list v1alpha1.SREProposalList
	if err := s.Reader.List(ctx, &list, client.InNamespace(s.Namespace), client.MatchingFields{field: id}); err != nil {
		return api.Proposals{}, fmt.Errorf("listing proposals: %w", err)
	}
	items := list.Items
	sort.Slice(items, func(i, j int) bool {
		a, b := items[i].CreationTimestamp, items[j].CreationTimestamp
		if !a.Equal(&b) {
			return a.Before(&b)
		}
		return items[i].Name < items[j].Name
	})
	out := api.Proposals{Items: make([]api.ProposalView, 0, len(items))}
	for i := range items {
		v, err := s.view(ctx, &items[i])
		if err != nil {
			return api.Proposals{}, err
		}
		out.Items = append(out.Items, v)
	}
	return out, nil
}

func (s *Store) view(ctx context.Context, p *v1alpha1.SREProposal) (api.ProposalView, error) {
	raw, err := runtime.DefaultUnstructuredConverter.ToUnstructured(p)
	if err != nil {
		return api.ProposalView{}, fmt.Errorf("proposal %s: %w", p.Name, err)
	}
	raw["apiVersion"], raw["kind"] = v1alpha1.GroupVersion.String(), proposalGVK.Kind
	red, err := s.Redactor.RedactObject(ctx, proposalGVK, raw)
	if err != nil {
		return api.ProposalView{}, err
	}
	v := api.ProposalView{Name: p.Name, UID: string(p.UID), CreationTimestamp: p.CreationTimestamp.Time}
	spec, err := catalog.JSON(red["spec"])
	if err != nil {
		return api.ProposalView{}, err
	}
	v.Spec = json.RawMessage(spec)
	if st, ok := red["status"].(map[string]any); ok && len(st) > 0 {
		status, err := catalog.JSON(st)
		if err != nil {
			return api.ProposalView{}, err
		}
		v.Status = json.RawMessage(status)
	}
	return v, nil
}

func (s *Store) OpenReadProposals() []proposal.ReadType {
	var list v1alpha1.SREProposalList
	if err := s.Reader.List(context.Background(), &list, client.InNamespace(s.Namespace)); err != nil {
		return nil
	}
	seen := map[proposal.ReadType]bool{}
	var out []proposal.ReadType
	for i := range list.Items {
		p := &list.Items[i]
		if !open(p) {
			continue
		}
		for _, ref := range proposal.ReadProposalTypes(p) {
			if !seen[ref] {
				seen[ref] = true
				out = append(out, ref)
			}
		}
	}
	return out
}

func open(p *v1alpha1.SREProposal) bool {
	if p.Status.Execution != nil && p.Status.Execution.Phase != "" {
		return false
	}
	return p.Status.Approval == nil || p.Status.Approval.Phase == ""
}

// Setup returns a cache of SREProposals in namespace with the two indexes, and
// the Store that reads from it. The caller starts the cache and waits for it
// to sync.
func Setup(ctx context.Context, cfg *rest.Config, scheme *runtime.Scheme, namespace string, red Redactor) (cache.Cache, *Store, error) {
	c, err := cache.New(cfg, cache.Options{
		Scheme:            scheme,
		DefaultNamespaces: map[string]cache.Config{namespace: {}},
		ByObject:          map[client.Object]cache.ByObject{&v1alpha1.SREProposal{}: {}},
	})
	if err != nil {
		return nil, nil, fmt.Errorf("proposal cache: %w", err)
	}
	for field, value := range map[string]func(*v1alpha1.SREProposal) string{
		IndexSession: func(p *v1alpha1.SREProposal) string { return p.Spec.SessionID },
		IndexRun:     func(p *v1alpha1.SREProposal) string { return p.Spec.RunID },
	} {
		if err := c.IndexField(ctx, &v1alpha1.SREProposal{}, field, indexer(value)); err != nil {
			return nil, nil, fmt.Errorf("proposal index %s: %w", field, err)
		}
	}
	return c, &Store{Reader: c, Namespace: namespace, Redactor: red}, nil
}

func indexer(value func(*v1alpha1.SREProposal) string) client.IndexerFunc {
	return func(o client.Object) []string {
		p, ok := o.(*v1alpha1.SREProposal)
		if !ok {
			return nil
		}
		if v := value(p); v != "" {
			return []string{v}
		}
		return nil
	}
}

func OnReadProposalChange(ctx context.Context, c cache.Cache, fn func()) error {
	inf, err := c.GetInformer(ctx, &v1alpha1.SREProposal{})
	if err != nil {
		return err
	}
	isRead := func(o any) bool {
		if t, ok := o.(toolscache.DeletedFinalStateUnknown); ok {
			o = t.Obj
		}
		p, ok := o.(*v1alpha1.SREProposal)
		if !ok {
			return false
		}
		return len(proposal.ReadProposalTypes(p)) > 0
	}
	_, err = inf.AddEventHandler(toolscache.ResourceEventHandlerFuncs{
		AddFunc: func(o any) {
			if isRead(o) {
				fn()
			}
		},
		UpdateFunc: func(_, o any) {
			if isRead(o) {
				fn()
			}
		},
		DeleteFunc: func(o any) {
			if isRead(o) {
				fn()
			}
		},
	})
	return err
}
