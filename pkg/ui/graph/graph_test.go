package graph

import (
	"context"
	"errors"
	"reflect"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
)

type fake struct {
	objs    map[string]*unstructured.Unstructured // key: resource/ns/name
	denied  map[string]bool                       // key: resource/ns/name or "list:"+resource
	listed  []ListRequest
	scopeOf map[string]string // kind -> resource
}

func key(resource, ns, name string) string { return resource + "/" + ns + "/" + name }

func (f *fake) Get(_ context.Context, ref Ref) (*unstructured.Unstructured, error) {
	k := key(ref.Resource, ref.Namespace, ref.Name)
	if f.denied[k] {
		return nil, ErrForbidden
	}
	if o, ok := f.objs[k]; ok {
		return o, nil
	}
	return nil, ErrNotFound
}

func (f *fake) List(_ context.Context, req ListRequest) ([]unstructured.Unstructured, bool, error) {
	f.listed = append(f.listed, req)
	if f.denied["list:"+req.Resource] {
		return nil, false, ErrForbidden
	}
	var out []unstructured.Unstructured
	for _, o := range f.objs {
		if o.GetNamespace() == req.Namespace && resourceOf(o) == req.Resource {
			out = append(out, *o)
		}
	}
	return out, false, nil
}

func (f *fake) Resolve(_ context.Context, _, kind string) (string, bool, error) {
	if r, ok := f.scopeOf[kind]; ok {
		return r, true, nil
	}
	return "", false, ErrNotFound
}

var resources = map[string]string{"Deployment": "deployments", "ReplicaSet": "replicasets", "Pod": "pods", "Service": "services", "PodDisruptionBudget": "poddisruptionbudgets", "HorizontalPodAutoscaler": "horizontalpodautoscalers"}

func resourceOf(o *unstructured.Unstructured) string { return resources[o.GetKind()] }

func obj(apiVersion, kind, ns, name, uid string, spec map[string]any, owner ...map[string]any) *unstructured.Unstructured {
	u := &unstructured.Unstructured{Object: map[string]any{
		"apiVersion": apiVersion, "kind": kind,
		"metadata": map[string]any{"name": name, "namespace": ns, "uid": uid},
		"spec":     spec,
	}}
	if len(owner) > 0 {
		refs := []any{}
		for _, o := range owner {
			refs = append(refs, o)
		}
		u.Object["metadata"].(map[string]any)["ownerReferences"] = refs
	}
	return u
}

func ownerOf(apiVersion, kind, name, uid string) map[string]any {
	return map[string]any{"apiVersion": apiVersion, "kind": kind, "name": name, "uid": uid, "controller": true}
}

func world() *fake {
	f := &fake{objs: map[string]*unstructured.Unstructured{}, denied: map[string]bool{}, scopeOf: map[string]string{"Deployment": "deployments", "ReplicaSet": "replicasets"}}
	add := func(o *unstructured.Unstructured) { f.objs[key(resourceOf(o), o.GetNamespace(), o.GetName())] = o }
	labels := map[string]any{"app": "api"}
	add(obj("apps/v1", "Deployment", "prod", "api", "d1", map[string]any{
		"selector": map[string]any{"matchLabels": labels},
		"template": map[string]any{"metadata": map[string]any{"labels": labels}},
	}))
	add(obj("apps/v1", "ReplicaSet", "prod", "api-1", "r1", map[string]any{
		"selector": map[string]any{"matchLabels": labels},
		"template": map[string]any{"metadata": map[string]any{"labels": labels}},
	}, ownerOf("apps/v1", "Deployment", "api", "d1")))
	add(obj("apps/v1", "ReplicaSet", "prod", "other-1", "r9", map[string]any{}, ownerOf("apps/v1", "Deployment", "other", "d9")))
	pod := obj("v1", "Pod", "prod", "api-1-x", "p1", map[string]any{}, ownerOf("apps/v1", "ReplicaSet", "api-1", "r1"))
	pod.SetLabels(map[string]string{"app": "api"})
	add(pod)
	add(obj("v1", "Service", "prod", "api", "s1", map[string]any{"selector": labels}))
	add(obj("v1", "Service", "prod", "elsewhere", "s2", map[string]any{"selector": map[string]any{"app": "web"}}))
	add(obj("v1", "Service", "prod", "headless-noselector", "s3", map[string]any{}))
	add(obj("policy/v1", "PodDisruptionBudget", "prod", "api", "b1", map[string]any{"selector": map[string]any{"matchLabels": labels}}))
	add(obj("autoscaling/v2", "HorizontalPodAutoscaler", "prod", "api", "h1", map[string]any{"scaleTargetRef": map[string]any{"apiVersion": "apps/v1", "kind": "Deployment", "name": "api"}}))
	return f
}

func names(ns []Node) []string {
	out := []string{}
	for _, n := range ns {
		out = append(out, n.Name+":"+string(n.State))
	}
	return out
}

func TestBuildDeployment(t *testing.T) {
	f := world()
	g, err := Build(context.Background(), f, Ref{Group: "apps", Version: "v1", Resource: "deployments", Kind: "Deployment", Namespace: "prod", Name: "api"})
	if err != nil {
		t.Fatal(err)
	}
	if g.Root.State != StateOK {
		t.Fatalf("root %v", g.Root)
	}
	eq := func(what string, got []Node, want ...string) {
		t.Helper()
		if want == nil {
			want = []string{}
		}
		if !reflect.DeepEqual(names(got), want) {
			t.Errorf("%s = %v, want %v", what, names(got), want)
		}
	}
	eq("owners", g.Owners)
	eq("controlled", g.Controlled, "api-1:ok")
	eq("services", g.Services, "api:ok")
	eq("pdbs", g.PodDisruptionBudgets, "api:ok")
	eq("hpas", g.HorizontalPodAutoscalers, "api:ok")
	for _, l := range f.listed {
		if l.Namespace != "prod" {
			t.Errorf("listed %s outside the namespace: %+v", l.Resource, l)
		}
	}
}

func TestBuildPodChainAndHPAOfOwner(t *testing.T) {
	g, err := Build(context.Background(), world(), Ref{Version: "v1", Resource: "pods", Kind: "Pod", Namespace: "prod", Name: "api-1-x"})
	if err != nil {
		t.Fatal(err)
	}
	if got := names(g.Owners); !reflect.DeepEqual(got, []string{"api-1:ok", "api:ok"}) {
		t.Errorf("owners = %v", got)
	}
	if got := names(g.HorizontalPodAutoscalers); !reflect.DeepEqual(got, []string{"api:ok"}) {
		t.Errorf("hpas via the owning Deployment = %v", got)
	}
	if got := names(g.Services); !reflect.DeepEqual(got, []string{"api:ok"}) {
		t.Errorf("services = %v", got)
	}
}

func TestBuildDegrades(t *testing.T) {
	root := Ref{Version: "v1", Resource: "pods", Kind: "Pod", Namespace: "prod", Name: "api-1-x"}
	t.Run("owner forbidden", func(t *testing.T) {
		f := world()
		f.denied[key("replicasets", "prod", "api-1")] = true
		g, err := Build(context.Background(), f, root)
		if err != nil || len(g.Owners) != 1 || g.Owners[0].State != StateNoAccess {
			t.Fatalf("%v %+v", err, g.Owners)
		}
	})
	t.Run("owner gone", func(t *testing.T) {
		f := world()
		delete(f.objs, key("replicasets", "prod", "api-1"))
		g, err := Build(context.Background(), f, root)
		if err != nil || len(g.Owners) != 1 || g.Owners[0].State != StateNotFound {
			t.Fatalf("%v %+v", err, g.Owners)
		}
	})
	t.Run("list forbidden is a gap", func(t *testing.T) {
		f := world()
		f.denied["list:services"] = true
		g, err := Build(context.Background(), f, root)
		if err != nil || len(g.Gaps) != 1 || g.Gaps[0].What != "services" || len(g.Services) != 0 || len(g.PodDisruptionBudgets) != 1 {
			t.Fatalf("%v %+v", err, g)
		}
	})
	t.Run("root forbidden", func(t *testing.T) {
		f := world()
		f.denied[key("pods", "prod", "api-1-x")] = true
		g, err := Build(context.Background(), f, root)
		if err != nil || g.Root.State != StateNoAccess {
			t.Fatalf("%v %+v", err, g)
		}
	})
	t.Run("root missing", func(t *testing.T) {
		r := root
		r.Name = "gone"
		g, err := Build(context.Background(), world(), r)
		if err != nil || g.Root.State != StateNotFound {
			t.Fatalf("%v %+v", err, g)
		}
	})
	t.Run("other errors fail", func(t *testing.T) {
		_, err := Build(context.Background(), &errReader{}, root)
		if err == nil {
			t.Fatal("want an error")
		}
	})
}

type errReader struct{ fake }

func (*errReader) Get(context.Context, Ref) (*unstructured.Unstructured, error) {
	return nil, errors.New("boom")
}

func TestBuildClusterScopedNeverLists(t *testing.T) {
	f := world()
	f.objs[key("nodes", "", "n1")] = obj("v1", "Node", "", "n1", "n1u", map[string]any{})
	g, err := Build(context.Background(), f, Ref{Version: "v1", Resource: "nodes", Kind: "Node", Name: "n1"})
	if err != nil || g.Root.State != StateOK || len(f.listed) != 0 {
		t.Fatalf("%v %+v listed=%v", err, g, f.listed)
	}
}
