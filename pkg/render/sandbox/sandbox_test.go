package sandbox_test

import (
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/render"
	"github.com/kaddieorg/kaddie/pkg/render/preview"
	"github.com/kaddieorg/kaddie/pkg/render/sandbox"
)

// misbehaviorFile, in the working directory, makes the process that Serve
// starts for a render do what the file says instead. It gets no environment
// to pass this in.
const misbehaviorFile = "misbehavior"

func TestMain(m *testing.M) {
	if len(os.Args) == 2 {
		if how, err := os.ReadFile(misbehaviorFile); err == nil {
			misbehave(string(how))
			os.Exit(0)
		}
	}
	sandbox.RunIfChild()
	os.Exit(m.Run())
}

func misbehave(how string) {
	switch how {
	case "panic":
		fmt.Fprintln(os.Stderr, "some warning")
		panic("nil map in a chart")
	case "exit":
		fmt.Fprintln(os.Stderr, "FATA the chart is odd\n ")
		os.Exit(3)
	case "flood":
		_, _ = io.CopyN(os.Stdout, endless{}, 4<<20)
	case "environment":
		fmt.Printf("{\"unrenderable\": %q}", "names: "+strings.Join(environmentNames(), " "))
	default:
		misbehaveOnLinux(how)
	}
}

type endless struct{}

func (endless) Read(p []byte) (int, error) { return copy(p, strings.Repeat("x", len(p))), nil }

func environmentNames() []string {
	var out []string
	for _, e := range os.Environ() {
		name, _, _ := strings.Cut(e, "=")
		out = append(out, name)
	}
	return out
}

func limits() sandbox.Limits {
	return sandbox.Limits{Timeout: time.Minute, MemoryBytes: 512 << 20, OutputBytes: 10 << 20, Objects: 5000}
}

func socketPath(t *testing.T) string {
	t.Helper()
	// t.TempDir can be too long for a socket.
	dir, err := os.MkdirTemp("", "sb")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(dir) })
	return filepath.Join(dir, "sock")
}

// start serves renders until the test ends.
func start(t *testing.T) *sandbox.Client {
	t.Helper()
	socket := socketPath(t)
	// What a container that was killed leaves behind.
	if err := os.WriteFile(socket, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- sandbox.Serve(ctx, socket) }()
	t.Cleanup(func() {
		cancel()
		if err := <-done; err != nil {
			t.Errorf("Serve: %v", err)
		}
	})
	for range 100 {
		if conn, err := net.Dial("unix", socket); err == nil {
			_ = conn.Close()
			return sandbox.NewClient(socket)
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("the sandbox doesn't listen")
	return nil
}

func write(t *testing.T, dir string, files map[string]string) string {
	t.Helper()
	for name, content := range files {
		p := filepath.Join(dir, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o750); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func fixtures(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.CopyFS(dir, os.DirFS("../testdata")); err != nil {
		t.Fatal(err)
	}
	return dir
}

const chartYAML = "apiVersion: v2\nname: web\nversion: 0.1.0\n"

func chart(t *testing.T, template string) string {
	return write(t, t.TempDir(), map[string]string{"Chart.yaml": chartYAML, "templates/a.yaml": template})
}

func resource(name, kind string, namespaced bool) metav1.APIResource {
	return metav1.APIResource{Name: name, Kind: kind, Namespaced: namespaced}
}

var cluster = preview.NewCluster("v1.31.4", nil, []*metav1.APIResourceList{
	{GroupVersion: "v1", APIResources: []metav1.APIResource{
		resource("configmaps", "ConfigMap", true), resource("services", "Service", true), resource("secrets", "Secret", true),
	}},
	{GroupVersion: "apps/v1", APIResources: []metav1.APIResource{resource("deployments", "Deployment", true)}},
	{GroupVersion: "batch/v1", APIResources: []metav1.APIResource{resource("jobs", "Job", true)}},
})

func request(tree string, d v1alpha1.DeployPath) sandbox.Request {
	return sandbox.Request{Tree: tree, DeployPath: d, Capabilities: cluster.Capabilities(), Limits: limits()}
}

func expectLimit(t *testing.T, err error, want render.Limit) {
	t.Helper()
	var limit *render.LimitError
	if !errors.As(err, &limit) || limit.Limit != want {
		t.Errorf("got %v, want the %s limit", err, want)
	}
}

func expectUnrenderable(t *testing.T, err error, message string) {
	t.Helper()
	var unrenderable *render.UnrenderableError
	if !errors.As(err, &unrenderable) || !strings.Contains(unrenderable.Message, message) {
		t.Errorf("got %v, want an UnrenderableError with %q", err, message)
	}
}

func TestGT35_RendersOfEveryToolBecomeRequests(t *testing.T) {
	client := start(t)
	before, after := fixtures(t), fixtures(t)
	write(t, after, map[string]string{
		"plain/web.yaml":                    "{apiVersion: v1, kind: Service, metadata: {name: web}, spec: {type: LoadBalancer}}",
		"plain/new.yaml":                    "{apiVersion: v1, kind: ConfigMap, metadata: {name: new}, data: {a: <b>}}",
		"helm/values-prod.yaml":             "replicas: 7\n",
		"kustomize/prod/kustomization.yaml": "resources: [../base]\nnamePrefix: prod-\nreplicas: [{name: web, count: 9}]\n",
	})
	if err := os.Remove(filepath.Join(after, "plain", "secret.json")); err != nil {
		t.Fatal(err)
	}
	paths := []v1alpha1.DeployPath{
		{Name: "plain", Path: "plain/", Tool: "Plain", Namespace: "shop"},
		{Name: "helm", Path: "helm", Tool: "Helm", Namespace: "shop", ExtraArgs: []string{"--name-template=web", "--values=values-prod.yaml"}},
		{Name: "kustomize", Path: "kustomize/prod", Tool: "Kustomize", Namespace: "shop"},
	}
	caps := preview.Limits{Requests: 200, Bytes: 512 << 10}
	var outcomes []preview.Outcome
	for _, d := range paths {
		var renders [2][]unstructured.Unstructured
		for i, tree := range []string{before, after} {
			rendered, err := client.Render(t.Context(), request(tree, d))
			if err != nil {
				t.Fatalf("%s: %v", d.Name, err)
			}
			renders[i] = rendered.Objects
		}
		requests, err := preview.Diff(d, renders[0], renders[1], cluster, caps)
		outcomes = append(outcomes, preview.Outcome{DeployPath: d, Requests: requests, Err: err})
	}
	status, err := preview.Status(v1alpha1.RenderStatus{}, outcomes, caps)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, d := range status.DeployPaths {
		for _, i := range d.RequestIndexes {
			r := status.Requests[i]
			got = append(got, strings.TrimSpace(fmt.Sprintf("%d %s %s %s %s %s/%s %s", i, d.Name, r.Verb, r.APIVersion, r.Resource, r.Namespace, r.Name, r.Body)))
		}
	}
	want := []string{
		`0 plain create v1 configmaps shop/new {"apiVersion":"v1","data":{"a":"<b>"},"kind":"ConfigMap","metadata":{"name":"new"}}`,
		`1 plain patch v1 services shop/web {"spec":{"type":"LoadBalancer"}}`,
		`2 plain delete v1 secrets shop/json`,
		`3 plain delete apps/v1 deployments other/web`,
		`4 helm patch apps/v1 deployments shop/web {"spec":{"replicas":7}}`,
		`5 kustomize patch apps/v1 deployments shop/prod-web {"spec":{"replicas":9}}`,
		`6 kustomize delete v1 configmaps shop/prod-settings`,
	}
	if status.Phase != v1alpha1.RenderPhaseRendered || !slices.Equal(got, want) {
		t.Errorf("phase %s, reason %q\ngot:\n%s\nwant:\n%s", status.Phase, status.Reason, strings.Join(got, "\n"), strings.Join(want, "\n"))
	}
}

func TestGT11_ARenderNamesTheFilesItRead(t *testing.T) {
	client := start(t)
	const configMap = "{apiVersion: v1, kind: ConfigMap, metadata: {name: %s}}"
	files := map[string]string{
		"base/kustomization.yaml": "resources: [a.yaml]", "base/a.yaml": fmt.Sprintf(configMap, "a"), "base/unread.yaml": fmt.Sprintf(configMap, "a"),
		"prod/kustomization.yaml":   "resources: [../base]",
		"leaves/kustomization.yaml": "resources: [../../other/base/a.yaml]",
		"chart/Chart.yaml":          chartYAML, "values/prod.yaml": "a: 1", "values/unread.yaml": "a: 1",
	}
	trees := t.TempDir()
	tree := write(t, filepath.Join(trees, "head"), files)
	write(t, filepath.Join(trees, "other"), files)
	asked := []string{"base/unread.yaml", "base/a.yaml", "values/unread.yaml", "values/prod.yaml", "base/gone.yaml"}
	for name, tc := range map[string]struct {
		d    v1alpha1.DeployPath
		want []string
	}{
		"a base":                     {v1alpha1.DeployPath{Path: "prod", Tool: "Kustomize"}, []string{"base/a.yaml"}},
		"a values file":              {v1alpha1.DeployPath{Path: "chart", Tool: "Helm", ExtraArgs: []string{"--values=../values/prod.yaml"}}, []string{"values/prod.yaml"}},
		"a deploy path that is gone": {v1alpha1.DeployPath{Path: "gone", Tool: "Kustomize"}, nil},
	} {
		t.Run(name, func(t *testing.T) {
			req := request(tree, tc.d)
			req.Files = asked
			got, err := client.Render(t.Context(), req)
			if err != nil || !slices.Equal(got.Read, tc.want) {
				t.Errorf("read %q, %v, want %q", got.Read, err, tc.want)
			}
		})
	}
	t.Run("a file of the tree beside it", func(t *testing.T) {
		req := request(tree, v1alpha1.DeployPath{Path: "leaves", Tool: "Kustomize", ExtraArgs: []string{"--load-restrictor=LoadRestrictionsNone"}})
		req.Files = []string{"base/a.yaml"}
		got, err := client.Render(t.Context(), req)
		if err != nil || len(got.Objects) != 1 || len(got.Read) != 0 {
			t.Errorf("got %+v, %v, want the object and no file of this tree", got, err)
		}
	})
}

func TestAMissingDeployPathDeclaresNothing(t *testing.T) {
	got, err := start(t).Render(t.Context(), request(t.TempDir(), v1alpha1.DeployPath{Path: "apps/gone", Tool: "Helm"}))
	if err != nil || len(got.Objects) != 0 {
		t.Errorf("got %v, %v", got, err)
	}
}

func TestAMissingTreeIsNotTheDeployPathsFault(t *testing.T) {
	_, err := start(t).Render(t.Context(), request(filepath.Join(t.TempDir(), "gone"), v1alpha1.DeployPath{Path: "a", Tool: "Plain"}))
	var unrenderable *render.UnrenderableError
	if err == nil || errors.As(err, &unrenderable) {
		t.Errorf("got %v", err)
	}
}

func TestADeployPathCannotLeaveTheTree(t *testing.T) {
	client := start(t)
	outside := write(t, t.TempDir(), map[string]string{
		"a.yaml":      "{apiVersion: v1, kind: Secret, metadata: {name: outside}}",
		"tree/b.yaml": "{apiVersion: v1, kind: Secret, metadata: {name: inside}}",
	})
	tree := filepath.Join(outside, "tree")
	got, err := client.Render(t.Context(), request(tree, v1alpha1.DeployPath{Path: "..", Tool: "Plain"}))
	if err != nil || len(got.Objects) != 1 || got.Objects[0].GetName() != "inside" {
		t.Errorf("got %v, %v", got, err)
	}
	if err := os.Symlink(outside, filepath.Join(tree, "link")); err != nil {
		t.Skip("symlinks need a privilege here:", err)
	}
	_, err = client.Render(t.Context(), request(tree, v1alpha1.DeployPath{Path: "link", Tool: "Plain"}))
	expectUnrenderable(t, err, "link")
}

func TestGT37_AToolErrorIsUnrenderable(t *testing.T) {
	_, err := start(t).Render(t.Context(), request(fixtures(t), v1alpha1.DeployPath{Path: "helm", Tool: "Helm", ExtraArgs: []string{"--values=nope.yaml"}}))
	expectUnrenderable(t, err, "nope.yaml")
}

const loop = "{{ range until 100000 }}{{ range until 100000 }}{{ end }}{{ end }}"

func TestGT36_ARenderOverALimitIsCutOff(t *testing.T) {
	client := start(t)
	many := strings.Repeat("---\n{apiVersion: v1, kind: ConfigMap, metadata: {name: a}}\n", 20)
	long := "{apiVersion: v1, kind: ConfigMap, metadata: {name: a}, data: {a: " + strings.Repeat("x", 20000) + "}}\n"
	plain := func(content string) string { return write(t, t.TempDir(), map[string]string{"a.yaml": content}) }
	kustomize := func(content string) string {
		return write(t, t.TempDir(), map[string]string{"kustomization.yaml": "resources: [a.yaml]", "a.yaml": content})
	}
	for name, tc := range map[string]struct {
		tree string
		tool v1alpha1.RenderTool
		set  func(*sandbox.Limits)
		want render.Limit
	}{
		"an endless template": {chart(t, loop), "Helm", func(l *sandbox.Limits) { l.Timeout = 2 * time.Second }, render.LimitTimeout},
		"a long Helm output": {
			chart(t, `{apiVersion: v1, kind: ConfigMap, metadata: {name: a}, data: {a: {{ repeat 20000 "x" }}}}`),
			"Helm", func(l *sandbox.Limits) { l.OutputBytes = 10000 }, render.LimitOutputBytes,
		},
		"a long Kustomize output": {kustomize(long), "Kustomize", func(l *sandbox.Limits) { l.OutputBytes = 10000 }, render.LimitOutputBytes},
		"long plain files":        {plain(long), "Plain", func(l *sandbox.Limits) { l.OutputBytes = 10000 }, render.LimitOutputBytes},
		// Aliases make the objects larger than the file.
		"long objects from a short file": {
			plain("apiVersion: v1\nkind: ConfigMap\nmetadata: {name: a}\ndata: {a: &a " + strings.Repeat("x", 5000) + ", b: *a, c: *a, d: *a, e: *a}\n"),
			"Plain", func(l *sandbox.Limits) { l.OutputBytes = 10000 }, render.LimitOutputBytes,
		},
		"many Helm objects": {
			chart(t, "{{ range until 20 }}\n---\n{apiVersion: v1, kind: ConfigMap, metadata: {name: a{{ . }}}}\n{{ end }}"),
			"Helm", func(l *sandbox.Limits) { l.Objects = 19 }, render.LimitObjects,
		},
		"many plain objects": {plain(many), "Plain", func(l *sandbox.Limits) { l.Objects = 19 }, render.LimitObjects},
	} {
		t.Run(name, func(t *testing.T) {
			req := request(tc.tree, v1alpha1.DeployPath{Path: ".", Tool: tc.tool})
			tc.set(&req.Limits)
			started := time.Now()
			_, err := client.Render(t.Context(), req)
			expectLimit(t, err, tc.want)
			if took := time.Since(started); took > 15*time.Second {
				t.Errorf("it took %s", took)
			}
			if tc.want == render.LimitTimeout {
				return
			}
			req.Limits = limits()
			if _, err := client.Render(t.Context(), req); err != nil {
				t.Errorf("within the limits: %v", err)
			}
		})
	}
}

func TestAClientThatGivesUpStopsTheRender(t *testing.T) {
	client := start(t)
	ctx, cancel := context.WithTimeout(t.Context(), 500*time.Millisecond)
	defer cancel()
	if _, err := client.Render(ctx, request(chart(t, loop), v1alpha1.DeployPath{Path: ".", Tool: "Helm"})); !errors.Is(err, context.DeadlineExceeded) {
		t.Errorf("got %v", err)
	}
	// Renders take turns, so this one waits until the first has ended.
	next, cancel := context.WithTimeout(t.Context(), 15*time.Second)
	defer cancel()
	if _, err := client.Render(next, request(t.TempDir(), v1alpha1.DeployPath{Path: ".", Tool: "Plain"})); err != nil {
		t.Errorf("the next render: %v", err)
	}
}

func TestAChildThatMisbehaves(t *testing.T) {
	client := start(t)
	misbehaving := func(t *testing.T, how string) error {
		t.Chdir(write(t, t.TempDir(), map[string]string{misbehaviorFile: how}))
		req := request(t.TempDir(), v1alpha1.DeployPath{Path: ".", Tool: "Plain"})
		req.Limits.OutputBytes = 1 << 20
		_, err := client.Render(t.Context(), req)
		return err
	}
	t.Run("a panic", func(t *testing.T) { expectUnrenderable(t, misbehaving(t, "panic"), "panic: nil map in a chart") })
	t.Run("an exit", func(t *testing.T) { expectUnrenderable(t, misbehaving(t, "exit"), "FATA the chart is odd") })
	t.Run("a flood", func(t *testing.T) { expectLimit(t, misbehaving(t, "flood"), render.LimitOutputBytes) })
}

func TestTheRenderGetsNoEnvironment(t *testing.T) {
	client := start(t)
	t.Setenv("KUBERNETES_SERVICE_HOST", "192.0.2.1")
	t.Chdir(write(t, t.TempDir(), map[string]string{misbehaviorFile: "environment"}))
	_, err := client.Render(t.Context(), request(t.TempDir(), v1alpha1.DeployPath{Path: ".", Tool: "Plain"}))
	var unrenderable *render.UnrenderableError
	if !errors.As(err, &unrenderable) {
		t.Fatal(err)
	}
	// Windows programs don't start without SYSTEMROOT, so Go adds it.
	if got := strings.TrimSpace(strings.TrimPrefix(unrenderable.Message, "names:")); got != "" && got != "SYSTEMROOT" {
		t.Errorf("the render sees %s", got)
	}
}

// answering is a sandbox that a render has taken over.
func answering(t *testing.T, answer func(http.ResponseWriter)) *sandbox.Client {
	t.Helper()
	socket := socketPath(t)
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	srv := &http.Server{Handler: http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { answer(w) })}
	go func() { _ = srv.Serve(listener) }()
	t.Cleanup(func() { _ = srv.Close() })
	return sandbox.NewClient(socket)
}

func TestTheClientDoesNotTrustTheAnswer(t *testing.T) {
	req := request("/tree", v1alpha1.DeployPath{Path: ".", Tool: "Plain"})
	req.Limits.OutputBytes, req.Limits.Objects, req.Files = 10000, 2, []string{"a.yaml"}
	ask := func(t *testing.T, answer string) error {
		_, err := answering(t, func(w http.ResponseWriter) { _, _ = io.WriteString(w, answer) }).Render(t.Context(), req)
		return err
	}
	const object = `{"apiVersion":"v1","kind":"Pod"}`
	if err := ask(t, `{"objects":[`+object+`,`+object+`]}`); err != nil {
		t.Fatalf("a good answer: %v", err)
	}
	expectLimit(t, ask(t, `{"objects":[`+object+`,`+object+`,`+object+`]}`), render.LimitObjects)
	expectLimit(t, ask(t, `{"objects":[`+object+strings.Repeat(" ", 20000)+`]}`), render.LimitOutputBytes)
	expectLimit(t, ask(t, `{"limit":"memory"}`), render.LimitMemory)

	var unrenderable *render.UnrenderableError
	if err := ask(t, `{"unrenderable":"a\n`+strings.Repeat("x", 9000)+`"}`); !errors.As(err, &unrenderable) || len(unrenderable.Message) > 1024 || strings.Contains(unrenderable.Message, "\n") {
		t.Errorf("a long message: %v", err)
	}
	for _, answer := range []string{"", "{}", "null", `{"objects":[{}]}`, `{"objects":[null]}`, `{"objects":[],"read":[1]}`, `{"objects":[],"read":[-1]}`, `{"objects":["a"]}`, `{"limit":"none"}`, `{"error":"no"}`, `[`} {
		err := ask(t, answer)
		var limit *render.LimitError
		if err == nil || errors.As(err, &unrenderable) || errors.As(err, &limit) {
			t.Errorf("%s: got %v, want an error about the sandbox", answer, err)
		}
	}
}

func TestASandboxThatGoesAwayDuringARender(t *testing.T) {
	req := request("/tree", v1alpha1.DeployPath{Path: ".", Tool: "Plain"})
	_, err := answering(t, func(http.ResponseWriter) { panic(http.ErrAbortHandler) }).Render(t.Context(), req)
	if !errors.Is(err, sandbox.ErrInterrupted) {
		t.Errorf("got %v", err)
	}
	_, err = answering(t, func(w http.ResponseWriter) {
		w.Header().Set("Content-Length", "100")
		_, _ = io.WriteString(w, `{"objects":[`)
	}).Render(t.Context(), req)
	if !errors.Is(err, sandbox.ErrInterrupted) {
		t.Errorf("half an answer: got %v", err)
	}
	_, err = sandbox.NewClient(socketPath(t)).Render(t.Context(), req)
	if err == nil || errors.Is(err, sandbox.ErrInterrupted) {
		t.Errorf("a sandbox that hasn't started: got %v", err)
	}
}
