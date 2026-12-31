//go:build e2e

package e2e

import (
	"context"
	"encoding/base64"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	appsv1 "k8s.io/api/apps/v1"
	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/util/wait"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
	"github.com/kaddieorg/kaddie/test/mocks/mcp"
)

// TestTT1_TT3_TT4_TT5_TT6_TT7_TT18_TT24_SourceConfigAndCredentialsOnKind
// installs the chart with real tools.sources and changes the sources' Secrets
// and ConfigMap on the live cluster: the catalog's order and what a run is
// told is unavailable (TT1), a Secret missing at startup and created
// later (TT6), rotated credentials (TT7), the mounts (TT3), the §6.5 log
// lines against the served catalog (TT18), a ConfigMap edit that adds a tool
// while a run is going (TT24), a bad source and a bad file applied by hand on
// a reload and at startup (TT5), and readiness with every source down (TT4).
func TestTT1_TT3_TT4_TT5_TT6_TT7_TT18_TT24_SourceConfigAndCredentialsOnKind(t *testing.T) {
	st := installSourcesStack(t, sourcesOptions{withoutLateSecret: true})
	tools := st.tools
	startPod := tools.pod

	t.Run("TT1 the catalog orders built-ins, then http tools in values order, defers mcp tools, and a run's instructions list what is unavailable", func(t *testing.T) {
		c := tools.catalog(t)
		var want []string
		for _, src := range configuredSources(t) {
			if src == "mock" || src == "late" {
				continue
			}
			for _, tl := range sourcesToolsOf(t, src) {
				want = append(want, src+"."+tl.(map[string]any)["name"].(string))
			}
		}
		// The git source is always present, after the configured sources.
		want = append(want, "git.list_repo_files", "git.read_repo_file")
		var external []string
		for i, d := range c.Tools {
			if d.Kind == api.KindBuiltin {
				if len(external) > 0 {
					t.Errorf("built-in %s at %d comes after an external tool", d.WireName, i)
				}
				continue
			}
			external = append(external, d.DisplayName)
		}
		if !slices.Equal(external, want) {
			t.Errorf("external tools are offered as\n%v\nwant sources, then tools, in values order\n%v", external, want)
		}
		for _, d := range c.Deferred {
			if d.Source != "mock" {
				t.Errorf("deferred %s is from %q, want only the mcp source's tools", d.WireName, d.Source)
			}
		}
		if _, ok := toolByWire(api.Catalog{Tools: c.Deferred}, "mock__search_logs"); !ok || len(c.Deferred) != 44 {
			t.Errorf("%d deferred tools, want the mcp source's 44 indexed ones", len(c.Deferred))
		}
		wantUnavailable := []api.Unavailable{
			{Source: "mock", Tool: "loose_tool", Reason: api.AvailOverlayLoosens},
			{Source: "mock", Tool: "retired_tool", Reason: api.AvailToolNotOffered},
			{Source: "late", Type: "http", Reason: api.AvailSecretNotMounted},
		}
		for _, u := range wantUnavailable {
			if !slices.Contains(c.Unavailable, u) {
				t.Errorf("unavailable %v lacks %+v", c.Unavailable, u)
			}
		}

		st.mock.push(t, textStep("Nothing to do."))
		sid, _ := st.startSession(t, "Say hello.")
		st.waitRunEnded(t, sid, 4*time.Minute)
		body := string(st.mock.state(t).Requests[0].Body)
		for _, line := range []string{
			"Tool source late is unavailable: SecretNotMounted.",
			"Tool mock.loose_tool is unavailable: OverlayLoosens.",
			"Tool mock.retired_tool is unavailable: ToolNotOffered.",
		} {
			if !strings.Contains(body, line) {
				t.Errorf("the run's instructions lack %q", line)
			}
		}
	})

	t.Run("TT6 a source whose Secret is missing is SecretNotMounted while the others serve, and comes back with no restart", func(t *testing.T) {
		c := tools.catalog(t)
		if r := unavailableReason(c, "late", ""); r != api.AvailSecretNotMounted {
			t.Fatalf("late is listed %q, want %s (unavailable %v)", r, api.AvailSecretNotMounted, c.Unavailable)
		}
		if _, ok := toolByWire(c, "late__ping"); ok {
			t.Fatal("late__ping is offered while its Secret is missing")
		}
		if _, e := tools.call(t, "late__ping", map[string]any{}); e == nil || e.Reason != api.ReasonUnknownTool && e.Reason != api.ReasonSourceUnavailable {
			t.Errorf("late__ping while the Secret is missing: %v, want UnknownTool or SourceUnavailable", e)
		}
		tools.mustCall(t, "api__status", map[string]any{})
		tools.mustCall(t, "basic__status", map[string]any{})
		if _, ok := toolByWire(c, "mock__search_logs"); !ok {
			t.Error("the mcp source does not serve while another source's Secret is missing")
		}

		created := time.Now()
		upsertSecret(t, lateSecretObj("late-token-1"))
		waitFor(t, 3*time.Minute, "late to become available", func() bool {
			c := tools.catalog(t)
			_, ok := toolByWire(c, "late__ping")
			return ok && unavailableReason(c, "late", "") == ""
		})
		d := time.Since(created)
		t.Logf("late became available %s after its Secret was created", d.Round(time.Second))
		if d > 2*time.Minute {
			t.Errorf("late became available %s after its Secret was created, over 2 minutes", d.Round(time.Second))
		}
		mcpReset(t, st.mcp)
		tools.mustCall(t, "late__ping", map[string]any{})
		if got := lastAuthorization(t, st.mcp, "/late/"); got != "Bearer late-token-1" {
			t.Errorf("the mock saw Authorization %q, want the new Secret's token", got)
		}
		assertNoRestart(t, startPod)
	})

	t.Run("TT7 a rotated Secret reaches the mock within 2 minutes with no restart", func(t *testing.T) {
		rotated := time.Now()
		upsertSecret(t, lateSecretObj("late-token-2"))
		waitFor(t, 3*time.Minute, "the mock to see the rotated token", func() bool {
			mcpReset(t, st.mcp)
			tools.mustCall(t, "late__ping", map[string]any{})
			return lastAuthorization(t, st.mcp, "/late/") == "Bearer late-token-2"
		})
		d := time.Since(rotated)
		t.Logf("the rotated token reached the mock %s after the update", d.Round(time.Second))
		if d > 2*time.Minute {
			t.Errorf("the rotated token reached the mock %s after the update, over 2 minutes", d.Round(time.Second))
		}
		mcpReset(t, st.mcp)
		for range 3 {
			tools.mustCall(t, "late__ping", map[string]any{})
		}
		for _, r := range requestsUnder(mcpRequests(t, st.mcp), "/late/") {
			if got := r.Header.Get("Authorization"); got != "Bearer late-token-2" {
				t.Errorf("after the rotation the mock saw Authorization %q", got)
			}
		}

		// The client certificate rotates the same way: the TLS mock is told
		// to accept only the new common name.
		const rotatedCN = clientCN + "-rotated"
		cfg := mcpTLSConfig()
		cfg.Auth.ClientCN = rotatedCN
		if err := st.mcpTLS.SetConfig(ctx, cfg); err != nil {
			t.Fatal(err)
		}
		rotated = time.Now()
		st.ca.client(t, "tools-e2e-client", rotatedCN)
		waitFor(t, 3*time.Minute, "the TLS mock to see the rotated client certificate", func() bool {
			_, e := tools.call(t, "mtls__status", map[string]any{})
			return e == nil
		})
		d = time.Since(rotated)
		t.Logf("the rotated client certificate reached the mock %s after the update", d.Round(time.Second))
		if d > 2*time.Minute {
			t.Errorf("the rotated client certificate reached the mock %s after the update, over 2 minutes", d.Round(time.Second))
		}
		mcpReset(t, st.mcpTLS)
		tools.mustCall(t, "mtls__status", map[string]any{})
		for _, r := range mcpRequests(t, st.mcpTLS) {
			if r.ClientCN != rotatedCN {
				t.Errorf("after the rotation the TLS mock saw client CN %q", r.ClientCN)
			}
		}
		assertNoRestart(t, startPod)
	})

	t.Run("TT3 each source's Secret, CA and client certificate mount optional at its path, and nowhere else", func(t *testing.T) {
		pod := runningPod(t, toolsService)
		want := map[string]string{ // Secret -> mount path, one per source volume
			"tools-e2e-api":    "/var/run/secrets/kaddie/sources/api",
			"tools-e2e-basic":  "/var/run/secrets/kaddie/sources/basic",
			"tools-e2e-client": "/var/run/secrets/kaddie/sources/mtls-client",
			lateSecret:         "/var/run/secrets/kaddie/sources/late",
			"tools-prometheus": "/var/run/secrets/kaddie/sources/prometheus",
		}
		caMounts := []string{"/var/run/secrets/kaddie/sources/mtls-ca", "/var/run/secrets/kaddie/sources/prometheus-ca"}
		mounts := map[string]string{}
		for _, c := range pod.Spec.Containers {
			for _, m := range c.VolumeMounts {
				mounts[m.Name] = m.MountPath
			}
		}
		var gotCA []string
		for _, v := range pod.Spec.Volumes {
			if v.Secret == nil {
				continue
			}
			path := mounts[v.Name]
			switch name := v.Secret.SecretName; {
			case name == "tools-e2e-ca":
				gotCA = append(gotCA, path)
				if v.Secret.Optional == nil || !*v.Secret.Optional {
					t.Errorf("the CA volume %s is not optional", v.Name)
				}
			case want[name] != "":
				if path != want[name] {
					t.Errorf("Secret %s mounts at %s, want %s", name, path, want[name])
				}
				if v.Secret.Optional == nil || !*v.Secret.Optional {
					t.Errorf("the volume of Secret %s is not optional", name)
				}
				delete(want, name)
			}
		}
		slices.Sort(gotCA)
		if !slices.Equal(gotCA, caMounts) {
			t.Errorf("tools-e2e-ca mounts at %v, want %v", gotCA, caMounts)
		}
		if len(want) != 0 {
			t.Errorf("source Secrets with no volume: %v", want)
		}
		// The mounted files are the Secret's keys, read in the container.
		pid := containerPID(t, "kaddie-tools")
		if got := nodeExec(t, "cat", "/proc/"+pid+"/root/var/run/secrets/kaddie/sources/api/apiKey"); got != canaryAPIKey {
			t.Error("the api source's apiKey is not the mounted Secret's value")
		}
		// Nowhere else: no other pod in the cluster mounts a source Secret.
		var pods corev1.PodList
		if err := admin.List(ctx, &pods); err != nil {
			t.Fatal(err)
		}
		sourceSecret := func(n string) bool { return strings.HasPrefix(n, "tools-") }
		for _, p := range pods.Items {
			if strings.HasPrefix(p.Name, toolsService+"-") && p.Namespace == systemNamespace {
				continue
			}
			for _, v := range p.Spec.Volumes {
				if v.Secret != nil && sourceSecret(v.Secret.SecretName) {
					t.Errorf("pod %s/%s mounts source Secret %s", p.Namespace, p.Name, v.Secret.SecretName)
				}
				if v.Projected != nil {
					for _, src := range v.Projected.Sources {
						if src.Secret != nil && sourceSecret(src.Secret.Name) {
							t.Errorf("pod %s/%s projects source Secret %s", p.Namespace, p.Name, src.Secret.Name)
						}
					}
				}
			}
			for _, c := range p.Spec.Containers {
				for _, e := range c.Env {
					if e.ValueFrom != nil && e.ValueFrom.SecretKeyRef != nil && sourceSecret(e.ValueFrom.SecretKeyRef.Name) {
						t.Errorf("pod %s/%s reads source Secret %s into its environment", p.Namespace, p.Name, e.ValueFrom.SecretKeyRef.Name)
					}
				}
			}
		}
		dep := &appsv1.Deployment{}
		if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: toolsService}, dep); err != nil {
			t.Fatal(err)
		}
		for k := range dep.Spec.Template.Annotations {
			if strings.Contains(strings.ToLower(k), "checksum") {
				t.Errorf("the Deployment's pod template carries %s", k)
			}
		}
	})

	t.Run("TT18 the log lines match the catalog kaddie-tools serves, and an MCP re-list logs again", func(t *testing.T) {
		checkLogLinesMatchCatalog(t, tools.logs(t), tools.catalog(t))

		notified := time.Now()
		if err := st.mcp.NotifyListChanged(ctx); err != nil {
			t.Fatal(err)
		}
		checkLogLinesMatchCatalog(t, relistLines(t, tools, notified), tools.catalog(t), "mock")
	})

	t.Run("TT24 a ConfigMap edit adds a tool within 2 minutes with no restart, and a running run keeps its tools", func(t *testing.T) {
		st.mock.push(t,
			callStep("Checking the status.", use("toolu_tt24_1", "api__status", map[string]any{})),
			mockStep{Text: "Checking again after a while.", DelayMs: 150_000, ToolUses: []mockToolUse{use("toolu_tt24_2", "api__status", map[string]any{})}},
			textStep("The status is fine."),
			textStep("A new run sees the new tool."),
		)
		running, _ := st.startSession(t, "Check the mock service's status twice.")
		waitFor(t, 2*time.Minute, "the run to wait on the model", func() bool { return st.mock.state(t).Served >= 2 })

		applied := tools.metric(t, "kaddie_tools_config_reloads_total", map[string]string{"outcome": registry.ReloadApplied})
		edited := time.Now()
		editToolsConfig(t, func(cfg map[string]any) {
			src := configSource(t, cfg, "api")
			src["tools"] = append(src["tools"].([]any), map[string]any{
				"name": "added", "description": "Read the page an operator added by editing the ConfigMap.",
				"request": map[string]any{"path": "/added"},
			})
		})
		tools.waitReloads(t, registry.ReloadApplied, applied, 3*time.Minute, false)
		waitFor(t, time.Minute, "api__added in the catalog", func() bool {
			_, ok := toolByWire(tools.catalog(t), "api__added")
			return ok
		})
		d := time.Since(edited)
		t.Logf("the added tool reached the catalog %s after the edit", d.Round(time.Second))
		if d > 2*time.Minute {
			t.Errorf("the added tool reached the catalog %s after the edit, over 2 minutes", d.Round(time.Second))
		}
		assertNoRestart(t, startPod)
		if res := tools.mustCall(t, "api__added", map[string]any{}); !strings.Contains(res.Content, `"added":true`) {
			t.Errorf("api__added answered %q", res.Content)
		}
		if got := tools.metric(t, "kaddie_tools_config_reload_failed", nil); got != 0 {
			t.Errorf("kaddie_tools_config_reload_failed = %v after a valid reload", got)
		}

		// TT18 on a reload: the lines logged since the edit, up to "config
		// reloaded", match the catalog. The registry logs them first.
		var reloadLines []logLine
		reloaded := false
		for _, l := range tools.logs(t) {
			if ts, err := time.Parse(time.RFC3339Nano, l.str("ts")); err != nil || ts.Before(edited) {
				continue
			}
			reloadLines = append(reloadLines, l)
			if l.str("msg") == "config reloaded" {
				reloaded = true
				break
			}
		}
		if !reloaded {
			t.Fatal("no config reloaded line since the edit")
		}
		checkLogLinesMatchCatalog(t, reloadLines, tools.catalog(t))

		if served := st.mock.state(t).Served; served != 2 {
			t.Fatalf("the running run asked the model again (%d steps served) before the catalog changed; the test proves nothing", served)
		}
		st.waitRunEnded(t, running, 4*time.Minute)
		reqs := st.mock.state(t).Requests
		if len(reqs) != 3 {
			t.Fatalf("the running run made %d LLM requests, want 3", len(reqs))
		}
		for i, r := range reqs {
			if names := requestToolNames(t, r.Body); slices.Contains(names, "api__added") {
				t.Errorf("request %d of the run that was going offers api__added", i+1)
			}
		}
		if a, b := requestTools(t, reqs[0].Body), requestTools(t, reqs[2].Body); a != b {
			t.Error("the running run's tools array changed between its first and last request")
		}
		fresh, _ := st.startSession(t, "Start over.")
		st.waitRunEnded(t, fresh, 2*time.Minute)
		reqs = st.mock.state(t).Requests
		if names := requestToolNames(t, reqs[len(reqs)-1].Body); !slices.Contains(names, "api__added") {
			t.Errorf("a run started after the reload is not offered api__added: %v", names)
		}
	})

	good := toolsConfigMap(t).Data["config.yaml"]

	t.Run("TT5 helm template renders a bad source: kaddie-tools, not Helm, checks sources", func(t *testing.T) {
		bad := `[{"name":"Bad_Name","type":"mcp","url":"http://catalog.example.com/api","tools":[{"name":"t","request":{"path":"x"}}]}]`
		args := append([]string{"template", releaseName, chartPath(), "--namespace", releaseNamespace, "--set", "tls.mode=existing"}, defaultValues...)
		if _, err := helmE(append(args, "--set-json", "tools.sources="+bad)...); err != nil {
			t.Errorf("helm template refused a bad source: %v", err)
		}
	})

	t.Run("TT5 TT19 a source error applied by hand takes only that source offline, naming the key, with no restart", func(t *testing.T) {
		for _, tc := range sourceCases(t) {
			applied := tools.metric(t, "kaddie_tools_config_reloads_total", map[string]string{"outcome": registry.ReloadApplied})
			editToolsConfig(t, tc.edit)
			tools.waitReloads(t, registry.ReloadApplied, applied, 3*time.Minute, true)
			c := tools.catalog(t)
			if r := unavailableReason(c, tc.source, ""); r != api.AvailConfigInvalid {
				t.Errorf("%s: source %s is listed %q, want %s; unavailable = %v", tc.name, tc.source, r, api.AvailConfigInvalid, c.Unavailable)
			}
			for _, d := range c.Tools {
				if d.Source == "api" {
					t.Errorf("%s: the misconfigured source still serves %s", tc.name, d.WireName)
				}
			}
			if r := unavailableReason(c, "mock", ""); r != "" {
				t.Errorf("%s: the mcp source mock went offline too: %s", tc.name, r)
			}
			var line logLine
			for _, l := range tools.logs(t) {
				if l.str("msg") == "source unavailable" && l.str("source") == tc.source {
					line = l
				}
			}
			if line.str("reason") != api.AvailConfigInvalid || !strings.Contains(line.str("error"), tc.path) {
				t.Errorf("%s: the source unavailable line %v doesn't give ConfigInvalid naming %s", tc.name, line, tc.path)
			}
			if got := tools.metric(t, "kaddie_tools_config_reload_failed", nil); got != 0 {
				t.Errorf("%s: kaddie_tools_config_reload_failed = %v, want 0: a source error is not a rejected reload", tc.name, got)
			}
			applied = tools.metric(t, "kaddie_tools_config_reloads_total", map[string]string{"outcome": registry.ReloadApplied})
			setToolsConfigText(t, good)
			tools.waitReloads(t, registry.ReloadApplied, applied, 3*time.Minute, true)
			tools.mustCall(t, "api__status", map[string]any{})
		}
		assertNoRestart(t, startPod)
	})

	rejections := map[string]string{} // case name -> the reload's "config key ..." message
	t.Run("TT5 an error outside the sources is rejected on reload, and the previous config keeps serving", func(t *testing.T) {
		for _, tc := range fileCases() {
			rejected := tools.metric(t, "kaddie_tools_config_reloads_total", map[string]string{"outcome": registry.ReloadRejected})
			editToolsConfig(t, tc.edit)
			tools.waitReloads(t, registry.ReloadRejected, rejected, 3*time.Minute, true)
			var msg string
			for _, l := range tools.logs(t) {
				if strings.HasPrefix(l.str("msg"), "config reload rejected") {
					msg = l.str("error")
				}
			}
			if !strings.Contains(msg, tc.path) {
				t.Errorf("%s: the rejection says %q, which does not name %s", tc.name, msg, tc.path)
			}
			if i := strings.Index(msg, "config key "); i >= 0 {
				rejections[tc.name] = msg[i:]
			}
			if got := tools.metric(t, "kaddie_tools_config_reload_failed", nil); got != 1 {
				t.Errorf("%s: kaddie_tools_config_reload_failed = %v, want 1", tc.name, got)
			}
			if _, ok := toolByWire(tools.catalog(t), "api__added"); !ok {
				t.Errorf("%s: the previous config's tool api__added is gone", tc.name)
			}
			tools.mustCall(t, "api__status", map[string]any{})
			setToolsConfigText(t, good)
		}
		applied := tools.metric(t, "kaddie_tools_config_reloads_total", map[string]string{"outcome": registry.ReloadApplied})
		tools.waitReloads(t, registry.ReloadApplied, applied, 3*time.Minute, true)
		if got := tools.metric(t, "kaddie_tools_config_reload_failed", nil); got != 0 {
			t.Errorf("kaddie_tools_config_reload_failed = %v once a valid config loaded", got)
		}
		assertNoRestart(t, startPod)
	})

	t.Run("TT5 TT14 at startup a bad source goes offline and an error outside the sources exits 2, naming the key", func(t *testing.T) {
		cases := fileCases()
		// Each file case in a pod of its own: the kaddie-tools image with the
		// bad config.yaml mounted, as the Deployment mounts it.
		repo, digest := splitImage(t, toolsImageEnv)
		var pods []*corev1.Pod
		for i, tc := range cases {
			cm := &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: fmt.Sprintf("e2e-tt5-bad-%d", i), Namespace: systemNamespace},
				Data: map[string]string{"config.yaml": applyEdit(t, good, tc.edit)}}
			apply(t, cm)
			t.Cleanup(func() { deleteIfPresent(t, cm) })
			p := restrictedPod(fmt.Sprintf("e2e-tt5-bad-%d", i), systemNamespace, map[string]string{"app.kubernetes.io/name": "e2e-probe"}, "")
			p.Spec.Containers[0].Image = repo + "@" + digest
			p.Spec.Containers[0].Command = nil
			p.Spec.Containers[0].Args = []string{"--config=/etc/kaddie-tools/config.yaml"}
			p.Spec.Containers[0].VolumeMounts = []corev1.VolumeMount{{Name: "config", MountPath: "/etc/kaddie-tools", ReadOnly: true}}
			p.Spec.Volumes = []corev1.Volume{{Name: "config", VolumeSource: corev1.VolumeSource{ConfigMap: &corev1.ConfigMapVolumeSource{LocalObjectReference: corev1.LocalObjectReference{Name: cm.Name}}}}}
			createPod(t, p)
			pods = append(pods, p)
		}
		for i, tc := range cases {
			out := podOutput(t, pods[i])
			if code := exitCode(t, pods[i]); code != 2 {
				t.Errorf("%s: kaddie-tools exited %d, want 2", tc.name, code)
			}
			if !strings.Contains(out, tc.path) {
				t.Errorf("%s: the startup error %q does not name %s", tc.name, strings.TrimSpace(out), tc.path)
			}
			if want, ok := rejections[tc.name]; !ok || !strings.Contains(out, want) {
				t.Errorf("%s: the startup error %q is not the reload's message %q", tc.name, strings.TrimSpace(out), want)
			}
		}

		t.Cleanup(func() {
			setToolsConfigText(t, good)
			deleteIfPresent(t, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: runningOrAnyToolsPod(t), Namespace: systemNamespace}})
			waitRolledOut(t, toolsService)
			tools.reconnect(t)
		})

		// The chart's own Deployment, restarted with a bad source: the new
		// pod becomes ready and lists the source ConfigInvalid.
		badSource := sourceCases(t)[slices.IndexFunc(sourceCases(t), func(c configCase) bool { return c.name == "an http:// URL to a host outside the cluster" })]
		editToolsConfig(t, badSource.edit)
		old := tools.pod
		deleteIfPresent(t, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: old, Namespace: systemNamespace}})
		waitFor(t, 3*time.Minute, "a new ready kaddie-tools pod", func() bool {
			p := runningOrAnyToolsPod(t)
			return p != old && p != "" && podNamedReady(p)
		})
		tools.reconnect(t)
		if r := unavailableReason(tools.catalog(t), "api", ""); r != api.AvailConfigInvalid {
			t.Errorf("after a restart with a bad source, api is listed %q, want %s", r, api.AvailConfigInvalid)
		}
		if r := unavailableReason(tools.catalog(t), "mock", ""); r != "" {
			t.Errorf("after a restart with a bad api source, mock is listed %q", r)
		}

		// And with an error outside the sources it exits 2.
		bad := cases[0]
		editToolsConfig(t, bad.edit)
		old = tools.pod
		deleteIfPresent(t, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: old, Namespace: systemNamespace}})
		var crashed corev1.Pod
		waitFor(t, 3*time.Minute, "the new kaddie-tools pod to exit 2", func() bool {
			var pods corev1.PodList
			if err := admin.List(ctx, &pods, client.InNamespace(systemNamespace), client.MatchingLabels{"app.kubernetes.io/name": toolsService}); err != nil {
				return false
			}
			for _, p := range pods.Items {
				if p.Name == old || len(p.Status.ContainerStatuses) == 0 {
					continue
				}
				cs := p.Status.ContainerStatuses[0]
				for _, term := range []*corev1.ContainerStateTerminated{cs.State.Terminated, cs.LastTerminationState.Terminated} {
					if term != nil && term.ExitCode == 2 {
						crashed = p
						return true
					}
				}
			}
			return false
		})
		// The container restarts and fails again, and kubelet can drop the
		// exited one's log in between: read whichever of the two is there.
		var out string
		named := wait.PollUntilContextTimeout(ctx, 2*time.Second, time.Minute, true, func(context.Context) (bool, error) {
			for _, previous := range []bool{true, false} {
				args := []string{"-n", systemNamespace, "logs", "pod/" + crashed.Name}
				if previous {
					args = append(args, "--previous")
				}
				if o, err := kubectlE(args...); err == nil && strings.TrimSpace(o) != "" {
					out = o
					if strings.Contains(o, bad.path) {
						return true, nil
					}
				}
			}
			return false, nil
		})
		if named != nil {
			t.Errorf("the chart's pod logged %q, which does not name %s", strings.TrimSpace(out), bad.path)
		}
	})

	t.Run("TT4 readiness stays true with every external source down", func(t *testing.T) {
		waitRolledOut(t, toolsService)
		tools.reconnect(t)
		for _, d := range []string{mcpMock, mcpMockTLS} {
			if _, err := kubectlE("-n", systemNamespace, "scale", "deploy/"+d, "--replicas=0"); err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _, _ = kubectlE("-n", systemNamespace, "scale", "deploy/"+d, "--replicas=1") })
		}
		waitFor(t, 2*time.Minute, "the mock pods to be gone", func() bool {
			var pods corev1.PodList
			_ = admin.List(ctx, &pods, client.InNamespace(systemNamespace), client.MatchingLabels{"app.kubernetes.io/name": mcpMock})
			return len(pods.Items) == 0
		})
		stays(t, "the running kaddie-tools pod to stay ready", 20*time.Second, func() bool { return podNamedReady(tools.pod) })

		// A pod that starts with every source down becomes ready too.
		old := tools.pod
		deleteIfPresent(t, &corev1.Pod{ObjectMeta: metav1.ObjectMeta{Name: old, Namespace: systemNamespace}})
		waitFor(t, 3*time.Minute, "a new ready kaddie-tools pod", func() bool {
			p := runningOrAnyToolsPod(t)
			return p != old && p != "" && podNamedReady(p)
		})
		tools.reconnect(t)
		c := tools.catalog(t)
		if r := unavailableReason(c, "mock", ""); r != api.AvailUnreachable {
			t.Errorf("the mcp source with its server down is listed %q, want %s", r, api.AvailUnreachable)
		}
		if _, e := tools.call(t, "api__status", map[string]any{}); e == nil {
			t.Error("a call to an http source whose server is down succeeded")
		}
	})
}

type configCase struct {
	name, path string
	// source is the name the catalog lists the misconfigured source under.
	source string
	edit   func(cfg map[string]any)
}

// sourceCases are TT5's five mistakes and TT19's request mistakes, as edits
// of the api source in the live config.yaml, where it is sources[1].
func sourceCases(t *testing.T) []configCase {
	api := func(cfg map[string]any) map[string]any { return configSource(t, cfg, "api") }
	echo := func(cfg map[string]any) map[string]any { return api(cfg)["tools"].([]any)[0].(map[string]any) }
	addTools := func(cfg map[string]any, tools ...map[string]any) {
		for _, tl := range tools {
			api(cfg)["tools"] = append(api(cfg)["tools"].([]any), tl)
		}
	}
	tool := func(name string) map[string]any {
		return map[string]any{"name": name, "description": "A tool added by hand to break a rule.", "request": map[string]any{"path": "/status"}}
	}
	n := len(sourcesToolsOf(t, "api"))
	return []configCase{
		{"a bad source name", "sources[1].name", "Bad_Name", func(cfg map[string]any) { api(cfg)["name"] = "Bad_Name" }},
		{"two equal wire names", fmt.Sprintf("sources[1].tools[%d].name", n+1), "api", func(cfg map[string]any) { addTools(cfg, tool("a.b"), tool("a/b")) }},
		{"a wire name over 64 characters", fmt.Sprintf("sources[1].tools[%d].name", n), "api", func(cfg map[string]any) { addTools(cfg, tool(strings.Repeat("w", 60))) }},
		{"an http:// URL to a host outside the cluster", "sources[1].url", "api", func(cfg map[string]any) { api(cfg)["url"] = "http://catalog.example.com/api" }},
		{"an http placeholder with no parameter", "sources[1].tools[0].request.pathParams", "api", func(cfg map[string]any) {
			echo(cfg)["request"].(map[string]any)["path"] = "/echo/{item}/{missing}"
		}},
		{"an unused input", "sources[1].tools[0].inputs.unused", "api", func(cfg map[string]any) {
			echo(cfg)["inputs"].(map[string]any)["unused"] = map[string]any{"type": "string"}
		}},
		{"an undeclared reference", "sources[1].tools[0].request.queryParams.extra.input", "api", func(cfg map[string]any) {
			echo(cfg)["request"].(map[string]any)["queryParams"].(map[string]any)["extra"] = map[string]any{"input": "nope"}
		}},
	}
}

// fileCases are errors outside the sources: the whole file is refused.
func fileCases() []configCase {
	return []configCase{
		{"sources that aren't a list", "sources", "", func(cfg map[string]any) { cfg["sources"] = map[string]any{"api": cfg["sources"]} }},
		{"a negative proposal expiry", "proposals.expirySeconds", "", func(cfg map[string]any) { cfg["proposals"] = map[string]any{"expirySeconds": -1} }},
	}
}

// sourcesToolsOf is the tools list of a source in the live config.yaml.
func sourcesToolsOf(t *testing.T, source string) []any {
	t.Helper()
	var tools []any
	editless := toolsConfigMap(t).Data["config.yaml"]
	applyEdit(t, editless, func(cfg map[string]any) { tools = configSource(t, cfg, source)["tools"].([]any) })
	return tools
}

func applyEdit(t *testing.T, text string, edit func(map[string]any)) string {
	t.Helper()
	var cfg map[string]any
	if err := yaml.Unmarshal([]byte(text), &cfg); err != nil {
		t.Fatal(err)
	}
	edit(cfg)
	out, err := yaml.Marshal(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return string(out)
}

// overriddenMCPTools are the mcp tools the fixture config overlays.
var overriddenMCPTools = map[string]bool{"mock.search_logs": true, "mock.get_dashboard": true, "mock.run_report": true}

// checkLogLinesMatchCatalog checks TT18: in lines, the last line about each
// source and each tool agrees with the catalog. With sources, only those
// sources and their tools are checked, so lines can be one re-list's.
func checkLogLinesMatchCatalog(t *testing.T, lines []logLine, c api.Catalog, sources ...string) {
	t.Helper()
	checked := func(src string) bool { return len(sources) == 0 || slices.Contains(sources, src) }
	sourceLine := map[string]logLine{}
	toolLine := map[string]logLine{} // by display name
	for _, l := range lines {
		switch l.str("msg") {
		case "source ready", "source unavailable":
			sourceLine[l.str("source")] = l
		case "tool available", "tool overridden", "tool unavailable":
			toolLine[l.str("tool")] = l
		}
	}
	unavailableSource := map[string]string{}
	for _, u := range c.Unavailable {
		if !checked(u.Source) {
			continue
		}
		if u.Tool == "" {
			unavailableSource[u.Source] = u.Reason
			continue
		}
		l := toolLine[u.Source+"."+u.Tool]
		if l.str("msg") != "tool unavailable" || l.str("reason") != u.Reason {
			t.Errorf("tool %s.%s is unavailable %s, and its last line is %v", u.Source, u.Tool, u.Reason, l)
		}
	}
	for _, src := range configuredSources(t) {
		if !checked(src) {
			continue
		}
		l, ok := sourceLine[src]
		switch reason := unavailableSource[src]; {
		case !ok:
			t.Errorf("no source line for %s", src)
		case reason != "" && (l.str("msg") != "source unavailable" || l.str("reason") != reason):
			t.Errorf("source %s is unavailable %s, and its last line is %v", src, reason, l)
		case reason == "" && l.str("msg") != "source ready":
			t.Errorf("source %s is served, and its last line is %v", src, l)
		}
	}
	for _, d := range c.Tools {
		if d.Source == "" || !checked(d.Source) {
			continue
		}
		l := toolLine[d.DisplayName]
		if l.str("msg") != "tool available" || l.str("wire") != d.WireName || !strings.HasPrefix(l.str("definitionHash"), "sha256:") {
			t.Errorf("http tool %s (%s) is served, and its last line is %v", d.DisplayName, d.WireName, l)
		}
	}
	for _, d := range c.Deferred {
		if !checked(d.Source) {
			continue
		}
		l, logged := toolLine[d.DisplayName]
		if overriddenMCPTools[d.DisplayName] != (logged && l.str("msg") == "tool overridden") {
			t.Errorf("deferred tool %s (overridden %v) has the line %v", d.DisplayName, overriddenMCPTools[d.DisplayName], l)
		}
		if logged && l.str("wire") != d.WireName {
			t.Errorf("tool %s is served as %s but logged as %s", d.DisplayName, d.WireName, l.str("wire"))
		}
	}
	if !checked("mock") {
		return
	}
	if l := sourceLine["mock"]; unavailableSource["mock"] == "" {
		if got, ok := l["indexed"].(float64); !ok || int(got) != len(c.Deferred) {
			t.Errorf("the mcp source's line says %v tools indexed; the catalog defers %d", l["indexed"], len(c.Deferred))
		}
	}
	if l := toolLine["mock.search_logs"]; !strings.Contains(l.str("params"), "query string<=100 (overlay)") {
		t.Errorf("the overridden tool's params are %q, want its tightened query", l.str("params"))
	}
}

func configuredSources(t *testing.T) []string {
	t.Helper()
	var names []string
	applyEdit(t, toolsConfigMap(t).Data["config.yaml"], func(cfg map[string]any) {
		for _, s := range cfg["sources"].([]any) {
			names = append(names, s.(map[string]any)["name"].(string))
		}
	})
	return names
}

// relistLines waits for the lines a re-list of the mcp source logs after
// since: its source line and a fresh line for each overridden tool it serves.
func relistLines(t *testing.T, tools *toolsAPI, since time.Time) []logLine {
	t.Helper()
	var fresh []logLine
	waitFor(t, time.Minute, "the re-listed mcp source's lines", func() bool {
		fresh = fresh[:0]
		for _, l := range tools.logs(t) {
			if ts, err := time.Parse(time.RFC3339Nano, l.str("ts")); err == nil && !ts.Before(since) {
				fresh = append(fresh, l)
			}
		}
		want := 0
		for _, d := range tools.catalog(t).Deferred {
			if overriddenMCPTools[d.DisplayName] {
				want++
			}
		}
		got := 0
		for _, l := range fresh {
			if l.str("msg") == "tool overridden" && strings.HasPrefix(l.str("tool"), "mock.") {
				got++
			}
		}
		return countMsg(fresh, "source ready", "mock") > 0 && got >= want
	})
	return fresh
}

func countMsg(lines []logLine, msg, source string) int {
	n := 0
	for _, l := range lines {
		if l.str("msg") == msg && l.str("source") == source {
			n++
		}
	}
	return n
}

// lastAuthorization is the Authorization header of the last request the mock
// received under path prefix.
func lastAuthorization(t *testing.T, c *mcp.Client, prefix string) string {
	t.Helper()
	reqs := requestsUnder(mcpRequests(t, c), prefix)
	if len(reqs) == 0 {
		return ""
	}
	return reqs[len(reqs)-1].Header.Get("Authorization")
}

func basicAuth(user, pass string) string {
	return "Basic " + base64.StdEncoding.EncodeToString([]byte(user+":"+pass))
}

// assertNoRestart fails if the kaddie-tools pod was replaced or restarted.
func assertNoRestart(t *testing.T, pod string) {
	t.Helper()
	p := &corev1.Pod{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: pod}, p); err != nil {
		t.Fatalf("the kaddie-tools pod %s is gone: %v", pod, err)
	}
	for _, cs := range p.Status.ContainerStatuses {
		if cs.RestartCount != 0 {
			t.Errorf("container %s restarted %d times", cs.Name, cs.RestartCount)
		}
	}
}

func podNamedReady(name string) bool {
	p := &corev1.Pod{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: systemNamespace, Name: name}, p); err != nil {
		return false
	}
	return podReady(*p)
}

// runningOrAnyToolsPod is the newest kaddie-tools pod that isn't being
// deleted, ready or not.
func runningOrAnyToolsPod(t *testing.T) string {
	t.Helper()
	var pods corev1.PodList
	if err := admin.List(ctx, &pods, client.InNamespace(systemNamespace), client.MatchingLabels{"app.kubernetes.io/name": toolsService}); err != nil {
		t.Fatal(err)
	}
	var newest corev1.Pod
	for _, p := range pods.Items {
		if p.DeletionTimestamp == nil && p.CreationTimestamp.After(newest.CreationTimestamp.Time) {
			newest = p
		}
	}
	return newest.Name
}

func exitCode(t *testing.T, pod *corev1.Pod) int32 {
	t.Helper()
	p := &corev1.Pod{}
	if err := admin.Get(ctx, client.ObjectKeyFromObject(pod), p); err != nil {
		t.Fatal(err)
	}
	for _, cs := range p.Status.ContainerStatuses {
		if cs.State.Terminated != nil {
			return cs.State.Terminated.ExitCode
		}
	}
	return -1
}

// containerPID is the host PID of the one running container named name.
func containerPID(t *testing.T, name string) string {
	t.Helper()
	var id string
	err := wait.PollUntilContextTimeout(ctx, time.Second, time.Minute, true, func(context.Context) (bool, error) {
		id = strings.TrimSpace(nodeExec(t, "crictl", "ps", "--name", "^"+name+"$", "--state", "running", "-q"))
		return id != "" && !strings.Contains(id, "\n"), nil
	})
	if err != nil {
		t.Fatalf("crictl found containers %q named %s, want exactly one", id, name)
	}
	return strings.TrimSpace(nodeExec(t, "crictl", "inspect", "-o", "go-template", "--template", "{{.info.pid}}", id))
}
