package exec

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/client-go/discovery"
	"k8s.io/client-go/openapi"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

type stubDiscovery struct {
	discovery.DiscoveryInterface
	lists map[string][]metav1.APIResource
	calls int
	err   error
}

func (s *stubDiscovery) ServerResourcesForGroupVersion(gv string) (*metav1.APIResourceList, error) {
	s.calls++
	if s.err != nil {
		return nil, s.err
	}
	rs, ok := s.lists[gv]
	if !ok {
		return nil, apierrors.NewNotFound(schema.GroupResource{Resource: gv}, gv)
	}
	return &metav1.APIResourceList{GroupVersion: gv, APIResources: rs}, nil
}

func stub() *stubDiscovery {
	return &stubDiscovery{lists: map[string][]metav1.APIResource{
		"v1": {
			{Name: "pods", Namespaced: true}, {Name: "pods/eviction", Namespaced: true},
			{Name: "namespaces"}, {Name: "nodes"},
		},
		"apps/v1": {{Name: "deployments", Namespaced: true}, {Name: "deployments/scale", Namespaced: true}},
	}}
}

func TestT11_ResolveRefusesWhatTheClusterDoesNotServeOrScopesDifferently(t *testing.T) {
	tests := []struct {
		name string
		req  v1alpha1.RequestFields
		ok   bool
		why  string
	}{
		{"namespaced core", v1alpha1.RequestFields{APIVersion: "v1", Resource: "pods", Namespace: "a"}, true, ""},
		{"namespaced subresource", v1alpha1.RequestFields{APIVersion: "apps/v1", Resource: "deployments", Subresource: "scale", Namespace: "a"}, true, ""},
		{"cluster-scoped", v1alpha1.RequestFields{APIVersion: "v1", Resource: "nodes"}, true, ""},
		{"unknown resource", v1alpha1.RequestFields{APIVersion: "apps/v1", Resource: "widgets", Namespace: "a"}, false, "does not serve widgets"},
		{"unknown subresource", v1alpha1.RequestFields{APIVersion: "v1", Resource: "pods", Subresource: "nope", Namespace: "a"}, false, "does not serve pods/nope"},
		{"unknown group version", v1alpha1.RequestFields{APIVersion: "gone.example.com/v9", Resource: "x", Namespace: "a"}, false, "does not serve gone.example.com/v9"},
		{"namespaced without a namespace", v1alpha1.RequestFields{APIVersion: "v1", Resource: "pods"}, false, "namespaced and the request names no namespace"},
		{"cluster-scoped with a namespace", v1alpha1.RequestFields{APIVersion: "v1", Resource: "nodes", Namespace: "a"}, false, "cluster-scoped and the request names a namespace"},
	}
	for _, tt := range tests {
		got, why, err := resolve(stub(), tt.req)
		if err != nil {
			t.Fatalf("%s: %v", tt.name, err)
		}
		if (why == "") != tt.ok || !strings.Contains(why, tt.why) {
			t.Errorf("%s: reason %q, want ok=%v containing %q", tt.name, why, tt.ok, tt.why)
		}
		if tt.ok && got.namespaced != (tt.req.Namespace != "") {
			t.Errorf("%s: namespaced = %v", tt.name, got.namespaced)
		}
	}

	boom := stub()
	boom.err = errors.New("connection refused")
	if _, why, err := resolve(boom, v1alpha1.RequestFields{APIVersion: "v1", Resource: "pods", Namespace: "a"}); err == nil || why != "" {
		t.Errorf("a discovery outage must be an error and not an Unresolvable refusal: reason %q, err %v", why, err)
	}
}

func TestT11_AKindMissingFromACachedListIsLookedUpAgain(t *testing.T) {
	s := stub()
	d := newDiscoveryCache(time.Now).through(s)
	widget := v1alpha1.RequestFields{APIVersion: "apps/v1", Resource: "widgets", Namespace: "a"}
	if _, why, err := resolve(d, widget); err != nil || why == "" {
		t.Fatalf("before the CRD: reason %q, err %v", why, err)
	}
	s.lists["apps/v1"] = append(s.lists["apps/v1"], metav1.APIResource{Name: "widgets", Namespaced: true})
	if _, why, err := resolve(d, widget); err != nil || why != "" {
		t.Errorf("after the CRD: reason %q, err %v", why, err)
	}
}

func TestT11_UnsendableRequestsNeverBecomeACall(t *testing.T) {
	base := v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbDelete, APIVersion: "v1", Resource: "pods", Namespace: "a", Name: "p"}
	with := func(f func(*v1alpha1.RequestFields)) v1alpha1.RequestFields { r := base; f(&r); return r }
	tests := []struct {
		name string
		req  v1alpha1.RequestFields
		want string
	}{
		{"fine", base, ""},
		{"delete without a name is deletecollection", with(func(r *v1alpha1.RequestFields) { r.Name = "" }), "a delete needs a name"},
		{"patch without a name", with(func(r *v1alpha1.RequestFields) {
			r.Verb = "patch"
			r.Name = ""
			r.PatchType = v1alpha1.PatchTypeMergePatch
		}), "a patch needs a name"},
		{"patch without a type", with(func(r *v1alpha1.RequestFields) { r.Verb = "patch" }), "patch type"},
		{"update verb", with(func(r *v1alpha1.RequestFields) { r.Verb = "update" }), "verb"},
		{"a name that climbs out", with(func(r *v1alpha1.RequestFields) { r.Name = ".." }), "name"},
		{"a name with a slash", with(func(r *v1alpha1.RequestFields) { r.Name = "x/y" }), "name"},
		{"a subresource that escapes", with(func(r *v1alpha1.RequestFields) { r.Subresource = "../../secrets/x" }), "subresource"},
		{"a resource with a slash", with(func(r *v1alpha1.RequestFields) { r.Resource = "pods/" }), "resource"},
		{"no resource", with(func(r *v1alpha1.RequestFields) { r.Resource = "" }), "resource"},
	}
	for _, tt := range tests {
		got := unsendable(tt.req)
		if (got == "") != (tt.want == "") || !strings.Contains(got, tt.want) {
			t.Errorf("%s: unsendable = %q, want containing %q", tt.name, got, tt.want)
		}
	}
}

func TestT20_CallPathAddressesExactlyTheNamedObject(t *testing.T) {
	r := func(verb v1alpha1.RequestVerb, apiVersion, res, sub, ns, name string) v1alpha1.RequestFields {
		return v1alpha1.RequestFields{Verb: verb, APIVersion: apiVersion, Resource: res, Subresource: sub, Namespace: ns, Name: name}
	}
	tests := []struct {
		req  v1alpha1.RequestFields
		want string
	}{
		{r("create", "v1", "pods", "", "a", ""), "/api/v1/namespaces/a/pods"},
		{r("create", "v1", "pods", "", "a", "ignored-name"), "/api/v1/namespaces/a/pods"},
		{r("create", "v1", "pods", "eviction", "a", "p"), "/api/v1/namespaces/a/pods/p/eviction"},
		{r("patch", "apps/v1", "deployments", "scale", "a", "api"), "/apis/apps/v1/namespaces/a/deployments/api/scale"},
		{r("delete", "v1", "nodes", "", "", "n1"), "/api/v1/nodes/n1"},
		{r("patch", "rbac.authorization.k8s.io/v1", "clusterroles", "", "", "system:foo"), "/apis/rbac.authorization.k8s.io/v1/clusterroles/system:foo"},
	}
	for _, tt := range tests {
		if got := callPath(tt.req); got != tt.want {
			t.Errorf("callPath(%+v) = %s, want %s", tt.req, got, tt.want)
		}
	}
}

func TestDiscoveryCache_SharesAnswersForTenMinutesAndNotFailures(t *testing.T) {
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	c := newDiscoveryCache(func() time.Time { return clock })
	d := stub()

	for range 3 {
		if _, err := c.through(d).ServerResourcesForGroupVersion("v1"); err != nil {
			t.Fatal(err)
		}
	}
	if d.calls != 1 {
		t.Fatalf("3 reads made %d discovery calls, want 1", d.calls)
	}
	other := stub()
	if _, err := c.through(other).ServerResourcesForGroupVersion("v1"); err != nil || other.calls != 0 {
		t.Errorf("a second viewer's read made %d calls (err %v), want it served from the shared cache", other.calls, err)
	}
	clock = clock.Add(discoveryTTL - time.Second)
	_, _ = c.through(d).ServerResourcesForGroupVersion("v1")
	if d.calls != 1 {
		t.Errorf("a read just inside the TTL made a call")
	}
	clock = clock.Add(2 * time.Second)
	_, _ = c.through(d).ServerResourcesForGroupVersion("v1")
	if d.calls != 2 {
		t.Errorf("a read after the TTL made %d calls in all, want 2", d.calls)
	}

	failing := stub()
	failing.err = errors.New("down")
	for range 2 {
		_, _ = c.through(failing).ServerResourcesForGroupVersion("apps/v1")
	}
	if failing.calls != 2 {
		t.Errorf("a failure was cached: %d calls for 2 reads", failing.calls)
	}
}

func TestLimiter_AWaiterGetsASlotWhenOneFreesAndLeavesWhenCancelled(t *testing.T) {
	l := newLimiter(2)
	ctx := context.Background()
	for range 2 {
		if err := l.acquire(ctx); err != nil {
			t.Fatal(err)
		}
	}
	cancelled, cancel := context.WithCancel(ctx)
	errc := make(chan error, 1)
	go func() { errc <- l.acquire(cancelled) }()
	select {
	case err := <-errc:
		t.Fatalf("a third acquire returned while both slots were held: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	cancel()
	if err := <-errc; !errors.Is(err, context.Canceled) {
		t.Errorf("a cancelled waiter got %v, want context.Canceled", err)
	}

	got := make(chan error, 1)
	go func() { got <- l.acquire(ctx) }()
	select {
	case err := <-got:
		t.Fatalf("acquired with both slots held: %v", err)
	case <-time.After(50 * time.Millisecond):
	}
	l.release()
	select {
	case err := <-got:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the waiter did not get the freed slot")
	}
}

type stubOpenAPI struct {
	viewer  string
	hash    *string
	fetches *[]string
}

func (s stubOpenAPI) Paths() (map[string]openapi.GroupVersion, error) {
	return map[string]openapi.GroupVersion{"apis/apps/v1": stubGroupVersion{s}}, nil
}

type stubGroupVersion struct{ stubOpenAPI }

func (g stubGroupVersion) ServerRelativeURL() string {
	return "/openapi/v3/apis/apps/v1?hash=" + *g.hash
}

func (g stubGroupVersion) Schema(string) ([]byte, error) {
	*g.fetches = append(*g.fetches, g.viewer)
	return []byte("doc fetched for " + g.viewer), nil
}

type openAPIStubDiscovery struct {
	discovery.DiscoveryInterface
	client openapi.Client
}

func (d openAPIStubDiscovery) OpenAPIV3() openapi.Client { return d.client }

func TestDiscoveryCache_SharesOpenAPIDocumentsButNeverAViewersClient(t *testing.T) {
	clock := time.Date(2026, 12, 6, 12, 0, 0, 0, time.UTC)
	c := newDiscoveryCache(func() time.Time { return clock })
	hash := "h1"
	var fetches []string
	read := func(viewer string) string {
		d := openAPIStubDiscovery{client: stubOpenAPI{viewer: viewer, hash: &hash, fetches: &fetches}}
		paths, err := c.through(d).OpenAPIV3().Paths()
		if err != nil {
			t.Fatal(err)
		}
		b, err := paths["apis/apps/v1"].Schema("application/json")
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}

	if got := read("alice"); got != "doc fetched for alice" {
		t.Fatalf("first read = %q", got)
	}
	if got := read("bob"); got != "doc fetched for alice" || len(fetches) != 1 {
		t.Errorf("bob's read = %q after %v fetches, want alice's cached document", got, fetches)
	}
	hash = "h2"
	if got := read("carol"); got != "doc fetched for carol" {
		t.Errorf("after the document changed, carol's read = %q", got)
	}
	clock = clock.Add(discoveryTTL + time.Second)
	if got := read("dave"); got != "doc fetched for dave" {
		t.Errorf("after the TTL, dave's read = %q, want a fetch with his own client (fetches %v)", got, fetches)
	}
}
