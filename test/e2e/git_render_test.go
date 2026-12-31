//go:build e2e

package e2e

import (
	"fmt"
	"maps"
	"slices"
	"strings"
	"testing"
	"time"

	coordinationv1 "k8s.io/api/coordination/v1"
	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"sigs.k8s.io/controller-runtime/pkg/client"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/render"
)

const (
	gitAdapterImageEnv  = "KADDIE_GIT_ADAPTER_IMAGE"
	gitAdapter          = "kaddie-git-adapter"
	gitAdapterContainer = "controller"
	renderSandbox       = "render-sandbox"
)

// installGitAdapter installs the chart with kaddie-git-adapter alone.
func installGitAdapter(t *testing.T, g *gitea, extra ...string) {
	t.Helper()
	values := gitAdapterValues(t, g)
	restoreChart(t)
	installChart(t, append(values, extra...)...)
	ensureEnabledSREConfig(t)
}

// gitAdapterValues enable kaddie-git-adapter, whose NetworkPolicy admits the
// API server and Gitea by the addresses behind their Services.
func gitAdapterValues(t *testing.T, g *gitea) []string {
	t.Helper()
	repo, digest := splitImage(t, gitAdapterImageEnv)
	apiServer := &corev1.Endpoints{} //nolint:staticcheck // SA1019: the docs tell installers to read it.
	if err := admin.Get(ctx, client.ObjectKey{Namespace: "default", Name: "kubernetes"}, apiServer); err != nil {
		t.Fatal(err)
	}
	var pods corev1.PodList
	if err := admin.List(ctx, &pods, client.InNamespace(g.namespace)); err != nil || len(pods.Items) != 1 {
		t.Fatalf("%d pods of Gitea: %v", len(pods.Items), err)
	}
	policy := "gitAdapter.networkPolicy."
	return []string{
		"--set", "gitAdapter.enabled=true",
		"--set", "gitAdapter.imagePullPolicy=Never",
		"--set", "gitAdapter.image.repository=" + repo,
		"--set", "gitAdapter.image.digest=" + digest,
		"--set-json", fmt.Sprintf(`gitAdapter.hostKinds={%q:"gitea"}`, g.host),
		"--set", policy + "kubeAPIServer.cidrs={" + apiServer.Subsets[0].Addresses[0].IP + "/32}",
		"--set", fmt.Sprintf("%skubeAPIServer.ports={%d}", policy, apiServer.Subsets[0].Ports[0].Port),
		"--set", policy + "gitHosts.cidrs={" + pods.Items[0].Status.PodIP + "/32}",
		"--set", fmt.Sprintf("%sgitHosts.ports={%d}", policy, giteaPort),
	}
}

// proposeEdits creates a Git proposal that is deleted when the test ends.
func proposeEdits(t *testing.T, repository, base string, edits ...v1.GitEdit) *v1.SREProposal {
	t.Helper()
	p := newGitProposal()
	p.Spec.Git = &v1.GitProposal{Repository: repository, BaseSHA: base, Edits: edits}
	if err := admin.Create(ctx, p); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { deleteIfPresent(t, p) })
	return p
}

// hasRender reports whether a render is recorded, and not only why it waits.
func hasRender(p *v1.SREProposal) bool {
	return p.Status.Render != nil && p.Status.Render.Phase != v1.RenderPhaseWaiting
}

func waitRender(t *testing.T, p *v1.SREProposal) *v1.RenderStatus {
	t.Helper()
	deadline := time.Now().Add(2 * time.Minute)
	for {
		got := storedProposal(t, p.Name)
		if hasRender(got) {
			return got.Status.Render
		}
		if time.Now().After(deadline) {
			logs, _ := kubectlE("-n", systemNamespace, "logs", "-l", "app.kubernetes.io/name="+gitAdapter, "--all-containers", "--prefix", "--tail=40")
			t.Fatalf("status.render of %s is %+v\n%s", p.Name, got.Status.Render, logs)
		}
		time.Sleep(500 * time.Millisecond)
	}
}

func expectRender(t *testing.T, got *v1.RenderStatus, phase v1.RenderPhase, reason string) {
	t.Helper()
	if got.Phase != phase || got.Reason != reason {
		t.Fatalf("status.render is %+v, want %s %q", got, phase, reason)
	}
}

// renderedRequests is one line for each request index of each deploy path.
func renderedRequests(r *v1.RenderStatus) []string {
	var out []string
	for _, d := range r.DeployPaths {
		for _, i := range d.RequestIndexes {
			q := r.Requests[i]
			out = append(out, strings.TrimSpace(fmt.Sprintf("%d %s %s %s %s %s/%s %s", i, d.Name, q.Verb, q.APIVersion, q.Resource, q.Namespace, q.Name, q.Body)))
		}
	}
	return out
}

func gitAdapterPods(t *testing.T) []corev1.Pod {
	t.Helper()
	var pods corev1.PodList
	if err := admin.List(ctx, &pods, client.InNamespace(systemNamespace), client.MatchingLabels{"app.kubernetes.io/name": gitAdapter}); err != nil {
		t.Fatal(err)
	}
	return slices.DeleteFunc(pods.Items, func(p corev1.Pod) bool { return p.DeletionTimestamp != nil })
}

func gitAdapterRestarts(t *testing.T) map[string]int32 {
	t.Helper()
	out := map[string]int32{}
	for _, p := range gitAdapterPods(t) {
		for _, c := range p.Status.ContainerStatuses {
			out[p.Name+"/"+c.Name] = c.RestartCount
		}
	}
	return out
}

// TestGT11_GT12_GT13_GT23_GT35_GT37_GitProposalsRenderFromARealGitHost runs two
// replicas against Gitea.
func TestGT11_GT12_GT13_GT23_GT35_GT37_GitProposalsRenderFromARealGitHost(t *testing.T) {
	const metacharacters = "$(touch pwned) `touch pwned`; touch pwned | tee pwned > pwned && \"q\" 'q' \\ * $HOME"
	const web = "{apiVersion: apps/v1, kind: Deployment, metadata: {name: web}, spec: {replicas: 1}}\n"

	g := startGitea(t)
	bases := map[string]string{
		"plain": g.repository(t, "plain",
			newFile("apps/web.yaml", "{apiVersion: v1, kind: Service, metadata: {name: web}, spec: {type: ClusterIP}}\n"),
			newFile("apps/old.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: old}}\n"),
			newFile("chart/Chart.yaml", "apiVersion: v2\nname: broken\nversion: 0.1.0\n"),
			newFile("chart/templates/web.yaml", web)),
		"helm": g.repository(t, "helm",
			newFile("chart/Chart.yaml", "apiVersion: v2\nname: web\nversion: 0.1.0\n"),
			newFile("chart/templates/web.yaml", "apiVersion: apps/v1\nkind: Deployment\nmetadata: {name: {{ .Release.Name }}}\nspec: {replicas: {{ .Values.replicas }}}\n"),
			newFile("chart/templates/config.yaml", "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: {{ .Values.config }}}\ndata: {arg: {{ .Values.arg | quote }}}\n"),
			newFile("chart/values-prod.yaml", "replicas: 3\nconfig: old\n")),
		"kustomize": g.repository(t, "kustomize",
			newFile("base/kustomization.yaml", "resources: [web.yaml]\n"),
			newFile("base/web.yaml", web),
			newFile("prod/kustomization.yaml", "resources: [../base, old.yaml]\nnamePrefix: prod-\nreplicas: [{name: web, count: 3}]\n"),
			newFile("prod/old.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: old}}\n")),
	}
	deleteIfPresent(t, g.credentials())
	installGitAdapter(t, g)
	registerRepositories(t,
		g.entry("plain",
			v1.DeployPath{Name: "apps", Path: "apps", Tool: "Plain", Namespace: "shop"},
			v1.DeployPath{Name: "broken", Path: "chart", Tool: "Helm", Namespace: "shop", ExtraArgs: []string{"--values=missing-values.yaml"}}),
		g.entry("helm", v1.DeployPath{Name: "chart", Path: "chart", Tool: "Helm", Namespace: "shop",
			ExtraArgs: []string{"--name-template=web", "--values=values-prod.yaml", "--set-literal", "arg=" + metacharacters}}),
		g.entry("kustomize", v1.DeployPath{Name: "prod", Path: "prod", Tool: "Kustomize", Namespace: "shop"}),
	)
	restarts := gitAdapterRestarts(t)

	plain := proposeEdits(t, "plain", bases["plain"],
		fileEdit("apps/web.yaml", "ClusterIP", "LoadBalancer"),
		fileCreate("apps/new.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: new}, data: {a: <b>}}\n"),
		v1.GitEdit{Path: "apps/old.yaml", Operation: v1.EditOperationDelete})

	t.Run("a render waits for the credential", func(t *testing.T) {
		waitFor(t, time.Minute, "the log to name the Secret", func() bool {
			logs, _ := kubectlE("-n", systemNamespace, "logs", "-l", "app.kubernetes.io/name="+gitAdapter, "-c", gitAdapterContainer, "--tail=-1")
			return strings.Contains(logs, "the Secret "+gitCredentials+" has no key "+g.host)
		})
		waitFor(t, time.Minute, "status.render to say what is missing", func() bool {
			got := storedProposal(t, plain.Name).Status.Render
			return got != nil && got.Phase == v1.RenderPhaseWaiting && got.Reason == "NoGitCredential" &&
				got.Message == "The Secret "+gitCredentials+" has no key "+g.host+"."
		})
	})
	g.giveCredentials(t)
	waitFor(t, 4*time.Minute, "the new key to make the repository renderable", func() bool {
		return hasRender(storedProposal(t, plain.Name))
	})

	t.Run("requests of every tool", func(t *testing.T) {
		helm := proposeEdits(t, "helm", bases["helm"], fileEdit("chart/values-prod.yaml", "replicas: 3\nconfig: old", "replicas: 7\nconfig: new"))
		kustomize := proposeEdits(t, "kustomize", bases["kustomize"],
			fileEdit("prod/kustomization.yaml", "old.yaml]\nnamePrefix: prod-\nreplicas: [{name: web, count: 3}]", "new.yaml]\nnamePrefix: prod-\nreplicas: [{name: web, count: 9}]"),
			fileCreate("prod/new.yaml", "{apiVersion: v1, kind: ConfigMap, metadata: {name: new}}\n"),
			v1.GitEdit{Path: "prod/old.yaml", Operation: v1.EditOperationDelete})
		for _, tc := range []struct {
			p    *v1.SREProposal
			want []string
		}{
			{plain, []string{
				`0 apps create v1 configmaps shop/new {"apiVersion":"v1","data":{"a":"<b>"},"kind":"ConfigMap","metadata":{"name":"new"}}`,
				`1 apps patch v1 services shop/web {"spec":{"type":"LoadBalancer"}}`,
				`2 apps delete v1 configmaps shop/old`,
			}},
			{helm, []string{
				`0 chart create v1 configmaps shop/new {"apiVersion":"v1","data":{"arg":"` + strings.NewReplacer(`\`, `\\`, `"`, `\"`).Replace(metacharacters) + `"},"kind":"ConfigMap","metadata":{"name":"new"}}`,
				`1 chart patch apps/v1 deployments shop/web {"spec":{"replicas":7}}`,
				`2 chart delete v1 configmaps shop/old`,
			}},
			{kustomize, []string{
				`0 prod create v1 configmaps shop/prod-new {"apiVersion":"v1","kind":"ConfigMap","metadata":{"name":"prod-new"}}`,
				`1 prod patch apps/v1 deployments shop/prod-web {"spec":{"replicas":9}}`,
				`2 prod delete v1 configmaps shop/prod-old`,
			}},
		} {
			got := waitRender(t, tc.p)
			expectRender(t, got, v1.RenderPhaseRendered, "")
			lines := renderedRequests(got)
			slices.Sort(lines)
			slices.Sort(tc.want)
			if !slices.Equal(lines, tc.want) || len(got.Requests) != len(tc.want) {
				t.Errorf("%s: %d requests\n%s\nwant\n%s", tc.p.Spec.Git.Repository, len(got.Requests), strings.Join(lines, "\n"), strings.Join(tc.want, "\n"))
			}
			if !strings.HasSuffix(got.RendererVersion, " ("+render.ToolVersions()+")") || got.HeadTreeSHA == "" {
				t.Errorf("rendererVersion %q, headTreeSHA %q", got.RendererVersion, got.HeadTreeSHA)
			}
			asAPI := newAPIProposal()
			asAPI.Spec.API.Requests = make([]v1.APIRequest, len(got.Requests))
			for i, q := range got.Requests {
				asAPI.Spec.API.Requests[i].RequestFields = q.RequestFields
			}
			if err := admin.Create(ctx, asAPI, client.DryRunAll); err != nil {
				t.Errorf("%s: the API server refuses the requests in an Api proposal: %v", tc.p.Spec.Git.Repository, err)
			}
		}
	})

	t.Run("an edit to a base that only an overlay deploys", func(t *testing.T) {
		got := waitRender(t, proposeEdits(t, "kustomize", bases["kustomize"], fileEdit("base/web.yaml", "{name: web}", "{name: web, labels: {tier: front}}")))
		expectRender(t, got, v1.RenderPhaseRendered, "")
		if want := []string{`0 prod patch apps/v1 deployments shop/prod-web {"metadata":{"labels":{"tier":"front"}}}`}; !slices.Equal(renderedRequests(got), want) {
			t.Errorf("requests %q, want %q", renderedRequests(got), want)
		}
	})

	t.Run("an edit no deploy path consumes", func(t *testing.T) {
		got := waitRender(t, proposeEdits(t, "helm", bases["helm"], fileCreate("docs/notes.md", "notes\n"), fileEdit("chart/values-prod.yaml", "replicas: 3", "replicas: 7")))
		expectRender(t, got, v1.RenderPhaseUnrenderable, "UnconsumedPath")
		if want := []string{`0 chart patch apps/v1 deployments shop/web {"spec":{"replicas":7}}`}; got.HeadTreeSHA == "" || !slices.Equal(renderedRequests(got), want) {
			t.Errorf("headTreeSHA %q, requests %q, want %q", got.HeadTreeSHA, renderedRequests(got), want)
		}
	})

	t.Run("a missing values file", func(t *testing.T) {
		got := waitRender(t, proposeEdits(t, "plain", bases["plain"], fileEdit("apps/web.yaml", "ClusterIP", "NodePort"), fileEdit("chart/templates/web.yaml", "replicas: 1", "replicas: 2")))
		expectRender(t, got, v1.RenderPhaseUnrenderable, "")
		if want := []string{`0 apps patch v1 services shop/web {"spec":{"type":"NodePort"}}`}; !slices.Equal(renderedRequests(got), want) {
			t.Errorf("requests %q, want %q", renderedRequests(got), want)
		}
		i := slices.IndexFunc(got.DeployPaths, func(d v1.RenderedDeployPath) bool { return d.Name == "broken" })
		if i < 0 || got.DeployPaths[i].Rendered == nil || *got.DeployPaths[i].Rendered || !strings.Contains(got.DeployPaths[i].Reason, "missing-values.yaml") {
			t.Errorf("deploy paths %+v, want Helm's error for broken", got.DeployPaths)
		}
	})

	t.Run("a base off the target branch, and an edit that doesn't apply", func(t *testing.T) {
		elsewhere := g.commit(t, "helm", "elsewhere", newFile("a.txt", "a\n"))
		good := fileEdit("chart/values-prod.yaml", "replicas: 3", "replicas: 7")
		expectRender(t, waitRender(t, proposeEdits(t, "helm", elsewhere, good)), v1.RenderPhaseFailed, "BaseTooOld")
		expectRender(t, waitRender(t, proposeEdits(t, "helm", bases["helm"], fileEdit("chart/values-prod.yaml", "replicas: 4", "replicas: 7"))), v1.RenderPhaseFailed, "NoMatch")
	})

	if now := gitAdapterRestarts(t); !maps.Equal(now, restarts) {
		t.Errorf("containers restarted: %v, were %v", now, restarts)
	}

	t.Run("the standby takes over", func(t *testing.T) {
		leader := func() string {
			var lease coordinationv1.Lease
			if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: gitAdapter + "-leader"}, &lease); err != nil || lease.Spec.HolderIdentity == nil {
				return ""
			}
			pod, _, _ := strings.Cut(*lease.Spec.HolderIdentity, "_")
			return pod
		}
		old, standby := leader(), ""
		pods := gitAdapterPods(t)
		for _, p := range pods {
			if p.Name != old {
				standby = p.Name
			}
		}
		if len(pods) != 2 || old == "" || standby == "" {
			t.Fatalf("the leader is %q among %d pods, want one of two", old, len(pods))
		}
		// A deleted pod's replacement could lead before the standby does, so
		// the Deployment shrinks by the leader.
		if _, err := kubectlE("-n", systemNamespace, "annotate", "pod", old, "controller.kubernetes.io/pod-deletion-cost=-1"); err != nil {
			t.Fatal(err)
		}
		if _, err := kubectlE("-n", systemNamespace, "scale", "deploy/"+gitAdapter, "--replicas=1"); err != nil {
			t.Fatal(err)
		}
		waitFor(t, time.Minute, "the leader to go away", func() bool {
			return apierrors.IsNotFound(admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: old}, &corev1.Pod{}))
		})
		got := waitRender(t, proposeEdits(t, "helm", bases["helm"], fileEdit("chart/values-prod.yaml", "replicas: 3", "replicas: 5")))
		expectRender(t, got, v1.RenderPhaseRendered, "")
		if now := leader(); now != standby {
			t.Errorf("the leader is %q, want the standby %q", now, standby)
		}
	})
}

// TestGT15_GT36_TheRenderSandboxHoldsNothingAndIsCutOff gives the sandbox every
// trick a repository can play. Each render that would never end is held by the
// container's limits.
func TestGT15_GT36_TheRenderSandboxHoldsNothingAndIsCutOff(t *testing.T) {
	const (
		loop = "{{ range until 100000 }}{{ range until 100000 }}{{ range until 100000 }}{{ end }}{{ end }}{{ end }}\n"
		// 192.0.2.0/24 is reserved for documentation, so no answer comes.
		remote = "https://192.0.2.1"
	)
	bomb := "apiVersion: v1\nkind: ConfigMap\nmetadata: {name: bomb}\na0: &a0 [x, x, x, x, x, x, x, x, x, x]\n"
	for i := 1; i < 10; i++ {
		bomb += fmt.Sprintf("a%d: &a%d [%s*a%d]\n", i, i, strings.Repeat(fmt.Sprintf("*a%d, ", i-1), 9), i-1)
	}

	g := startGitea(t)
	base := g.repository(t, "infra",
		newFile("chart/Chart.yaml", "apiVersion: v2\nname: web\nversion: 0.1.0\n"),
		newFile("chart/templates/web.yaml", "{apiVersion: v1, kind: Service, metadata: {name: web}, spec: {type: ClusterIP}}\n"),
		newFile("overlay/kustomization.yaml", "resources: [web.yaml]\n"),
		newFile("overlay/web.yaml", "{apiVersion: v1, kind: Service, metadata: {name: web}, spec: {type: ClusterIP}}\n"))
	g.giveCredentials(t)
	installGitAdapter(t, g, "--set", "gitAdapter.replicas=1", "--set", "gitAdapter.limits.timeout=10s")
	registerRepositories(t, g.entry("infra",
		v1.DeployPath{Name: "chart", Path: "chart", Tool: "Helm", Namespace: "shop"},
		v1.DeployPath{Name: "overlay", Path: "overlay", Tool: "Kustomize", Namespace: "shop"}))
	pod := runningPod(t, gitAdapter)
	restarts := gitAdapterRestarts(t)
	watch := watchEgress(t, pod.Status.PodIP)

	t.Run("the container", func(t *testing.T) {
		const serviceAccount, credentials = "/var/run/secrets/kubernetes.io/serviceaccount/token", "/var/run/secrets/kaddie/git/"
		root := func(container string) string { return "/proc/" + containerPID(t, container) + "/root" }
		exists := func(path string) bool {
			_, err := runCmd("docker", "exec", cluster+"-control-plane", "test", "-e", path)
			return err == nil
		}
		controller, sandbox := root(gitAdapterContainer), root(renderSandbox)
		for _, file := range []string{serviceAccount, credentials + g.host} {
			if !exists(controller + file) {
				t.Errorf("the controller has no %s", file)
			}
		}
		if !exists(sandbox+"/component") || exists(sandbox+"/var/run/secrets") || exists(sandbox+"/run/secrets") {
			t.Error("the sandbox has a directory of Secrets")
		}
		for _, dir := range []string{"/", "/tmp/", "/work/"} {
			if _, err := runCmd("docker", "exec", cluster+"-control-plane", "touch", sandbox+dir+"e2e"); err == nil || !strings.Contains(err.Error(), "Read-only file system") {
				t.Errorf("a write to %s in the sandbox: %v, want a read-only file system", dir, err)
			}
		}
	})

	good := func(t *testing.T, serviceType string) {
		t.Helper()
		for _, file := range []string{"chart/templates/web.yaml", "overlay/web.yaml"} {
			got := waitRender(t, proposeEdits(t, "infra", base, fileEdit(file, "ClusterIP", serviceType)))
			expectRender(t, got, v1.RenderPhaseRendered, "")
		}
	}

	t.Run("lookup finds nothing", func(t *testing.T) {
		got := waitRender(t, proposeEdits(t, "infra", base, fileCreate("chart/templates/lookup.yaml",
			`{apiVersion: v1, kind: ConfigMap, metadata: {name: found}, data: {secrets: {{ lookup "v1" "Secret" "`+systemNamespace+`" "" | toJson | quote }}}}`)))
		expectRender(t, got, v1.RenderPhaseRendered, "")
		if len(got.Requests) != 1 || !strings.Contains(got.Requests[0].Body, `"data":{"secrets":"{}"}`) {
			t.Errorf("requests %+v, want a ConfigMap with an empty lookup", got.Requests)
		}
	})

	overlay := func(kustomization string) v1.GitEdit {
		return fileEdit("overlay/kustomization.yaml", "resources: [web.yaml]", kustomization)
	}
	for _, tc := range []struct {
		name   string
		phase  v1.RenderPhase
		reason string
		limits []render.Limit
		edits  []v1.GitEdit
	}{
		{name: "a remote chart dependency", phase: v1.RenderPhaseUnrenderable, edits: []v1.GitEdit{
			fileEdit("chart/Chart.yaml", "version: 0.1.0\n", "version: 0.1.0\ndependencies: [{name: remote, version: 1.0.0, repository: \""+remote+"\"}]\n")}},
		{name: "a remote base", phase: v1.RenderPhaseUnrenderable, edits: []v1.GitEdit{overlay("resources: [\"" + remote + "/base.yaml\"]")}},
		{name: "an exec plugin", phase: v1.RenderPhaseUnrenderable, edits: []v1.GitEdit{
			overlay("resources: [web.yaml]\ngenerators: [plugin.yaml]"),
			fileCreate("overlay/plugin.yaml", "{apiVersion: example.com/v1, kind: Generator, metadata: {name: a, annotations: {config.kubernetes.io/function: 'exec: {path: /component}'}}}\n")}},
		{name: "an endless template", phase: v1.RenderPhaseFailed, reason: "SandboxLimit", limits: []render.Limit{render.LimitTimeout},
			edits: []v1.GitEdit{fileCreate("chart/templates/loop.yaml", loop)}},
		{name: "100 MiB of output", phase: v1.RenderPhaseFailed, reason: "SandboxLimit", limits: []render.Limit{render.LimitOutputBytes, render.LimitMemory},
			edits: []v1.GitEdit{fileCreate("chart/templates/long.yaml", `{apiVersion: v1, kind: ConfigMap, metadata: {name: long}, data: {a: {{ repeat 104857600 "x" }}}}`)}},
		{name: "an alias bomb in an overlay", phase: v1.RenderPhaseFailed, reason: "SandboxLimit", limits: []render.Limit{render.LimitTimeout, render.LimitMemory},
			edits: []v1.GitEdit{overlay("resources: [web.yaml, bomb.yaml]"), fileCreate("overlay/bomb.yaml", bomb)}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			started := time.Now()
			got := waitRender(t, proposeEdits(t, "infra", base, tc.edits...))
			expectRender(t, got, tc.phase, tc.reason)
			if len(got.Requests) != 0 || len(got.DeployPaths) != 1 {
				t.Fatalf("status.render is %+v, want one deploy path and no requests", got)
			}
			why := got.DeployPaths[0].Reason
			t.Logf("after %s: %s", time.Since(started).Round(100*time.Millisecond), why)
			if len(tc.limits) > 0 && !slices.ContainsFunc(tc.limits, func(l render.Limit) bool { return strings.Contains(why, string(l)) }) {
				t.Errorf("the reason is %q, want one of the limits %v", why, tc.limits)
			}
		})
		if len(tc.limits) > 0 {
			good(t, "NodePort")
		}
	}

	if now := gitAdapterRestarts(t); !maps.Equal(now, restarts) {
		t.Errorf("containers restarted: %v, were %v", now, restarts)
	}

	t.Run("the network", func(t *testing.T) {
		allowed := []flow{
			{"tcp", clusterIP(t, "default", "kubernetes"), "443"},
			{"tcp", clusterIP(t, g.namespace, giteaService), fmt.Sprint(giteaPort)},
			{"udp", clusterIP(t, "kube-system", "kube-dns"), "53"},
			{"tcp", clusterIP(t, "kube-system", "kube-dns"), "53"},
		}
		seen := watch.stop(t, pod.Status.PodIP)
		for _, f := range allowed[:2] {
			if !seen[f] {
				t.Errorf("the watch missed %s", f)
			}
		}
		for f := range seen {
			if !slices.Contains(allowed, f) {
				t.Errorf("the pod connected to %s", f)
			}
		}

		// CoreDNS serves its metrics on 9153. The same probe under another
		// label shows that it answers, so the refusal is the policy.
		metrics := clusterIP(t, "kube-system", "kube-dns") + ":9153"
		for name, want := range map[string]bool{gitAdapter: false, "e2e-probe": true} {
			probe := restrictedPod("e2e-egress-"+name, systemNamespace, map[string]string{"app.kubernetes.io/name": name},
				`sleep 5; if nc -w 3 -z "${1%:*}" "${1#*:}"; then echo "$1 open"; else echo "$1 closed"; fi`, metrics)
			createPod(t, probe)
			if open, probed := parseProbe(podOutput(t, probe))[metrics]; !probed || open != want {
				t.Errorf("a pod labelled %s reached %s: %v, want %v", name, metrics, open, want)
			}
		}
	})
}
