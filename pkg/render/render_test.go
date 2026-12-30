package render_test

import (
	"errors"
	"io"
	"io/fs"
	"maps"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"slices"
	"strings"
	"sync/atomic"
	"testing"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/render"
)

// postRendererMarker makes the test binary act as a Helm post-renderer that
// creates the file it names.
const postRendererMarker = "RENDER_TEST_MARKER"

func TestMain(m *testing.M) {
	if marker := os.Getenv(postRendererMarker); marker != "" {
		_, err := io.Copy(os.Stdout, os.Stdin)
		if err := errors.Join(err, os.WriteFile(marker, nil, 0o600)); err != nil {
			panic(err)
		}
		return
	}
	os.Exit(m.Run())
}

var cluster = render.Capabilities{KubeVersion: "v1.31.4-eks-1", APIVersions: []string{"v1", "apps/v1", "policy/v1"}}

var unlimited = render.Limits{OutputBytes: 10 << 20, Objects: 5000}

func deployPath(tool v1alpha1.RenderTool, extraArgs ...string) v1alpha1.DeployPath {
	return v1alpha1.DeployPath{Name: "web", Path: "apps/web", Tool: tool, Namespace: "shop", ExtraArgs: extraArgs}
}

func mustRender(t *testing.T, dir string, d v1alpha1.DeployPath) []unstructured.Unstructured {
	t.Helper()
	got, err := render.Render(dir, d, cluster, unlimited)
	if err != nil {
		t.Fatal(err)
	}
	return got.Objects
}

// ids returns "kind namespace/name" for each object.
func ids(objects []unstructured.Unstructured) []string {
	var out []string
	for _, o := range objects {
		out = append(out, o.GetKind()+" "+o.GetNamespace()+"/"+o.GetName())
	}
	return out
}

func expectIDs(t *testing.T, got []unstructured.Unstructured, want ...string) {
	t.Helper()
	if !slices.Equal(ids(got), want) {
		t.Errorf("got %q, want %q", ids(got), want)
	}
}

func field(t *testing.T, objects []unstructured.Unstructured, name string, path ...string) any {
	t.Helper()
	for _, o := range objects {
		if o.GetName() == name {
			v, _, err := unstructured.NestedFieldNoCopy(o.Object, path...)
			if err != nil {
				t.Fatal(err)
			}
			return v
		}
	}
	t.Fatalf("no object named %q in %q", name, ids(objects))
	return nil
}

func write(t *testing.T, files map[string]string) string {
	t.Helper()
	dir := t.TempDir()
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

func expectUnrenderable(t *testing.T, dir string, d v1alpha1.DeployPath, message string) {
	t.Helper()
	got, err := render.Render(dir, d, cluster, unlimited)
	var unrenderable *render.UnrenderableError
	if !errors.As(err, &unrenderable) {
		t.Fatalf("got %q and error %v, want an UnrenderableError", ids(got.Objects), err)
	}
	if !strings.Contains(unrenderable.Message, message) {
		t.Errorf("message %q doesn't contain %q", unrenderable.Message, message)
	}
	if len(unrenderable.Message) > 1024 || strings.ContainsAny(unrenderable.Message, "\n\x1b") {
		t.Errorf("message of %d bytes: %q", len(unrenderable.Message), unrenderable.Message)
	}
}

func TestPlainReadsEveryManifestBelowThePath(t *testing.T) {
	got := mustRender(t, "testdata/plain", deployPath("Plain"))
	expectIDs(t, got, "ConfigMap /one", "ConfigMap /two", "Secret /json", "Service /web", "Deployment other/web")
	if replicas := got[4].Object["spec"].(map[string]any)["replicas"]; replicas != int64(3) {
		t.Errorf("replicas: %v (%T)", replicas, replicas)
	}
}

func TestHelmRendersAsHelmTemplateDoes(t *testing.T) {
	got := mustRender(t, "testdata/helm", deployPath("Helm"))
	expectIDs(t, got, "ConfigMap /facts", "Deployment shop/release-name", "Job /migrate")
	if v := field(t, got, "release-name", "spec", "replicas"); v != int64(1) {
		t.Errorf("replicas: %v", v)
	}

	got = mustRender(t, "testdata/helm", deployPath("Helm",
		"--name-template=web", "--values", "values-prod.yaml", "--set", "image=web:2", "--no-hooks", "--atomic"))
	expectIDs(t, got, "ConfigMap /facts", "Deployment shop/web")
	if v := field(t, got, "web", "spec", "replicas"); v != int64(3) {
		t.Errorf("replicas: %v", v)
	}
	containers := field(t, got, "web", "spec", "template", "spec", "containers").([]any)
	if v := containers[0].(map[string]any)["image"]; v != "web:2" {
		t.Errorf("image: %v", v)
	}
}

func TestHelmWithoutANamespaceUsesDefault(t *testing.T) {
	d := deployPath("Helm", "--no-hooks")
	d.Namespace = ""
	expectIDs(t, mustRender(t, "testdata/helm", d), "ConfigMap /facts", "Deployment default/release-name")
}

func TestHelmCapabilitiesAreTheClusters(t *testing.T) {
	expect := func(got []unstructured.Unstructured, want map[string]string) {
		t.Helper()
		for key, value := range want {
			if v := field(t, got, "facts", "data", key); v != value {
				t.Errorf("%s: %v, want %s", key, v, value)
			}
		}
	}
	expect(mustRender(t, "testdata/helm", deployPath("Helm")), map[string]string{
		"kube": "v1.31.4-eks-1", "policy": "true", "policyBeta": "false", "gateway": "false",
	})
	expect(mustRender(t, "testdata/helm", deployPath("Helm", "--kube-version=1.30.0", "--api-versions=gateway.networking.k8s.io/v1")), map[string]string{
		"kube": "v1.30.0", "policy": "true", "policyBeta": "false", "gateway": "true",
	})

	_, err := render.Render("testdata/helm", deployPath("Helm"), render.Capabilities{}, unlimited)
	var unrenderable *render.UnrenderableError
	if err == nil || errors.As(err, &unrenderable) {
		t.Errorf("without a Kubernetes version: %v", err)
	}
}

func TestKustomizeRendersAnOverlay(t *testing.T) {
	got := mustRender(t, "testdata/kustomize/prod", deployPath("Kustomize"))
	expectIDs(t, got, "ConfigMap /prod-settings", "Deployment /prod-web")
	if v := field(t, got, "prod-web", "spec", "replicas"); v != int64(3) {
		t.Errorf("replicas: %v", v)
	}
	got = mustRender(t, "testdata/kustomize/prod", deployPath("Kustomize", "--enable-managedby-label"))
	if v := field(t, got, "prod-web", "metadata", "labels", "app.kubernetes.io/managed-by"); v == nil {
		t.Error("a deprecated flag had no effect")
	}
}

func TestGT12_ExtraArgsReachTheToolLiterally(t *testing.T) {
	const arg = "$(touch pwned) `touch pwned`; touch pwned | tee pwned > pwned && \"q\" 'q' \\ * $HOME %PATH%\ntouch pwned"
	chart := t.TempDir()
	if err := os.CopyFS(chart, os.DirFS("testdata/helm")); err != nil {
		t.Fatal(err)
	}
	got := mustRender(t, chart, deployPath("Helm", "--set-literal", "arg="+arg))
	if v := field(t, got, "facts", "data", "arg"); v != arg {
		t.Errorf("helm got %q, want %q", v, arg)
	}
	overlay := write(t, map[string]string{"kustomization.yaml": "namePrefix: a-\n"})
	expectUnrenderable(t, overlay, deployPath("Kustomize", "--load-restrictor", arg), strings.ReplaceAll(arg, "\n", " "))

	for _, dir := range []string{chart, overlay, "."} {
		if _, err := os.Stat(filepath.Join(dir, "pwned")); !errors.Is(err, fs.ErrNotExist) {
			t.Errorf("%s: the argument was executed", dir)
		}
	}
}

func TestUnrenderable(t *testing.T) {
	chart := func(template string) map[string]string {
		return map[string]string{"Chart.yaml": "apiVersion: v2\nname: web\nversion: 0.1.0\n", "templates/a.yaml": template}
	}
	kustomization := func(content string) map[string]string {
		return map[string]string{"kustomization.yaml": content}
	}
	for name, tc := range map[string]struct {
		files   map[string]string
		d       v1alpha1.DeployPath
		message string
	}{
		"a missing values file":       {chart(""), deployPath("Helm", "--values=nope.yaml"), "nope.yaml"},
		"an unknown Helm flag":        {chart(""), deployPath("Helm", "--nope"), "unknown flag: --nope"},
		"a broken template":           {chart("a: {{ .Values.a.b.c }}"), deployPath("Helm"), "nil pointer evaluating"},
		"a failing template":          {chart(`{{ fail (repeat 5000 "x\n") }}`), deployPath("Helm"), "[...]"},
		"a chart with no Chart.yaml":  {map[string]string{"a.yaml": ""}, deployPath("Helm"), "Chart.yaml"},
		"output that is no object":    {chart("a: 1"), deployPath("Helm"), "document 1 of the output: not a Kubernetes object"},
		"Helm output to files":        {chart(""), deployPath("Helm", "--output-dir=out"), "--output-dir"},
		"Helm's help":                 {chart(""), deployPath("Helm", "--help"), "--help"},
		"Kustomize's help":            {kustomization("namePrefix: a-"), deployPath("Kustomize", "-h"), "--help"},
		"a missing resource":          {kustomization("resources: [nope.yaml]"), deployPath("Kustomize"), "nope.yaml"},
		"an unknown Kustomize flag":   {kustomization("namePrefix: a-"), deployPath("Kustomize", "--nope"), "unknown flag: --nope"},
		"no kustomization":            {map[string]string{"a.yaml": ""}, deployPath("Kustomize"), "kustomization.yaml"},
		"Kustomize output to files":   {kustomization("namePrefix: a-"), deployPath("Kustomize", "-o", "out"), "--output"},
		"a plain file with no kind":   {map[string]string{"b/a.yaml": "a: 1"}, deployPath("Plain"), "document 1 of b/a.yaml: not a Kubernetes object"},
		"a plain file with bad YAML":  {map[string]string{"a.yaml": "a: ["}, deployPath("Plain"), "a.yaml"},
		"extraArgs on a Plain path":   {map[string]string{}, deployPath("Plain", "--nope"), "extraArgs"},
		"a tool that doesn't exist":   {map[string]string{}, deployPath("Jsonnet"), "Jsonnet"},
		"a list item with no version": {map[string]string{"a.yaml": "{apiVersion: v1, kind: List, items: [{kind: Pod}]}"}, deployPath("Plain"), "a.yaml"},
	} {
		t.Run(name, func(t *testing.T) {
			dir := write(t, tc.files)
			expectUnrenderable(t, dir, tc.d, tc.message)
			if _, err := os.Stat(filepath.Join(dir, "out")); !errors.Is(err, fs.ErrNotExist) {
				t.Errorf("the render wrote files: %v", err)
			}
		})
	}
}

func TestADeployPathThatIsNoDirectory(t *testing.T) {
	dir := write(t, map[string]string{"a.yaml": ""})
	if _, err := render.Render(filepath.Join(dir, "nope"), deployPath("Plain"), cluster, unlimited); !errors.Is(err, fs.ErrNotExist) {
		t.Errorf("a missing directory: %v", err)
	}
	expectUnrenderable(t, filepath.Join(dir, "a.yaml"), deployPath("Plain"), "not a directory")
}

func TestPlainDoesNotFollowASymlinkOutOfThePath(t *testing.T) {
	outside := write(t, map[string]string{"a.yaml": "{apiVersion: v1, kind: Secret, metadata: {name: outside}}"})
	dir := t.TempDir()
	if err := os.Symlink(filepath.Join(outside, "a.yaml"), filepath.Join(dir, "a.yaml")); err != nil {
		t.Skip("symlinks need a privilege here:", err)
	}
	expectUnrenderable(t, dir, deployPath("Plain"), "a.yaml")
}

// expectFiles checks which files below root the render of dir reports.
func expectFiles(t *testing.T, root, dir string, d v1alpha1.DeployPath, want ...string) {
	t.Helper()
	got, err := render.Render(filepath.Join(root, dir), d, cluster, unlimited)
	if err != nil {
		t.Fatal(err)
	}
	root, err = filepath.EvalSymlinks(root)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, file := range got.Files {
		name, err := filepath.Rel(root, file)
		if err != nil {
			t.Fatal(err)
		}
		names = append(names, filepath.ToSlash(name))
	}
	slices.Sort(names)
	slices.Sort(want)
	if !slices.Equal(names, want) {
		t.Errorf("files %q, want %q", names, want)
	}
}

func TestGT11_KustomizeReportsTheFilesItReads(t *testing.T) {
	const configMap = "{apiVersion: v1, kind: ConfigMap, metadata: {name: a}}"
	for name, tc := range map[string]struct {
		overlay   string
		files     map[string]string
		extraArgs []string
	}{
		"a base": {"resources: [../base]", map[string]string{"base/kustomization.yaml": "resources: [a.yaml]", "base/a.yaml": configMap}, nil},
		"a component": {"components: [../part]", map[string]string{
			"part/kustomization.yaml": "{apiVersion: kustomize.config.k8s.io/v1alpha1, kind: Component, resources: [a.yaml]}", "part/a.yaml": configMap,
		}, nil},
		"a patch of a base": {"resources: [../base]", map[string]string{
			"base/kustomization.yaml": "{resources: [a.yaml], patches: [{path: patch.yaml}]}", "base/a.yaml": configMap,
			"base/patch.yaml": "{apiVersion: v1, kind: ConfigMap, metadata: {name: a}, data: {a: b}}",
		}, nil},
		"a generator's files": {"resources: [../base]", map[string]string{
			"base/kustomization.yaml": "configMapGenerator: [{name: a, files: [a.txt], envs: [a.env]}]", "base/a.txt": "a", "base/a.env": "A=b",
		}, nil},
		"a transformer configuration": {"resources: [../base]", map[string]string{
			"base/kustomization.yaml": "{resources: [a.yaml], namePrefix: a-, configurations: [names.yaml]}", "base/a.yaml": configMap,
			"base/names.yaml": "namePrefix: [{path: metadata/name}]",
		}, nil},
		"a replacement and a schema": {"resources: [../base]", map[string]string{
			"base/kustomization.yaml": "{resources: [a.yaml], replacements: [{path: replacement.yaml}], openapi: {path: schema.json}}", "base/a.yaml": configMap,
			"base/replacement.yaml": "{source: {kind: ConfigMap, fieldPath: metadata.name}, targets: [{select: {kind: ConfigMap}, fieldPaths: [data.a], options: {create: true}}]}",
			"base/schema.json":      `{"definitions": {}}`,
		}, nil},
		"a file beside the path": {"resources: [../a.yaml]", map[string]string{"a.yaml": configMap}, []string{"--load-restrictor=LoadRestrictionsNone"}},
	} {
		t.Run(name, func(t *testing.T) {
			want := append(slices.Collect(maps.Keys(tc.files)), "prod/kustomization.yaml")
			tc.files["prod/kustomization.yaml"] = tc.overlay
			tc.files["base/unread.yaml"], tc.files["prod/unread.yaml"], tc.files["unread.yaml"] = configMap, configMap, configMap
			expectFiles(t, write(t, tc.files), "prod", deployPath("Kustomize", tc.extraArgs...), want...)
		})
	}
}

func TestGT11_HelmReportsTheFilesItsFlagsName(t *testing.T) {
	root := write(t, map[string]string{
		"chart/Chart.yaml": "apiVersion: v2\nname: web\nversion: 0.1.0\n", "chart/own.yaml": "a: 1",
		"a.yaml": "a: 1", "b.yaml": "a: 2", "c,d.txt": "c", "e.txt": "e", "unread.yaml": "a: 3",
	})
	for name, tc := range map[string]struct{ extraArgs, want []string }{
		"no flags":    {nil, nil},
		"--values":    {[]string{"--values=../a.yaml,../b.yaml", "--values", "own.yaml"}, []string{"a.yaml", "b.yaml", "chart/own.yaml"}},
		"-f":          {[]string{"-f", "../a.yaml", "-f../b.yaml"}, []string{"a.yaml", "b.yaml"}},
		"--set-file":  {[]string{`--set-file=c=../c\,d.txt,e=../e.txt`}, []string{"c,d.txt", "e.txt"}},
		"other flags": {[]string{"--set", "a=../unread.yaml", "--name-template=web"}, nil},
	} {
		t.Run(name, func(t *testing.T) { expectFiles(t, root, "chart", deployPath("Helm", tc.extraArgs...), tc.want...) })
	}
}

func TestGT11_AFileReadThroughASymlinkIsReportedAsItsTarget(t *testing.T) {
	root := write(t, map[string]string{
		"prod/kustomization.yaml": "configMapGenerator: [{name: a, files: [link.txt]}]", "prod/target.txt": "a",
		"chart/Chart.yaml": "apiVersion: v2\nname: web\nversion: 0.1.0\n",
		"values.yaml":      "a: decoy", "deep/values.yaml": "a: 1", "deep/dir/kept": "",
	})
	for link, target := range map[string]string{"prod/link.txt": "target.txt", "chart/dir": "../deep/dir"} {
		if err := os.Symlink(filepath.FromSlash(target), filepath.Join(root, filepath.FromSlash(link))); err != nil {
			t.Skip("symlinks need a privilege here:", err)
		}
	}
	expectFiles(t, root, "prod", deployPath("Kustomize"), "prod/kustomization.yaml", "prod/target.txt")
	if runtime.GOOS != "windows" { // Windows drops "dir/.." before it opens a file.
		expectFiles(t, root, "chart", deployPath("Helm", "--values=dir/../values.yaml"), "deep/values.yaml")
	}
}

func TestReadsOutside(t *testing.T) {
	for want, paths := range map[bool][]v1alpha1.DeployPath{
		true:  {deployPath("Kustomize"), deployPath("Helm", "--values=../a.yaml")},
		false: {deployPath("Plain"), deployPath("Helm")},
	} {
		for _, d := range paths {
			if got := render.ReadsOutside(d); got != want {
				t.Errorf("%s with %q: %t", d.Tool, d.ExtraArgs, got)
			}
		}
	}
}

// server counts the requests it gets, and answers each with a manifest.
func server(t *testing.T) (url string, requests *atomic.Int64) {
	requests = new(atomic.Int64)
	s := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		requests.Add(1)
		_, _ = io.WriteString(w, "{apiVersion: v1, kind: ConfigMap, metadata: {name: remote}}")
	}))
	t.Cleanup(s.Close)
	t.Cleanup(func() {
		if n := requests.Load(); n != 0 {
			t.Errorf("the render sent %d requests", n)
		}
	})
	return s.URL, requests
}

func TestHelmReachesNothingByDefault(t *testing.T) {
	url, _ := server(t)
	got := mustRender(t, "testdata/helm", deployPath("Helm", "--kube-apiserver="+url))
	if v := field(t, got, "facts", "data", "lookup"); v != "{}" {
		t.Errorf("lookup returned %v", v)
	}

	const chart = "apiVersion: v2\nname: web\nversion: 0.1.0\n"
	expectUnrenderable(t, write(t, map[string]string{
		"Chart.yaml": chart + "dependencies: [{name: db, version: 1.0.0, repository: \"" + url + "\"}]\n",
	}), deployPath("Helm"), "db")
	expectUnrenderable(t, write(t, map[string]string{
		"Chart.yaml":         chart,
		"values.schema.json": `{"$ref": "` + url + `/schema.json"}`,
	}), deployPath("Helm"), "not supported")
}

// putOnPath puts programs on PATH that create the file they return.
func putOnPath(t *testing.T, names ...string) (marker string) {
	t.Helper()
	dir := t.TempDir()
	marker = filepath.Join(t.TempDir(), "ran")
	for _, name := range names {
		script := "#!/bin/sh\necho ran > '" + marker + "'\n"
		if runtime.GOOS == "windows" {
			name, script = name+".bat", "@echo ran > \""+marker+"\"\r\n"
		}
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(script), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := os.Chmod(p, 0o700); err != nil {
			t.Fatal(err)
		}
	}
	t.Setenv("PATH", dir+string(filepath.ListSeparator)+os.Getenv("PATH"))
	return marker
}

func TestKustomizeRefusesRemoteSourcesWithoutFetchingThem(t *testing.T) {
	url, _ := server(t)
	marker := putOnPath(t, "git")
	for name, kustomization := range map[string]string{
		"a file":              "resources: ['" + url + "/a.yaml']",
		"a git base":          "resources: ['" + url + "/repo.git//base?ref=main']",
		"a git base over ssh": "resources: ['git@127.0.0.1:org/repo.git//base?ref=main']",
		"a component":         "components: ['" + url + "/repo.git//base?ref=main']",
		"a patch":             "patches: [{path: '" + url + "/a.yaml'}]",
		"a schema":            "openapi: {path: '" + url + "/a.json'}",
	} {
		t.Run(name, func(t *testing.T) {
			dir := write(t, map[string]string{"kustomization.yaml": kustomization})
			for _, extraArgs := range [][]string{nil, {"--load-restrictor=LoadRestrictionsNone", "--enable-helm", "--enable-alpha-plugins"}} {
				expectUnrenderable(t, dir, deployPath("Kustomize", extraArgs...), "")
			}
		})
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Error("git ran")
	}
}

func TestKustomizeRunsNoProgramByDefault(t *testing.T) {
	marker := putOnPath(t, "helm", "function")
	for name, files := range map[string]map[string]string{
		"a Helm chart": {
			"kustomization.yaml":       "helmCharts: [{name: web, releaseName: web}]",
			"charts/web/Chart.yaml":    "apiVersion: v2\nname: web\nversion: 0.1.0\n",
			"charts/web/values.yaml":   "",
			"charts/web/templates/a.y": "",
		},
		"an exec function": {
			"kustomization.yaml": "generators: [function.yaml]",
			"function.yaml": "{apiVersion: example.com/v1, kind: Generator, metadata: {name: a, " +
				"annotations: {config.kubernetes.io/function: 'exec: {path: function}'}}}",
		},
		"an exec plugin": {
			"kustomization.yaml": "transformers: [plugin.yaml]",
			"plugin.yaml":        "{apiVersion: example.com/v1, kind: Transformer, metadata: {name: a}}",
		},
	} {
		t.Run(name, func(t *testing.T) {
			expectUnrenderable(t, write(t, files), deployPath("Kustomize"), "")
		})
	}
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Error("a program ran")
	}
}

// Helm reads HELM_PLUGINS when the process starts, so this test runs itself
// again with a post-renderer installed.
func TestHelmRunsAPostRendererOnlyWhenExtraArgsNameOne(t *testing.T) {
	const child = "RENDER_TEST_CHILD"
	if os.Getenv(child) == "" {
		exe, err := os.Executable()
		if err != nil {
			t.Fatal(err)
		}
		plugins := write(t, map[string]string{"mark/plugin.yaml": "apiVersion: v1\nname: mark\nversion: 0.1.0\n" +
			"type: postrenderer/v1\nruntime: subprocess\nruntimeConfig:\n  platformCommand:\n    - command: '" + filepath.ToSlash(exe) + "'\n"})
		cmd := exec.Command(exe, "-test.run=^"+t.Name()+"$", "-test.v")
		cmd.Env = append(os.Environ(), child+"=1", "HELM_PLUGINS="+plugins)
		if out, err := cmd.CombinedOutput(); err != nil || !strings.Contains(string(out), "--- PASS: "+t.Name()) {
			t.Fatalf("%v\n%s", err, out)
		}
		return
	}
	marker := filepath.Join(t.TempDir(), "ran")
	t.Setenv(postRendererMarker, marker)
	mustRender(t, "testdata/helm", deployPath("Helm"))
	if _, err := os.Stat(marker); !errors.Is(err, fs.ErrNotExist) {
		t.Fatal("the post-renderer ran without --post-renderer")
	}
	mustRender(t, "testdata/helm", deployPath("Helm", "--post-renderer=mark"))
	if _, err := os.Stat(marker); err != nil {
		t.Errorf("--post-renderer had no effect: %v", err)
	}
}

func TestRenderPutsTheProcessBack(t *testing.T) {
	dir, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	path, transport := os.Getenv("PATH"), http.DefaultTransport
	mustRender(t, "testdata/kustomize/prod", deployPath("Kustomize"))
	mustRender(t, "testdata/helm", deployPath("Helm"))
	after, err := os.Getwd()
	if err != nil {
		t.Fatal(err)
	}
	if after != dir || os.Getenv("PATH") != path || http.DefaultTransport != transport {
		t.Errorf("directory %q, PATH %q, transport %T", after, os.Getenv("PATH"), http.DefaultTransport)
	}
}

func TestToolVersionsAreThePinnedOnes(t *testing.T) {
	mod, err := os.ReadFile("../../go.mod")
	if err != nil {
		t.Fatal(err)
	}
	helm, kustomize, ok := strings.Cut(strings.TrimPrefix(render.ToolVersions(), "helm "), ", kustomize ")
	if !ok || !strings.Contains(string(mod), "\thelm.sh/helm/v4 v"+helm+"\n") ||
		!strings.Contains(string(mod), "\tsigs.k8s.io/kustomize/kustomize/v5 v"+kustomize+"\n") {
		t.Errorf("%q doesn't match go.mod", render.ToolVersions())
	}
	if v := field(t, mustRender(t, "testdata/helm", deployPath("Helm")), "facts", "data", "helm"); v != "v"+helm {
		t.Errorf("a chart sees Helm %v, want v%s", v, helm)
	}
}
