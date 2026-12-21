//go:build e2e

package e2e

import (
	"encoding/json"
	"fmt"
	"net/url"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// TestTT9_TT12_TT13_TT14_TT15_TT19_HT23_T51_EgressLimitsAndHTTPSourcesOnKind
// calls the http sources of the stack straight through kaddie-tools' API, as
// the agent's client would, while the node's connection tracker records every
// connection the kaddie-tools pod opens: requests built as §7.3 says against
// the mock HTTP API and the docs/tools.md Prometheus example against a real
// Prometheus (TT19), hostile parameter values (TT15), redirects (TT12),
// limits (TT9), names that resolve to loopback and metadata addresses
// (TT13), proxy variables on the pod (TT14), and in the end that nothing
// left the pod except to the configured sources (HT23, T51).
func TestTT9_TT12_TT13_TT14_TT15_TT19_HT23_T51_EgressLimitsAndHTTPSourcesOnKind(t *testing.T) {
	st := installSourcesStack(t, sourcesOptions{prometheus: true})
	tools := st.tools
	dst := egressTargets(t)
	pod := runningPod(t, toolsService)
	watch := watchEgress(t, pod.Status.PodIP)

	t.Run("TT19 http requests and responses are as §7.3 says", func(t *testing.T) {
		res := tools.mustCall(t, "api__echo", map[string]any{"item": "svc-1", "q": "rate", "tags": []string{"a", "b"}, "match": `up{job="x"}`})
		e := decodeEcho(t, res.Content)
		if e.Method != "GET" || e.RawPath != "/api/echo/svc-1" {
			t.Errorf("the mock saw %s %s, want GET /api/echo/svc-1", e.Method, e.RawPath)
		}
		q, _ := url.ParseQuery(e.Query)
		want := url.Values{"q": {"rate"}, "tag": {"a", "b"}, "match[]": {`up{job="x"}`}, "env": {"prod"}, "view": {"owners"}}
		if fmt.Sprint(q) != fmt.Sprint(want) {
			t.Errorf("query %q = %v, want %v (opt absent, env's default, view's constant, tags repeated, match as match[])", e.Query, q, want)
		}
		if got := e.Header.Get("Accept"); got != "application/json, text/plain;q=0.5" {
			t.Errorf("Accept = %q", got)
		}
		if q := echoQuery(t, tools, map[string]any{"item": "x", "env": "staging", "opt": "o"}); q.Get("env") != "staging" || q.Get("opt") != "o" {
			t.Errorf("given inputs are not sent as given: %v", q)
		}
		if e := decodeEcho(t, tools.mustCall(t, "api__echo_fixed", map[string]any{"item": "x"}).Content); e.RawPath != "/api/echo/a%20b%2Fc/x" {
			t.Errorf("a constant path segment came out as %s", e.RawPath)
		}

		if r := tools.mustCall(t, "api__status", map[string]any{}); r.Content != `{"status":"ok","checks":3}` || r.ContentType != "application/json" {
			t.Errorf("a JSON response = %q (%s), want the whole document", r.Content, r.ContentType)
		}
		if r := tools.mustCall(t, "api__text", map[string]any{}); r.Content != "mock banner: all systems nominal" || !strings.HasPrefix(r.ContentType, "text/plain") {
			t.Errorf("a text response = %q (%s)", r.Content, r.ContentType)
		}
		if _, e := tools.call(t, "api__binary", map[string]any{}); e == nil || e.Reason != api.ReasonUnsupportedContentType {
			t.Errorf("an octet-stream response: %v, want %s", e, api.ReasonUnsupportedContentType)
		}
		_, e5 := tools.call(t, "api__broken", map[string]any{})
		switch {
		case e5 == nil || e5.Reason != api.ReasonHTTPStatus:
			t.Errorf("a 503: %v, want %s", e5, api.ReasonHTTPStatus)
		case !strings.Contains(e5.Message, "503") || !strings.Contains(e5.Message, "backend exploded") || strings.Count(e5.Message, "x") > 1024 || !e5.Retryable:
			t.Errorf("a 503's error = %+v, want the code, the first 1 KiB of the body and retryable", e5)
		}
		_, e401 := tools.call(t, "api__denied", map[string]any{})
		if e401 == nil || e401.Reason != api.ReasonSourceAuthFailed || strings.Contains(e401.Message, "e2e-denied-body") {
			t.Errorf("a 401: %+v, want %s with no body", e401, api.ReasonSourceAuthFailed)
		}
	})

	t.Run("TT19 the docs/tools.md Prometheus example works against a real Prometheus", func(t *testing.T) {
		var series struct {
			Status string `json:"status"`
			Data   struct {
				ResultType string `json:"resultType"`
				Result     []struct {
					Metric map[string]string `json:"metric"`
					Value  []any             `json:"value"`
					Values [][]any           `json:"values"`
				} `json:"result"`
			} `json:"data"`
		}
		waitFor(t, 3*time.Minute, "Prometheus to answer up through the http source", func() bool {
			res, e := tools.call(t, "prometheus__query_metrics", map[string]any{"promqlExpr": `up{job="prometheus"}`})
			return e == nil && json.Unmarshal([]byte(res.Content), &series) == nil && len(series.Data.Result) == 1
		})
		if series.Status != "success" || series.Data.ResultType != "vector" || series.Data.Result[0].Metric["job"] != "prometheus" || fmt.Sprint(series.Data.Result[0].Value[1]) != "1" {
			t.Errorf("query_metrics = %+v", series)
		}
		var res api.CallResult
		waitFor(t, time.Minute, "a range query to return two points of up", func() bool {
			now := time.Now().UTC()
			res = tools.mustCall(t, "prometheus__query_metrics_range", map[string]any{
				"promqlExpr": "up", "start": now.Add(-time.Minute).Format(time.RFC3339), "end": now.Format(time.RFC3339), "step": "5s"})
			err := json.Unmarshal([]byte(res.Content), &series)
			return err == nil && series.Data.ResultType == "matrix" && len(series.Data.Result) == 1 && len(series.Data.Result[0].Values) >= 2
		})
		var labels struct {
			Status string   `json:"status"`
			Data   []string `json:"data"`
		}
		res = tools.mustCall(t, "prometheus__list_label_values", map[string]any{"label": "job"})
		if json.Unmarshal([]byte(res.Content), &labels) != nil || !slices.Contains(labels.Data, "prometheus") {
			t.Errorf("list_label_values job = %.300s", res.Content)
		}
		res = tools.mustCall(t, "prometheus__list_label_values", map[string]any{"label": "__name__", "match": `up{job="prometheus"}`})
		if json.Unmarshal([]byte(res.Content), &labels) != nil || !slices.Equal(labels.Data, []string{"up"}) {
			t.Errorf("list_label_values __name__ matching up = %.300s, want only up (match[] reached Prometheus)", res.Content)
		}
		if _, e := tools.call(t, "prometheus__query_metrics_range", map[string]any{"promqlExpr": "up", "start": "a", "end": "b", "step": "five"}); e == nil || e.Reason != api.ReasonInvalidArguments {
			t.Errorf("a step failing its pattern: %v, want InvalidArguments", e)
		}
	})

	t.Run("TT15 hostile parameter values never change the host, add a path segment or add a query key", func(t *testing.T) {
		for _, v := range []string{"a/b", "a/../b", "x@evil.example", "q?x=1", "frag#x", "%2F", "http://evil.example/x?y=1#z", "a b"} {
			e := decodeEcho(t, tools.mustCall(t, "api__echo", map[string]any{"item": v}).Content)
			seg, ok := strings.CutPrefix(e.RawPath, "/api/echo/")
			if got, err := url.PathUnescape(seg); !ok || strings.Contains(seg, "/") || err != nil || got != v {
				t.Errorf("path value %q reached the mock as %q", v, e.RawPath)
			}
			if q, _ := url.ParseQuery(e.Query); len(q) != 2 || q.Get("env") != "prod" || q.Get("view") != "owners" {
				t.Errorf("path value %q changed the query: %q", v, e.Query)
			}
			q := echoQuery(t, tools, map[string]any{"item": "x", "q": v})
			if len(q) != 3 || q.Get("q") != v {
				t.Errorf("query value %q reached the mock as %v", v, q)
			}
		}
		mcpReset(t, st.mcp)
		for _, v := range []string{".", ".."} {
			if _, e := tools.call(t, "api__echo", map[string]any{"item": v}); e == nil || e.Reason != api.ReasonInvalidArguments {
				t.Errorf("path value %q: %v, want InvalidArguments", v, e)
			}
		}
		if reqs := requestsUnder(mcpRequests(t, st.mcp), "/api/"); len(reqs) != 0 {
			t.Errorf("refused path values reached the mock: %v", reqs[0].Path)
		}
	})

	t.Run("TT12 same-origin redirects are followed up to 3, and a cross-origin one is refused before any connection", func(t *testing.T) {
		if e := decodeEcho(t, tools.mustCall(t, "api__hop3", map[string]any{}).Content); e.RawPath != "/api/echo/after-three-hops" {
			t.Errorf("after three same-origin redirects the mock echoed %s", e.RawPath)
		}
		if _, e := tools.call(t, "api__hop4", map[string]any{}); e == nil || e.Reason != api.ReasonRedirectRefused {
			t.Errorf("four redirects: %v, want %s", e, api.ReasonRedirectRefused)
		}
		mcpReset(t, st.mcp)
		if _, e := tools.call(t, "api__elsewhere", map[string]any{}); e == nil || e.Reason != api.ReasonRedirectRefused {
			t.Errorf("a cross-origin redirect: %v, want %s", e, api.ReasonRedirectRefused)
		}
		if reqs := requestsUnder(mcpRequests(t, st.mcp), "/api/echo/"); len(reqs) != 0 {
			t.Errorf("the redirect target was requested: %v", reqs[0].Path)
		}
		if hasDst(watch.snapshot(), dst.alt) {
			t.Errorf("the capture shows a connection to the redirect's host %s", dst.alt)
		}
	})

	t.Run("TT9 concurrency, rate, timeout and maxResponseBytes are enforced and counted", func(t *testing.T) {
		for i := range 3 {
			if _, e := tools.call(t, "rate__ping", map[string]any{}); e != nil {
				t.Fatalf("rate call %d: %v", i+1, e)
			}
		}
		_, e := tools.call(t, "rate__ping", map[string]any{})
		if e == nil || e.Reason != api.ReasonRateLimited {
			t.Fatalf("the 4th call in a minute at callsPerMinute 3: %v, want RateLimited", e)
		}
		if s, ok := e.Details["retryAfterSeconds"].(float64); !ok || s < 1 || s > 20 {
			t.Errorf("RateLimited details = %v, want retryAfterSeconds of 1..20", e.Details)
		}

		var wg sync.WaitGroup
		errs := make([]*api.Error, 2)
		took := make([]time.Duration, 2)
		for i := range 2 {
			wg.Add(1)
			go func() {
				defer wg.Done()
				if i == 1 {
					time.Sleep(500 * time.Millisecond)
				}
				start := time.Now()
				_, errs[i] = tools.call(t, "conc__hold", map[string]any{})
				took[i] = time.Since(start)
			}()
		}
		wg.Wait()
		if errs[0] != nil {
			t.Errorf("the call holding the one slot: %v", errs[0])
		}
		if errs[1] == nil || errs[1].Reason != api.ReasonRateLimited || took[1] < 1500*time.Millisecond || took[1] > 4*time.Second {
			t.Errorf("a second call at maxConcurrent 1: %v after %s, want RateLimited after waiting about 2 s", errs[1], took[1])
		}

		start := time.Now()
		if _, e := tools.call(t, "strict__slow", map[string]any{}); e == nil || e.Reason != api.ReasonTimeout || time.Since(start) > 5*time.Second {
			t.Errorf("a 6 s answer at timeout 2s: %v after %s, want Timeout", e, time.Since(start))
		}
		if _, e := tools.call(t, "strict__huge", map[string]any{}); e == nil || e.Reason != api.ReasonResponseTooLarge {
			t.Errorf("4 KiB at maxResponseBytes 2048: %v, want ResponseTooLarge", e)
		}
		for _, c := range []struct{ source, reason string }{
			{"rate", api.ReasonRateLimited}, {"conc", api.ReasonRateLimited}, {"strict", api.ReasonTimeout}, {"strict", api.ReasonResponseTooLarge},
		} {
			if got := tools.metric(t, "kaddie_tools_rejected_total", map[string]string{"source": c.source, "reason": c.reason}); got < 1 {
				t.Errorf("kaddie_tools_rejected_total{source=%q,reason=%q} = %v, want at least 1", c.source, c.reason, got)
			}
		}
	})

	t.Run("TT13 names that resolve or re-resolve to loopback or metadata addresses, and literal metadata addresses, are refused at dial time", func(t *testing.T) {
		mockIP := clusterIP(t, systemNamespace, mcpMock)
		setCoreDNSHosts(t, map[string]string{
			"rebind.e2e-dns.svc.cluster.local": mockIP,
			"meta.e2e-dns.svc.cluster.local":   "169.254.169.254",
			"meta6.e2e-dns.svc.cluster.local":  "fd00:ec2::254",
		})
		mcpReset(t, st.mcp)
		waitFor(t, time.Minute, "rebind.e2e-dns.svc to resolve to the mock", func() bool {
			_, e := tools.call(t, "rebind__ping", map[string]any{})
			return e == nil
		})
		if len(requestsUnder(mcpRequests(t, st.mcp), "/rebind/")) == 0 {
			t.Fatal("the rebind source's call did not reach the mock")
		}
		// A kernel booted with ipv6.disable=1 can't open an IPv6 socket, so
		// the dial fails before its address check runs: those two cases can
		// only show that nothing connected.
		ipv6 := kernelHasIPv6(t)
		refusedWires := []string{"dnsmeta__ping", "litmeta__ping"}
		wantLines := []string{"rebind 127.0.0.1:8080", "dnsmeta 169.254.169.254:80", "litmeta 169.254.169.254:443"}
		if ipv6 {
			refusedWires = append(refusedWires, "dnsmeta6__ping", "litmeta6__ping")
			wantLines = append(wantLines, "dnsmeta6 [fd00:ec2::254]:80", "litmeta6 [fd00:ec2::254]:443")
		} else {
			for _, wire := range []string{"dnsmeta6__ping", "litmeta6__ping"} {
				_, e := tools.call(t, wire, map[string]any{})
				t.Logf("this kernel has no IPv6, so %s can't reach its address check: %v", wire, e)
				if e == nil {
					t.Errorf("%s succeeded", wire)
				}
			}
		}
		before := tools.metric(t, "kaddie_tools_rejected_total", map[string]string{"reason": api.ReasonDestination})
		for _, wire := range refusedWires {
			if _, e := tools.call(t, wire, map[string]any{}); e == nil || e.Reason != api.ReasonDestination {
				t.Errorf("%s: %v, want %s", wire, e, api.ReasonDestination)
			}
		}

		setCoreDNSHosts(t, map[string]string{
			"rebind.e2e-dns.svc.cluster.local": "127.0.0.1",
			"meta.e2e-dns.svc.cluster.local":   "169.254.169.254",
			"meta6.e2e-dns.svc.cluster.local":  "fd00:ec2::254",
		})
		mcpReset(t, st.mcp)
		loopback := countLoopbackSYNs(t)
		var last *api.Error
		waitFor(t, time.Minute, "the re-resolved rebind source to be refused", func() bool {
			_, last = tools.call(t, "rebind__ping", map[string]any{})
			return last != nil && last.Reason == api.ReasonDestination
		})
		if after := tools.metric(t, "kaddie_tools_rejected_total", map[string]string{"reason": api.ReasonDestination}); after < before+float64(len(refusedWires)+1) {
			t.Errorf("kaddie_tools_rejected_total{reason=Destination} went from %v to %v, want at least %d more", before, after, len(refusedWires)+1)
		}
		refused := map[string]bool{}
		for _, l := range tools.logs(t) {
			if l.str("msg") == "destination refused" {
				refused[l.str("source")+" "+l.str("address")] = true
			}
		}
		for _, want := range wantLines {
			if !refused[want] {
				t.Errorf("no destination refused line for %s; logged %v", want, refused)
			}
		}
		for f := range watch.snapshot() {
			if f.dst == "169.254.169.254" || f.dst == "fd00:ec2::254" {
				t.Errorf("the capture shows a connection to %s", f)
			}
		}
		if n := loopback.syns(t); n != 0 {
			t.Errorf("kaddie-tools opened %d loopback connections while the rebind source resolved to 127.0.0.1", n)
		}
	})

	t.Run("HT22 HT23 T51 calls not in the catalog or with invalid parameters make no connection", func(t *testing.T) {
		for _, c := range []struct {
			wire, args, reason string
		}{
			{"guarded__absent", `{}`, api.ReasonUnknownTool},
			{"guarded__lookup", `{"name":"UPPER"}`, api.ReasonInvalidArguments},
			{"guarded__lookup", `{"name":"waytoolongname"}`, api.ReasonInvalidArguments},
			{"guarded__lookup", `{"name":"ok","extra":"x"}`, api.ReasonInvalidArguments},
			{"guarded__lookup", `{}`, api.ReasonInvalidArguments},
		} {
			if _, e := tools.call(t, c.wire, json.RawMessage(c.args)); e == nil || e.Reason != c.reason {
				t.Errorf("%s %s: %v, want %s", c.wire, c.args, e, c.reason)
			}
		}
		if hasDst(watch.snapshot(), dst.guard) {
			t.Fatal("a refused call connected to the guarded source's host")
		}
		tools.mustCall(t, "guarded__lookup", map[string]any{"name": "ok"})
		waitFor(t, 10*time.Second, "the capture to see the valid call's connection", func() bool { return hasDst(watch.snapshot(), dst.guard) })
	})

	t.Run("HT23 T51 nothing left kaddie-tools except to the configured sources", func(t *testing.T) {
		tools.mustCall(t, "mtls__status", map[string]any{})
		tools.mustCall(t, "basic__status", map[string]any{})
		seen := watch.stop(t, pod.Status.PodIP)
		dst.onlyTo(t, seen)
		for _, must := range []string{dst.mock, dst.tls, dst.prometheus, dst.guard} {
			if !hasDst(seen, must) {
				t.Errorf("the capture never saw a connection to configured source %s; saw %v", must, keys(seen))
			}
		}
	})

	t.Run("TT14 HTTP_PROXY and HTTPS_PROXY on the pod change nothing", func(t *testing.T) {
		proxy := mcpAltURL
		patch := fmt.Sprintf(`{"spec":{"template":{"spec":{"containers":[{"name":"kaddie-tools","env":[`+
			`{"name":"HTTP_PROXY","value":%q},{"name":"HTTPS_PROXY","value":%q},{"name":"http_proxy","value":%q},{"name":"https_proxy","value":%q}]}]}}}}`,
			proxy, proxy, proxy, proxy)
		if _, err := kubectlE("-n", systemNamespace, "patch", "deploy/"+toolsService, "--type=strategic", "-p", patch); err != nil {
			t.Fatal(err)
		}
		waitRolledOut(t, toolsService)
		tools.reconnect(t)
		p := runningPod(t, toolsService)
		if !slices.ContainsFunc(p.Spec.Containers[0].Env, func(e corev1.EnvVar) bool { return e.Name == "HTTPS_PROXY" }) {
			t.Fatal("the new pod has no HTTPS_PROXY")
		}
		w := watchEgress(t, p.Status.PodIP)
		mcpReset(t, st.mcp)
		tools.mustCall(t, "api__status", map[string]any{})
		tools.mustCall(t, "mtls__status", map[string]any{})
		tools.mustCall(t, "prometheus__query_metrics", map[string]any{"promqlExpr": "up"})
		seen := w.stop(t, p.Status.PodIP)
		dst.onlyTo(t, seen)
		for _, must := range []string{dst.mock, dst.tls, dst.prometheus} {
			if !hasDst(seen, must) {
				t.Errorf("with proxy variables set, kaddie-tools never connected to %s directly; saw %v", must, keys(seen))
			}
		}
		for _, r := range mcpRequests(t, st.mcp) {
			if r.Method == "CONNECT" || strings.HasPrefix(r.Path, "http") {
				t.Errorf("the mock received a proxy request %s %s", r.Method, r.Path)
			}
		}
	})

	t.Run("TT9 limits are per replica", func(t *testing.T) {
		if _, err := kubectlE("-n", systemNamespace, "scale", "deploy/"+toolsService, "--replicas=2"); err != nil {
			t.Fatal(err)
		}
		waitRolledOut(t, toolsService)
		var pods corev1.PodList
		if err := admin.List(ctx, &pods, client.InNamespace(systemNamespace), client.MatchingLabels{"app.kubernetes.io/name": toolsService}); err != nil {
			t.Fatal(err)
		}
		var replicas []*toolsAPI
		for _, p := range pods.Items {
			if p.DeletionTimestamp == nil && p.Status.Phase == corev1.PodRunning {
				replicas = append(replicas, newToolsAPIFor(t, st.caPEM, p.Name))
			}
		}
		if len(replicas) != 2 {
			t.Fatalf("%d running kaddie-tools pods, want 2", len(replicas))
		}
		a, b := replicas[0], replicas[1]
		limited := func(r *toolsAPI) float64 {
			return r.metric(t, "kaddie_tools_rejected_total", map[string]string{"source": "rate", "reason": api.ReasonRateLimited})
		}
		aBefore, bBefore := limited(a), limited(b)
		exhaust := func(r *toolsAPI) {
			for {
				if _, e := r.call(t, "rate__ping", map[string]any{}); e != nil {
					if e.Reason != api.ReasonRateLimited {
						t.Fatalf("rate__ping on %s: %v", r.pod, e)
					}
					return
				}
			}
		}
		exhaust(a)
		for i := range 3 {
			if _, e := b.call(t, "rate__ping", map[string]any{}); e != nil {
				t.Fatalf("call %d on the other replica after the first ran out: %v", i+1, e)
			}
		}
		if limited(a) <= aBefore || limited(b) != bBefore {
			t.Errorf("RateLimited counts: %s %v -> %v, %s %v -> %v; want only the first to count", a.pod, aBefore, limited(a), b.pod, bBefore, limited(b))
		}
	})
}

// egressDst are the ClusterIPs a kaddie-tools capture may and may not show.
type egressDst struct {
	api, dns, mock, alt, guard, tls, prometheus string
}

func egressTargets(t *testing.T) egressDst {
	t.Helper()
	d := egressDst{
		api: clusterIP(t, "default", "kubernetes"), dns: clusterIP(t, "kube-system", "kube-dns"),
		mock: clusterIP(t, systemNamespace, mcpMock), alt: clusterIP(t, systemNamespace, mcpMockAlt),
		guard: clusterIP(t, systemNamespace, mcpMockGuard), tls: clusterIP(t, systemNamespace, mcpMockTLS),
	}
	svc := &corev1.Service{}
	if admin.Get(ctx, client.ObjectKey{Namespace: promNamespace, Name: promName}, svc) == nil {
		d.prometheus = svc.Spec.ClusterIP
	}
	return d
}

// onlyTo fails on any connection to something other than the kube-apiserver,
// cluster DNS and the configured sources' Services on their ports.
func (d egressDst) onlyTo(t *testing.T, seen map[flow]bool) {
	t.Helper()
	allowed := map[string]string{
		d.api + ":443": "kube-apiserver", d.dns + ":53": "DNS",
		d.mock + fmt.Sprintf(":%d", mcpPort): "mock", d.guard + fmt.Sprintf(":%d", mcpPort): "guarded source",
		d.tls + fmt.Sprintf(":%d", mcpTLSPort): "mTLS source",
	}
	if d.prometheus != "" {
		allowed[d.prometheus+":9090"] = "prometheus"
	}
	for f := range seen {
		if allowed[f.dst+":"+f.port] == "" {
			t.Errorf("kaddie-tools connected to %s, which is no configured source (the alt host is %s)", f, d.alt)
		}
	}
}

// snapshot is what the watch has recorded so far.
func (w *egressWatch) snapshot() map[flow]bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	out := make(map[flow]bool, len(w.seen))
	for f := range w.seen {
		out[f] = true
	}
	return out
}

func echoQuery(t *testing.T, tools *toolsAPI, args map[string]any) url.Values {
	t.Helper()
	q, err := url.ParseQuery(decodeEcho(t, tools.mustCall(t, "api__echo", args).Content).Query)
	if err != nil {
		t.Fatal(err)
	}
	return q
}

// setCoreDNSHosts makes cluster DNS answer names from a hosts block, ahead of
// the kubernetes plugin, with a 1 s TTL, and restarts CoreDNS so the change
// is in force when it returns. The original Corefile comes back when the test
// ends.
func setCoreDNSHosts(t *testing.T, hosts map[string]string) {
	t.Helper()
	cm := &corev1.ConfigMap{}
	if err := admin.Get(ctx, client.ObjectKey{Namespace: "kube-system", Name: "coredns"}, cm); err != nil {
		t.Fatal(err)
	}
	const begin, end = "    # e2e hosts begin\n", "    # e2e hosts end\n"
	core := cm.Data["Corefile"]
	if i, j := strings.Index(core, begin), strings.Index(core, end); i >= 0 && j > i {
		core = core[:i] + core[j+len(end):]
	} else {
		original := core
		t.Cleanup(func() {
			c := &corev1.ConfigMap{}
			if err := admin.Get(ctx, client.ObjectKey{Namespace: "kube-system", Name: "coredns"}, c); err != nil {
				t.Error(err)
				return
			}
			c.Data["Corefile"] = original
			if err := admin.Update(ctx, c); err != nil {
				t.Error(err)
			}
			restartCoreDNS(t)
		})
	}
	var block strings.Builder
	block.WriteString(begin + "    hosts {\n       ttl 1\n")
	names := make([]string, 0, len(hosts))
	for n := range hosts {
		names = append(names, n)
	}
	slices.Sort(names)
	for _, n := range names {
		block.WriteString("       " + hosts[n] + " " + n + "\n")
	}
	block.WriteString("       fallthrough\n    }\n" + end)
	at := strings.Index(core, "    ready\n")
	if at < 0 {
		t.Fatalf("the Corefile has no ready line:\n%s", core)
	}
	at += len("    ready\n")
	cm.Data["Corefile"] = core[:at] + block.String() + core[at:]
	if err := admin.Update(ctx, cm); err != nil {
		t.Fatal(err)
	}
	restartCoreDNS(t)
}

func restartCoreDNS(t *testing.T) {
	t.Helper()
	if _, err := kubectlE("-n", "kube-system", "rollout", "restart", "deploy/coredns"); err != nil {
		t.Fatal(err)
	}
	if _, err := kubectlE("-n", "kube-system", "rollout", "status", "deploy/coredns", "--timeout=3m"); err != nil {
		t.Fatal(err)
	}
}

// kernelHasIPv6 tells whether the node's kernel, which every pod shares, has
// IPv6.
func kernelHasIPv6(t *testing.T) bool {
	t.Helper()
	_, err := runCmd("docker", "exec", cluster+"-control-plane", "test", "-e", "/proc/net/if_inet6")
	return err == nil
}

// loopbackSYNs counts the TCP connections the kaddie-tools container opens to
// 127.0.0.0/8, with a counting rule in its network namespace. Loopback
// traffic never leaves that namespace, so the node's connection table can't
// see it, and the pod's own table is empty: no rule there needs conntrack.
type loopbackSYNs struct{ pid string }

const loopbackRule = "kaddie-e2e-loopback"

// countLoopbackSYNs installs the rule, proves it counts with a probe of its
// own, and returns a counter that starts after the probe.
func countLoopbackSYNs(t *testing.T) *loopbackSYNs {
	t.Helper()
	c := &loopbackSYNs{pid: containerPID(t, "kaddie-tools")}
	rule := []string{"OUTPUT", "-o", "lo", "-d", "127.0.0.0/8", "-p", "tcp", "--syn", "-m", "comment", "--comment", loopbackRule, "-j", "ACCEPT"}
	c.iptables(t, append([]string{"-I"}, rule...)...)
	t.Cleanup(func() {
		_, _ = runCmd("docker", append([]string{"exec", cluster + "-control-plane", "nsenter", "-t", c.pid, "-n", "iptables", "-w", "-D"}, rule...)...)
	})
	nodeExec(t, "sh", "-c", "nsenter -t "+c.pid+" -n curl -s -m 2 -o /dev/null http://127.0.0.1:1/ || true")
	if n := c.syns(t); n != 1 {
		t.Fatalf("the loopback rule counted %d connections for one probe; the check would prove nothing", n)
	}
	c.iptables(t, "-Z", "OUTPUT")
	return c
}

func (c *loopbackSYNs) iptables(t *testing.T, args ...string) string {
	t.Helper()
	return nodeExec(t, append([]string{"nsenter", "-t", c.pid, "-n", "iptables", "-w"}, args...)...)
}

func (c *loopbackSYNs) syns(t *testing.T) int {
	t.Helper()
	for _, line := range strings.Split(c.iptables(t, "-L", "OUTPUT", "-v", "-x", "-n"), "\n") {
		if f := strings.Fields(line); len(f) > 0 && strings.Contains(line, loopbackRule) {
			n, err := strconv.Atoi(f[0])
			if err != nil {
				t.Fatalf("the loopback rule's line %q", line)
			}
			return n
		}
	}
	t.Fatal("the loopback rule is gone")
	return 0
}
