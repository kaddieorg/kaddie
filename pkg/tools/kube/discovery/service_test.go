package discovery_test

import (
	"context"
	"errors"
	"slices"
	"strings"
	"sync"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"

	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	kd "github.com/kaddieorg/kaddie/pkg/tools/kube/discovery"
)

type fakeDiscovery struct {
	mu     sync.Mutex
	groups []*metav1.APIGroup
	lists  []*metav1.APIResourceList
	err    error
}

func (f *fakeDiscovery) ServerGroupsAndResources() ([]*metav1.APIGroup, []*metav1.APIResourceList, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.groups, f.lists, f.err
}

func (f *fakeDiscovery) set(groups []*metav1.APIGroup, lists []*metav1.APIResourceList, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.groups, f.lists, f.err = groups, lists, err
}

type fakeReviewer struct {
	mu    sync.Mutex
	allow map[string]bool // "group/resource"
	err   error
	calls int
}

func (f *fakeReviewer) CanList(_ context.Context, group, resource string) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.calls++
	return f.allow[group+"/"+resource], f.err
}

func (f *fakeReviewer) grant(keys ...string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.allow = map[string]bool{}
	for _, k := range keys {
		f.allow[k] = true
	}
}

type fakeProposals []proposal.ReadType

func (f fakeProposals) OpenReadProposals() []proposal.ReadType { return f }

var (
	listVerbs = metav1.Verbs{"get", "list", "watch"}
	group     = func(name, preferred string, versions ...string) *metav1.APIGroup {
		g := &metav1.APIGroup{Name: name, PreferredVersion: metav1.GroupVersionForDiscovery{Version: preferred}}
		for _, v := range versions {
			g.Versions = append(g.Versions, metav1.GroupVersionForDiscovery{Version: v})
		}
		return g
	}
)

func clusterShape() ([]*metav1.APIGroup, []*metav1.APIResourceList) {
	groups := []*metav1.APIGroup{
		group("", "v1", "v1"),
		group("apps", "v1", "v1"),
		group("widgets.example.com", "v2", "v1", "v2"),
		group("metrics.k8s.io", "v1beta1", "v1beta1"),
	}
	lists := []*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "pods", Kind: "Pod", Namespaced: true, ShortNames: []string{"po"}, Verbs: listVerbs},
			{Name: "pods/log", Kind: "Pod", Namespaced: true, Verbs: metav1.Verbs{"get"}},
			{Name: "nodes", Kind: "Node", Verbs: listVerbs},
			{Name: "secrets", Kind: "Secret", Namespaced: true, Verbs: listVerbs},
			{Name: "bindings", Kind: "Binding", Namespaced: true, Verbs: metav1.Verbs{"create"}},
		}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments", Kind: "Deployment", Namespaced: true, Verbs: listVerbs},
		}},
		{GroupVersion: "widgets.example.com/v1", APIResources: []metav1.APIResource{
			{Name: "widgets", Kind: "Widget", Namespaced: true, Verbs: listVerbs},
		}},
		{GroupVersion: "widgets.example.com/v2", APIResources: []metav1.APIResource{
			{Name: "widgets", Kind: "Widget", Namespaced: true, Verbs: listVerbs},
		}},
		{GroupVersion: "metrics.k8s.io/v1beta1", APIResources: []metav1.APIResource{
			{Name: "pods", Kind: "PodMetrics", Namespaced: true, Verbs: metav1.Verbs{"get", "list"}},
		}},
	}
	return groups, lists
}

func newService(t *testing.T, rev *fakeReviewer, props kd.ReadProposals) (*kd.Service, *fakeDiscovery) {
	t.Helper()
	g, l := clusterShape()
	disc := &fakeDiscovery{groups: g, lists: l}
	cfg := kd.Config{Discovery: disc, Reviewer: rev}
	if props != nil {
		cfg.Proposals = props
	}
	s := kd.New(cfg)
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	return s, disc
}

func byRef(s *kd.Service) map[string]kd.Type {
	out := map[string]kd.Type{}
	for _, ty := range s.Snapshot().Types {
		out[ty.Ref()] = ty
	}
	return out
}

func TestSnapshot_TypesStatusesAndOrder(t *testing.T) {
	rev := &fakeReviewer{}
	rev.grant("/pods", "/nodes", "apps/deployments", "metrics.k8s.io/pods")
	s, _ := newService(t, rev, fakeProposals{{Group: "widgets.example.com", Resource: "widgets"}})
	if !s.Ready() {
		t.Fatal("not ready after a refresh")
	}
	var order []string
	for _, ty := range s.Snapshot().Types {
		order = append(order, ty.Ref())
	}
	want := []string{"nodes", "pods", "secrets", "deployments.apps", "pods.metrics.k8s.io", "widgets.widgets.example.com"}
	if !slices.Equal(order, want) {
		t.Errorf("types = %v, want %v (no subresources, no resource without list, core group first)", order, want)
	}
	got := byRef(s)
	for ref, st := range map[string]kd.Status{
		"pods": kd.Readable, "nodes": kd.Readable, "deployments.apps": kd.Readable,
		"secrets": kd.TypeOnly, "widgets.widgets.example.com": kd.ReadProposed,
	} {
		if got[ref].Status != st {
			t.Errorf("%s status = %q, want %q", ref, got[ref].Status, st)
		}
	}
	w := got["widgets.widgets.example.com"]
	if w.Version != "v2" || !slices.Equal(w.Versions, []string{"v2", "v1"}) {
		t.Errorf("widgets version %q versions %v: want the preferred v2 first", w.Version, w.Versions)
	}
	if !got["pods"].Namespaced || got["nodes"].Namespaced {
		t.Error("scope not carried")
	}
}

func TestSnapshot_ReadableTypeBecomesTypeOnlyWhenTheRuleIsRemoved(t *testing.T) {
	rev := &fakeReviewer{}
	rev.grant("widgets.example.com/widgets")
	s, _ := newService(t, rev, nil)
	if got := byRef(s)["widgets.widgets.example.com"].Status; got != kd.Readable {
		t.Fatalf("status = %q", got)
	}
	rev.grant()
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := byRef(s)["widgets.widgets.example.com"].Status; got != kd.TypeOnly {
		t.Errorf("after the rule is removed: %q", got)
	}
}

func TestRefresh_FailureKeepsThePreviousSnapshot(t *testing.T) {
	rev := &fakeReviewer{}
	rev.grant("/pods")
	s, disc := newService(t, rev, nil)
	before := s.Snapshot()

	disc.set(nil, nil, errors.New("apiserver down"))
	if err := s.Refresh(context.Background()); err == nil {
		t.Fatal("refresh succeeded against a failing discovery")
	}
	rev.err = errors.New("review failed")
	g, l := clusterShape()
	disc.set(g, l, nil)
	if err := s.Refresh(context.Background()); err == nil {
		t.Fatal("refresh succeeded with failing access reviews")
	}
	if s.Snapshot() != before {
		t.Error("a failed rebuild replaced the snapshot")
	}
}

func TestRefresh_AGroupThatIsDownKeepsItsLastTypes(t *testing.T) {
	rev := &fakeReviewer{}
	rev.grant("metrics.k8s.io/pods", "/pods")
	s, disc := newService(t, rev, nil)
	if _, ok := byRef(s)["pods.metrics.k8s.io"]; !ok {
		t.Fatal("setup: no metrics type")
	}
	g, l := clusterShape()
	l = l[:len(l)-1] // metrics.k8s.io/v1beta1 unreachable
	disc.set(g, l, &discovery.ErrGroupDiscoveryFailed{Groups: map[schema.GroupVersion]error{{Group: "metrics.k8s.io", Version: "v1beta1"}: errors.New("503")}})
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatalf("a partial discovery failure failed the refresh: %v", err)
	}
	if got := byRef(s)["pods.metrics.k8s.io"]; got.Resource == "" {
		t.Error("the unreachable group's types were dropped")
	}
}

func str(s string) *string { return &s }

func TestLookup(t *testing.T) {
	rev := &fakeReviewer{}
	s, _ := newService(t, rev, nil)
	tests := []struct {
		name    string
		kind    string
		group   *string
		want    string // Ref
		wantErr string
	}{
		{"kind", "Deployment", nil, "deployments.apps", ""},
		{"plural", "deployments", nil, "deployments.apps", ""},
		{"any case", "dEpLoYmEnTs", nil, "deployments.apps", ""},
		{"core kind with exact kind match wins over plural-only match", "Pod", nil, "pods", ""},
		{"plural shared by two groups is ambiguous", "pods", nil, "", "pods, pods.metrics.k8s.io"},
		{"group disambiguates", "pods", str("metrics.k8s.io"), "pods.metrics.k8s.io", ""},
		{"empty group is the core group", "pods", str(""), "pods", ""},
		{"unknown", "gadgets", nil, "", `no API type matches kind "gadgets"`},
		{"known kind in the wrong group", "Deployment", str("batch"), "", `in group "batch"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := s.Lookup(tt.kind, tt.group)
			if tt.wantErr != "" {
				var ae *api.Error
				if !errors.As(err, &ae) || ae.Reason != api.ReasonInvalidArguments || !strings.Contains(ae.Message, tt.wantErr) {
					t.Fatalf("err = %v, want InvalidArguments containing %q", err, tt.wantErr)
				}
				return
			}
			if err != nil || got.Ref() != tt.want {
				t.Errorf("got %q, %v, want %q", got.Ref(), err, tt.want)
			}
		})
	}
}

func TestResolveReadable(t *testing.T) {
	rev := &fakeReviewer{}
	rev.grant("/pods")
	s, _ := newService(t, rev, fakeProposals{{Group: "", Resource: "nodes"}})

	if ty, err := s.ResolveReadable(context.Background(), "Pod", nil); err != nil || ty.Status != kd.Readable {
		t.Fatalf("a readable type: %+v, %v", ty, err)
	}

	forbidden := func(kind, want string) {
		t.Helper()
		_, err := s.ResolveReadable(context.Background(), kind, nil)
		var ae *api.Error
		if !errors.As(err, &ae) || ae.Reason != api.ReasonForbidden || !strings.Contains(ae.Message, want) {
			t.Errorf("%s: err = %v, want Forbidden containing %q", kind, err, want)
		}
	}
	forbidden("secrets", "type-only")
	forbidden("nodes", "read-proposed")

	rev.grant("/pods", "/secrets")
	ty, err := s.ResolveReadable(context.Background(), "secrets", nil)
	if err != nil || ty.Status != kd.Readable {
		t.Fatalf("a rule that landed since the rebuild: %+v, %v", ty, err)
	}
	if byRef(s)["secrets"].Status != kd.Readable {
		t.Error("the snapshot still calls it type-only")
	}
}

func TestDenied_FlipsTheSnapshotAtOnce(t *testing.T) {
	rev := &fakeReviewer{}
	rev.grant("/pods")
	s, _ := newService(t, rev, nil)
	ty, _ := s.Lookup("pods", str(""))
	s.Denied(ty)
	if got := byRef(s)["pods"].Status; got != kd.TypeOnly {
		t.Errorf("status = %q", got)
	}
}

func TestResourceOf(t *testing.T) {
	s, _ := newService(t, &fakeReviewer{}, nil)
	if r, ok := s.ResourceOf("apps", "Deployment"); !ok || r != "deployments" {
		t.Errorf("ResourceOf = %q, %v", r, ok)
	}
	if _, ok := s.ResourceOf("apps", "Nope"); ok {
		t.Error("an unknown kind resolved")
	}
}

func TestLookupBeforeTheFirstSnapshotIsInternal(t *testing.T) {
	s := kd.New(kd.Config{Discovery: &fakeDiscovery{}, Reviewer: &fakeReviewer{}})
	_, err := s.Lookup("pods", nil)
	var ae *api.Error
	if !errors.As(err, &ae) || ae.Reason != api.ReasonInternal {
		t.Errorf("err = %v", err)
	}
	if s.Ready() || s.Snapshot() != nil {
		t.Error("ready with no snapshot")
	}
}

// kaddie-tools' own role may list sreconfigs, but base §5.4 lets
// kaddie-agent-read alone decide, and its rule forbids every kaddie.org
// resource except sreproposals. The reviewer says nothing about that.
func TestKaddieOrgIsReadableOnlyForSREProposals(t *testing.T) {
	disc := &fakeDiscovery{
		groups: []*metav1.APIGroup{group("kaddie.org", "v1alpha1", "v1alpha1")},
		lists: []*metav1.APIResourceList{{GroupVersion: "kaddie.org/v1alpha1", APIResources: []metav1.APIResource{
			{Name: "sreconfigs", Kind: "SREConfig", Verbs: listVerbs},
			{Name: "sreproposals", Kind: "SREProposal", Namespaced: true, Verbs: listVerbs},
			{Name: "sretriggers", Kind: "SRETrigger", Namespaced: true, Verbs: listVerbs},
		}}},
	}
	rev := &fakeReviewer{}
	rev.grant("kaddie.org/sreconfigs", "kaddie.org/sreproposals", "kaddie.org/sretriggers")
	s := kd.New(kd.Config{Discovery: disc, Reviewer: rev})
	if err := s.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := byRef(s)
	if got["sreproposals.kaddie.org"].Status != kd.Readable {
		t.Errorf("sreproposals = %q, want readable", got["sreproposals.kaddie.org"].Status)
	}
	for _, ref := range []string{"sreconfigs.kaddie.org", "sretriggers.kaddie.org"} {
		if got[ref].Status != kd.TypeOnly {
			t.Errorf("%s = %q, want type-only", ref, got[ref].Status)
		}
	}
	// The live re-check for a type that isn't readable must not flip it either.
	_, err := s.ResolveReadable(context.Background(), "sreconfigs", str("kaddie.org"))
	var ae *api.Error
	if !errors.As(err, &ae) || ae.Reason != api.ReasonForbidden {
		t.Errorf("ResolveReadable(sreconfigs) = %v, want Forbidden", err)
	}
	if _, err := s.ResolveReadable(context.Background(), "sreproposals", str("kaddie.org")); err != nil {
		t.Errorf("ResolveReadable(sreproposals) = %v", err)
	}
}
