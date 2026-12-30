package preview_test

import (
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utiljson "k8s.io/apimachinery/pkg/util/json"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/render"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
)

var cluster = preview.NewCluster("v1.31.4",
	[]*metav1.APIGroup{{Name: "metrics.k8s.io", Versions: []metav1.GroupVersionForDiscovery{{GroupVersion: "metrics.k8s.io/v1beta1"}}}},
	[]*metav1.APIResourceList{
		{GroupVersion: "v1", APIResources: []metav1.APIResource{
			{Name: "configmaps", Kind: "ConfigMap", Namespaced: true},
			{Name: "namespaces", Kind: "Namespace"},
		}},
		{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{
			{Name: "deployments/scale", Kind: "Scale", Namespaced: true},
			{Name: "deployments", Kind: "Deployment", Namespaced: true},
		}},
		{GroupVersion: "batch/v1", APIResources: []metav1.APIResource{{Name: "jobs", Kind: "Job", Namespaced: true}}},
	})

var (
	shop = v1alpha1.DeployPath{Name: "shop", Path: "apps/shop", Tool: "Plain", Namespace: "shop"}
	caps = preview.Limits{Requests: 200, Bytes: 512 << 10}
)

func parse(t *testing.T, manifests ...string) []unstructured.Unstructured {
	t.Helper()
	var out []unstructured.Unstructured
	for _, m := range manifests {
		converted, err := yaml.YAMLToJSON([]byte(m))
		if err != nil {
			t.Fatal(err)
		}
		var o unstructured.Unstructured
		if err := utiljson.Unmarshal(converted, &o.Object); err != nil {
			t.Fatal(err)
		}
		out = append(out, o)
	}
	return out
}

func lines(requests []v1alpha1.RenderedRequest) []string {
	var out []string
	for _, r := range requests {
		out = append(out, strings.TrimSpace(fmt.Sprintf("%s %s %s %s/%s %s %s", r.Verb, r.APIVersion, r.Resource, r.Namespace, r.Name, r.PatchType, r.Body)))
	}
	return out
}

func configMap(name, rest string) string {
	return "{apiVersion: v1, kind: ConfigMap, metadata: {name: " + name + "}" + rest + "}"
}

func deployment(spec string) string {
	return "{apiVersion: apps/v1, kind: Deployment, metadata: {name: api}, spec: " + spec + "}"
}

const merge = "application/merge-patch+json"

func TestGT35_DiffOfTwoRenders(t *testing.T) {
	const crontab = "{apiVersion: example.com/v1, kind: CronTab, metadata: {name: a}, spec: %s}"
	for name, tc := range map[string]struct {
		before, after []string
		want          []string
	}{
		"nothing changes":     {[]string{configMap("a", "")}, []string{configMap("a", "")}, nil},
		"nothing is declared": {nil, nil, nil},
		"an object is added": {
			nil, []string{configMap("a", ", data: {k: '<&>'}")},
			[]string{`create v1 configmaps shop/a  {"apiVersion":"v1","data":{"k":"<&>"},"kind":"ConfigMap","metadata":{"name":"a"}}`},
		},
		"an object is removed": {[]string{configMap("a", "")}, nil, []string{"delete v1 configmaps shop/a"}},
		"fields are set, added and removed": {
			[]string{deployment("{replicas: 1, paused: true, strategy: {type: Recreate}}")},
			[]string{deployment("{replicas: 2, strategy: {type: Recreate, x: {w: 1}}}")},
			[]string{"patch apps/v1 deployments shop/api " + merge + ` {"spec":{"paused":null,"replicas":2,"strategy":{"x":{"w":1}}}}`},
		},
		"a list is replaced whole": {
			[]string{deployment("{c: [{name: a, image: a:1}, {name: b, image: b:1}]}")},
			[]string{deployment("{c: [{name: a, image: a:2}, {name: b, image: b:1}]}")},
			[]string{"patch apps/v1 deployments shop/api " + merge + ` {"spec":{"c":[{"image":"a:2","name":"a"},{"image":"b:1","name":"b"}]}}`},
		},
		"a scalar becomes an object, and an object a scalar": {
			[]string{configMap("a", ", x: 1, w: {z: 1}")}, []string{configMap("a", ", x: {z: 1}, w: 1")},
			[]string{"patch v1 configmaps shop/a " + merge + ` {"w":1,"x":{"z":1}}`},
		},
		"a large integer changes in its last digit": {
			[]string{deployment("{q: 9007199254740992}")}, []string{deployment("{q: 9007199254740993}")},
			[]string{"patch apps/v1 deployments shop/api " + merge + ` {"spec":{"q":9007199254740993}}`},
		},
		"the deploy path's namespace is written out": {
			[]string{configMap("a", "")}, []string{"{apiVersion: v1, kind: ConfigMap, metadata: {name: a, namespace: shop}}"}, nil,
		},
		"an object moves to another namespace": {
			[]string{configMap("a", "")}, []string{"{apiVersion: v1, kind: ConfigMap, metadata: {name: a, namespace: other}}"},
			[]string{
				`create v1 configmaps other/a  {"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a","namespace":"other"}}`,
				"delete v1 configmaps shop/a",
			},
		},
		"a cluster-scoped object gets no namespace": {
			[]string{"{apiVersion: v1, kind: Namespace, metadata: {name: a}}"},
			[]string{"{apiVersion: v1, kind: Namespace, metadata: {name: a, namespace: x, labels: {b: c}}}"},
			[]string{"patch v1 namespaces /a " + merge + ` {"metadata":{"labels":{"b":"c"}}}`},
		},
		"the version of a kind changes": {
			[]string{"{apiVersion: apps/v1beta1, kind: Deployment, metadata: {name: api}}"},
			[]string{"{apiVersion: apps/v1, kind: Deployment, metadata: {name: api}}"},
			[]string{"patch apps/v1 deployments shop/api " + merge + ` {"apiVersion":"apps/v1"}`},
		},
		"creates and patches come as rendered, then deletes": {
			[]string{configMap("gone2", ""), configMap("z", ""), configMap("gone1", "")},
			[]string{configMap("new", ""), configMap("z", ", data: {a: b}")},
			[]string{
				`create v1 configmaps shop/new  {"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"new"}}`,
				"patch v1 configmaps shop/z " + merge + ` {"data":{"a":"b"}}`,
				"delete v1 configmaps shop/gone2",
				"delete v1 configmaps shop/gone1",
			},
		},
		"only the order changes": {
			[]string{configMap("a", ""), configMap("b", "")}, []string{configMap("b", ""), configMap("a", "")}, nil,
		},
		"an object is declared twice, the same": {
			nil, []string{configMap("a", ""), configMap("a", "")},
			[]string{`create v1 configmaps shop/a  {"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"a"}}`},
		},
		"an object was declared twice before": {
			[]string{configMap("a", ""), configMap("a", ", x: 1")}, []string{configMap("a", ""), configMap("a", ", x: 1")}, nil,
		},
		"an object the server names": {
			[]string{"{apiVersion: batch/v1, kind: Job, metadata: {generateName: a-}, q: 1}"},
			[]string{"{apiVersion: batch/v1, kind: Job, metadata: {generateName: a-}, q: 2}"},
			[]string{`create batch/v1 jobs shop/  {"apiVersion":"batch/v1","kind":"Job","metadata":{"generateName":"a-"},"q":2}`},
		},
		"a kind the cluster doesn't serve stays the same": {
			[]string{fmt.Sprintf(crontab, "1"), configMap("a", "")}, []string{fmt.Sprintf(crontab, "1")},
			[]string{"delete v1 configmaps shop/a"},
		},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := preview.Diff(shop, parse(t, tc.before...), parse(t, tc.after...), cluster, caps)
			if err != nil {
				t.Fatal(err)
			}
			if !slices.Equal(lines(got), tc.want) {
				t.Errorf("got:\n%s\nwant:\n%s", strings.Join(lines(got), "\n"), strings.Join(tc.want, "\n"))
			}
		})
	}
}

func TestADeployPathWithoutANamespaceDeploysToDefault(t *testing.T) {
	got, err := preview.Diff(v1alpha1.DeployPath{}, parse(t, configMap("a", "")), nil, cluster, caps)
	if err != nil || len(got) != 1 || got[0].Namespace != "default" {
		t.Errorf("got %q, %v", lines(got), err)
	}
}

func TestAChangeThatIsNoRequestIsUnrenderable(t *testing.T) {
	for name, tc := range map[string]struct {
		before, after []string
		message       string
	}{
		"a kind the cluster doesn't serve": {nil, []string{"{apiVersion: example.com/v1, kind: CronTab, metadata: {name: a}}"}, "CronTab shop/a"},
		"a second declaration":             {[]string{configMap("a", "")}, []string{configMap("a", ", x: 1"), configMap("a", "")}, "more than once"},
		"no name":                          {nil, []string{"{apiVersion: v1, kind: ConfigMap}"}, "no name"},
		"a name that is too long":          {nil, []string{configMap(strings.Repeat("a", 254), "")}, "too long"},
		"a namespace that is too long":     {nil, []string{"{apiVersion: v1, kind: ConfigMap, metadata: {name: a, namespace: " + strings.Repeat("a", 64) + "}}"}, "too long"},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := preview.Diff(shop, parse(t, tc.before...), parse(t, tc.after...), cluster, caps)
			var unrenderable *render.UnrenderableError
			if !errors.As(err, &unrenderable) || !strings.Contains(unrenderable.Message, tc.message) {
				t.Errorf("got %q and %v", lines(got), err)
			}
		})
	}
}

func TestRequestsThatDoNotFitAreTooLarge(t *testing.T) {
	var three []string
	for i := range 3 {
		three = append(three, configMap(fmt.Sprint("a", i), ", x: "+strings.Repeat("x", 100)))
	}
	big := func(n int) []string { return []string{configMap("a", ", x: "+strings.Repeat("x", n))} }
	for name, tc := range map[string]struct {
		after    []string
		limits   preview.Limits
		tooLarge bool
	}{
		"as many requests as allowed": {three, preview.Limits{Requests: 3, Bytes: 1000}, false},
		"one request too many":        {three, preview.Limits{Requests: 2, Bytes: 1000}, true},
		"too many bytes":              {three, preview.Limits{Requests: 3, Bytes: 300}, true},
		"a body under 64 KiB":         {big(65000), caps, false},
		"a body over 64 KiB":          {big(65536), caps, true},
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := preview.Diff(shop, nil, parse(t, tc.after...), cluster, tc.limits); errors.Is(err, preview.ErrTooLarge) != tc.tooLarge {
				t.Errorf("got %v", err)
			}
		})
	}
}

func requests(names ...string) []v1alpha1.RenderedRequest {
	var out []v1alpha1.RenderedRequest
	for _, name := range names {
		out = append(out, v1alpha1.RenderedRequest{RequestFields: v1alpha1.RequestFields{Verb: v1alpha1.RequestVerbDelete, Name: name}})
	}
	return out
}

func outcome(name string, err error, names ...string) preview.Outcome {
	return preview.Outcome{DeployPath: v1alpha1.DeployPath{Name: name, Tool: "Helm", Namespace: "shop"}, Requests: requests(names...), Err: err}
}

func TestStatus(t *testing.T) {
	head := v1alpha1.RenderStatus{HeadTreeSHA: "e2f0", RendererVersion: "1.4.0"}
	path := func(name string, rendered *bool, reason string, indexes ...int64) v1alpha1.RenderedDeployPath {
		return v1alpha1.RenderedDeployPath{Name: name, Tool: "Helm", Namespace: "shop", Rendered: rendered, Reason: reason, RequestIndexes: indexes}
	}
	noFile := &render.UnrenderableError{Message: "no such file"}
	var many []preview.Outcome
	for i := range 51 {
		many = append(many, outcome(fmt.Sprint(i), nil))
	}
	for name, tc := range map[string]struct {
		outcomes  []preview.Outcome
		limits    preview.Limits
		phase     v1alpha1.RenderPhase
		reason    string
		paths     []v1alpha1.RenderedDeployPath
		requested []v1alpha1.RenderedRequest
	}{
		"rendered": {
			[]preview.Outcome{outcome("a", nil, "x", "y"), outcome("b", nil), outcome("c", nil, "x")}, caps, "Rendered", "",
			[]v1alpha1.RenderedDeployPath{path("a", new(true), "", 0, 1), path("b", new(true), ""), path("c", new(true), "", 2)}, requests("x", "y", "x"),
		},
		"one deploy path can't be rendered": {
			[]preview.Outcome{outcome("a", noFile), outcome("b", nil, "x")}, caps, "Unrenderable", "",
			[]v1alpha1.RenderedDeployPath{path("a", new(false), "no such file"), path("b", new(true), "", 0)}, requests("x"),
		},
		"a sandbox limit fails it all": {
			[]preview.Outcome{outcome("a", nil, "x"), outcome("b", &render.LimitError{Limit: render.LimitMemory}), outcome("c", nil)}, caps, "Failed", "SandboxLimit",
			[]v1alpha1.RenderedDeployPath{path("a", nil, ""), path("b", new(false), "the render went over the sandbox's memory limit"), path("c", nil, "")}, nil,
		},
		"one deploy path has too many requests": {
			[]preview.Outcome{outcome("a", preview.ErrTooLarge), outcome("b", nil)}, caps, "Failed", "TooLarge",
			[]v1alpha1.RenderedDeployPath{path("a", nil, ""), path("b", nil, "")}, nil,
		},
		"together they have too many requests": {
			[]preview.Outcome{outcome("a", nil, "x"), outcome("b", nil, "y")}, preview.Limits{Requests: 1, Bytes: 1000}, "Failed", "TooLarge",
			[]v1alpha1.RenderedDeployPath{path("a", nil, ""), path("b", nil, "")}, nil,
		},
		"together they have too many bytes": {
			[]preview.Outcome{outcome("a", nil, "x"), outcome("b", nil, "y")}, preview.Limits{Requests: 2, Bytes: 100}, "Failed", "TooLarge",
			[]v1alpha1.RenderedDeployPath{path("a", nil, ""), path("b", nil, "")}, nil,
		},
		"more deploy paths than the status holds": {many, caps, "Failed", "TooLarge", nil, nil},
	} {
		t.Run(name, func(t *testing.T) {
			got, err := preview.Status(head, tc.outcomes, tc.limits)
			if err != nil {
				t.Fatal(err)
			}
			if got.HeadTreeSHA != "e2f0" || got.RendererVersion != "1.4.0" || got.Phase != tc.phase || got.Reason != tc.reason || !reflect.DeepEqual(got.Requests, tc.requested) {
				t.Errorf("got %+v", got)
			}
			if tc.paths == nil {
				if len(got.DeployPaths) != 50 {
					t.Errorf("%d deploy paths", len(got.DeployPaths))
				}
			} else if !reflect.DeepEqual(got.DeployPaths, tc.paths) {
				t.Errorf("deploy paths %+v, want %+v", got.DeployPaths, tc.paths)
			}
		})
	}
	down := errors.New("connection refused")
	if _, err := preview.Status(head, []preview.Outcome{outcome("a", down)}, caps); !errors.Is(err, down) {
		t.Errorf("an error about the sandbox: got %v", err)
	}
}

func TestFailKeepsTheErrorsOfTheDeployPaths(t *testing.T) {
	status, err := preview.Status(v1alpha1.RenderStatus{HeadTreeSHA: "e2f0"},
		[]preview.Outcome{outcome("a", &render.UnrenderableError{Message: "no such file"}), outcome("b", nil, "x")}, caps)
	if err != nil {
		t.Fatal(err)
	}
	want := v1alpha1.RenderStatus{HeadTreeSHA: "e2f0", Phase: v1alpha1.RenderPhaseFailed, Reason: "UnconsumedPath", DeployPaths: []v1alpha1.RenderedDeployPath{
		{Name: "a", Tool: "Helm", Namespace: "shop", Rendered: new(false), Reason: "no such file"},
		{Name: "b", Tool: "Helm", Namespace: "shop"},
	}}
	if got := preview.Fail(status, "UnconsumedPath"); !reflect.DeepEqual(got, want) {
		t.Errorf("got %+v, want %+v", got, want)
	}
}

func TestCapabilitiesAreWhatTheClusterServes(t *testing.T) {
	got := cluster.Capabilities()
	want := []string{"apps/v1/Deployment", "apps/v1/Scale", "batch/v1/Job", "metrics.k8s.io/v1beta1", "v1/ConfigMap", "v1/Namespace"}
	if got.KubeVersion != "v1.31.4" || !slices.Equal(got.APIVersions, want) {
		t.Errorf("got %+v", got)
	}
}
