package proxy

import (
	"net/http"
	"net/url"
	"testing"
)

func classify(t *testing.T, method, target string, headers ...string) Decision {
	t.Helper()
	u, err := url.Parse(target)
	if err != nil {
		t.Fatal(err)
	}
	h := http.Header{}
	for i := 0; i+1 < len(headers); i += 2 {
		h.Add(headers[i], headers[i+1])
	}
	return Classify(Request{Method: method, Path: u.EscapedPath(), Query: u.Query(), Header: h})
}

func TestUT27_ClassifyAllowlistTable(t *testing.T) {
	const (
		kaddie = "/apis/kaddie.org/v1alpha1"
		rbac   = "/apis/rbac.authorization.k8s.io/v1"
	)
	rows := []struct {
		method, target string
		want           string
		allowed        bool
	}{
		{"GET", "/api", RuleDiscovery, true},
		{"GET", "/apis", RuleDiscovery, true},
		{"GET", "/api/v1", RuleDiscovery, true},
		{"GET", "/apis/apps", RuleDiscovery, true},
		{"GET", "/apis/apps/v1", RuleDiscovery, true},
		{"GET", "/openapi/v3", RuleDiscovery, true},
		{"GET", "/openapi/v3/apis/apps/v1", RuleDiscovery, true},
		{"POST", "/api", RefusedNotOnAllowlist, false},
		{"DELETE", "/apis/apps", RefusedNotOnAllowlist, false},
		{"GET", "/openapi/v2", RefusedPath, false},
		{"GET", "/version", RefusedPath, false},
		{"GET", "/healthz", RefusedPath, false},
		{"GET", "/metrics", RefusedPath, false},
		{"GET", "/logs/kube-apiserver.log", RefusedPath, false},
		{"GET", "/api/v2", RefusedPath, false},

		{"GET", kaddie + "/sreconfigs/default", RuleReadKaddie, true},
		{"GET", kaddie + "/sretriggers", RuleReadKaddie, true},
		{"GET", kaddie + "/sretriggers/t", RuleReadKaddie, true},
		{"GET", kaddie + "/sretriggers?watch=true&resourceVersion=1", RuleReadKaddie, true},
		{"GET", kaddie + "/namespaces/kaddie-system/sreproposals?limit=50&continue=x", RuleReadKaddie, true},
		{"GET", kaddie + "/namespaces/kaddie-system/sreproposals/p/status", RuleReadKaddie, true},
		{"GET", "/api/v1/namespaces", RuleRead, true},
		{"GET", "/api/v1/namespaces/default", RuleRead, true},
		{"GET", "/api/v1/namespaces/default/pods?watch=true", RuleRead, true},
		{"GET", "/api/v1/namespaces/default/pods/p", RuleRead, true},
		{"GET", "/api/v1/namespaces/default/pods/p/log?follow=true", RuleRead, true},
		{"GET", "/api/v1/nodes/n", RuleRead, true},
		{"GET", "/apis/apps/v1/deployments", RuleRead, true},
		{"GET", "/apis/apps/v1/namespaces/default/deployments/web/status", RuleRead, true},
		{"GET", "/apis/example.com/v1/widgets", RuleRead, true},
		{"GET", "/apis/example.com/v1/namespaces/a/widgets/w", RuleRead, true},
		{"GET", rbac + "/clusterroles/kaddie-agent-read", RuleRead, true},
		{"GET", "/api/v1/namespaces/default/secrets", RefusedSecrets, false},
		{"GET", "/api/v1/namespaces/default/secrets/s", RefusedSecrets, false},
		{"GET", "/api/v1/secrets", RefusedSecrets, false},
		{"GET", "/apis/example.com/v1/secrets", RefusedSecrets, false},
		{"GET", "/api/v1/namespaces/default/pods/p/exec", RefusedSubresource, false},
		{"GET", "/api/v1/namespaces/default/pods/p/attach", RefusedSubresource, false},
		{"GET", "/api/v1/namespaces/default/pods/p/portforward", RefusedSubresource, false},
		{"GET", "/api/v1/namespaces/default/pods/p/proxy", RefusedSubresource, false},
		{"GET", "/api/v1/nodes/n/proxy", RefusedSubresource, false},
		{"GET", "/api/v1/namespaces/default/services/s/proxy", RefusedSubresource, false},
		{"GET", "/api/v1/namespaces/default/pods/p/proxy/a/b", RefusedPath, false},
		{"GET", "/api/v1/namespaces/default/pods/p/ephemeralcontainers", RefusedNotOnAllowlist, false},
		{"GET", "/api/v1/namespaces/default/pods/p/log/extra", RefusedPath, false},
		{"GET", "/api/v1/namespaces/default/configmaps/c/log", RefusedNotOnAllowlist, false},
		{"GET", "/api/v1/proxy/namespaces/default/pods/p", RefusedPath, false},
		{"GET", "/api/v1/proxy/nodes/n", RefusedLegacy, false},
		{"GET", "/api/v1/watch/pods", RefusedLegacy, false},
		{"GET", "/api/v1/redirect/pods", RefusedLegacy, false},

		{"POST", "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews", RuleAccessReview, true},
		{"POST", "/apis/authorization.k8s.io/v1/selfsubjectrulesreviews", RuleAccessReview, true},
		{"POST", "/apis/authorization.k8s.io/v1/subjectaccessreviews", RefusedNotOnAllowlist, false},
		{"POST", "/apis/authorization.k8s.io/v1/namespaces/a/localsubjectaccessreviews", RefusedNotOnAllowlist, false},
		{"POST", "/apis/authentication.k8s.io/v1/tokenreviews", RefusedNotOnAllowlist, false},
		{"POST", "/apis/authentication.k8s.io/v1/selfsubjectreviews", RefusedNotOnAllowlist, false},

		{"POST", kaddie + "/sretriggers?dryRun=All", RuleDryRunEditor, true},
		{"PUT", kaddie + "/sretriggers/t?dryRun=All", RuleDryRunEditor, true},
		{"PATCH", kaddie + "/sretriggers/t?dryRun=All&fieldManager=kaddie-ui", RuleDryRunEditor, true},
		{"PATCH", kaddie + "/sreconfigs/default?dryRun=All&fieldManager=kaddie-ui", RuleDryRunEditor, true},
		{"DELETE", kaddie + "/sretriggers/t?dryRun=All", RuleDryRunEditor, true},
		{"PATCH", rbac + "/clusterroles/kaddie-agent-read?dryRun=All", RuleDryRunEditor, true},
		{"PATCH", "/apis/apps/v1/namespaces/a/deployments/d?dryRun=All", RefusedNotOnAllowlist, false},
		{"POST", "/api/v1/namespaces/a/pods?dryRun=All", RefusedNotOnAllowlist, false},
		{"PATCH", kaddie + "/sreconfigs/default?dryRun=Server", RefusedDryRun, false},
		{"PATCH", kaddie + "/sreconfigs/default?dryRun=", RefusedDryRun, false},
		{"PATCH", kaddie + "/sreconfigs/default?dryRun=All&dryRun=All", RefusedDryRun, false},
		{"POST", "/api/v1/namespaces/a/secrets?dryRun=All", RefusedSecrets, false},

		{"POST", kaddie + "/sretriggers", RuleWriteEditor, true},
		{"PUT", kaddie + "/sretriggers/t", RuleWriteEditor, true},
		{"PATCH", kaddie + "/sretriggers/t", RuleWriteEditor, true},
		{"DELETE", kaddie + "/sretriggers/t", RuleWriteEditor, true},
		{"POST", kaddie + "/sreconfigs", RuleWriteEditor, true},
		{"PATCH", kaddie + "/sreconfigs/default", RuleWriteEditor, true},
		{"PUT", rbac + "/clusterroles/kaddie-agent-read", RuleWriteEditor, true},
		{"PATCH", rbac + "/clusterroles/kaddie-agent-read", RuleWriteEditor, true},
		{"DELETE", rbac + "/clusterroles/kaddie-agent-read", RefusedNotOnAllowlist, false},
		{"POST", rbac + "/clusterroles", RefusedNotOnAllowlist, false},
		{"PATCH", rbac + "/clusterroles/cluster-admin", RefusedNotOnAllowlist, false},
		{"PATCH", rbac + "/roles/kaddie-agent-read", RefusedNotOnAllowlist, false},
		{"POST", rbac + "/clusterrolebindings", RefusedNotOnAllowlist, false},
		{"POST", kaddie + "/sretriggers/t", RefusedNotOnAllowlist, false},
		{"PUT", kaddie + "/sretriggers", RefusedNotOnAllowlist, false},
		{"PATCH", kaddie + "/sretriggers/t/status", RefusedNotOnAllowlist, false},
		{"PATCH", kaddie + "/namespaces/kaddie-system/sreproposals/p/status", RefusedNotOnAllowlist, false},
		{"PATCH", kaddie + "/namespaces/kaddie-system/sreproposals/p", RefusedNotOnAllowlist, false},
		{"DELETE", kaddie + "/namespaces/kaddie-system/sreproposals/p", RefusedNotOnAllowlist, false},
		{"POST", kaddie + "/namespaces/a/sretriggers", RefusedNotOnAllowlist, false},
		{"POST", "/apis/apps/v1/namespaces/a/deployments", RefusedNotOnAllowlist, false},
		{"PATCH", "/apis/apps/v1/namespaces/a/deployments/d/scale", RefusedNotOnAllowlist, false},
		{"POST", "/api/v1/namespaces", RefusedNotOnAllowlist, false},
		{"POST", "/api/v1/namespaces/a/serviceaccounts/s/token", RefusedNotOnAllowlist, false},
		{"POST", "/api/v1/namespaces/a/pods/p/eviction", RefusedNotOnAllowlist, false},
		{"POST", "/api/v1/namespaces/a/pods/p/exec", RefusedSubresource, false},
		{"POST", "/apis/admissionregistration.k8s.io/v1/validatingwebhookconfigurations", RefusedNotOnAllowlist, false},
		{"PATCH", "/apis/apiextensions.k8s.io/v1/customresourcedefinitions/x", RefusedNotOnAllowlist, false},
		{"POST", "/api/v1/namespaces/a/secrets", RefusedSecrets, false},
		{"PUT", "/api/v1/namespaces/a/secrets/s", RefusedSecrets, false},

		{"DELETE", "/api/v1/namespaces/a/pods", RefusedDeleteColl, false},
		{"DELETE", "/apis/apps/v1/deployments", RefusedDeleteColl, false},
		{"DELETE", kaddie + "/sretriggers", RefusedDeleteColl, false},
		{"DELETE", kaddie + "/sretriggers?dryRun=All", RefusedDeleteColl, false},
		{"DELETE", "/api/v1/namespaces", RefusedDeleteColl, false},

		{"HEAD", "/api/v1/namespaces", RefusedMethod, false},
		{"OPTIONS", "/api/v1/namespaces", RefusedMethod, false},
		{"TRACE", "/api/v1/namespaces", RefusedMethod, false},
		{"CONNECT", "/api/v1/namespaces", RefusedMethod, false},
		{"GET", "/api/v1/namespaces/a/pods/p%2Fexec", RefusedPath, false},
		{"GET", "/api/v1/namespaces/a/pods/p%2fexec", RefusedPath, false},
		{"GET", "/api/v1/namespaces/a/pods/%2e%2e", RefusedPath, false},
		{"GET", "/api/v1/namespaces/a/pods/..", RefusedPath, false},
		{"GET", "/api/v1/namespaces//pods", RefusedPath, false},
		{"GET", "/api/v1/namespaces/a/pods/", RefusedPath, false},
		{"GET", "/api/v1/namespaces/a/pods/%00", RefusedPath, false},
		{"GET", "/api/v1/namespaces/a/pods/%5Cexec", RefusedPath, false},
		{"GET", "/api/v1/namespaces/a/pods/%25", RefusedPath, false},
		{"GET", "", RefusedPath, false},
		{"GET", "/", RefusedPath, false},
		{"GET", "/api/v1/namespaces/a/pods/p/log/x/y/z", RefusedPath, false},
	}
	for _, r := range rows {
		t.Run(r.method+" "+r.target, func(t *testing.T) {
			got := classify(t, r.method, r.target)
			if got.Allowed != r.allowed || got.Rule != r.want {
				t.Errorf("= allowed %v by/for %q (%s), want allowed %v by/for %q", got.Allowed, got.Rule, got.Message, r.allowed, r.want)
			}
			if !got.Allowed && got.Message == "" {
				t.Error("a refusal has no message")
			}
		})
	}
}

func TestUT27_ImpersonateHeadersAreRefusedOnEveryRule(t *testing.T) {
	for _, h := range []string{"Impersonate-User", "impersonate-user", "IMPERSONATE-GROUP", "Impersonate-Uid", "Impersonate-Extra-Scopes", "Impersonate-Extra-"} {
		for _, req := range []struct{ method, target string }{
			{"GET", "/api/v1/namespaces"}, {"GET", "/api"}, {"POST", "/apis/authorization.k8s.io/v1/selfsubjectaccessreviews"},
			{"PATCH", "/apis/kaddie.org/v1alpha1/sreconfigs/default"},
		} {
			got := classify(t, req.method, req.target, h, "system:admin")
			if got.Allowed || got.Rule != RefusedImpersonate {
				t.Errorf("%s %s with %s = allowed %v %q, want refused ImpersonateHeader", req.method, req.target, h, got.Allowed, got.Rule)
			}
		}
	}
	if got := classify(t, "GET", "/api/v1/namespaces", "Accept", "application/json", "X-Impersonate", "x"); !got.Allowed {
		t.Errorf("an unrelated header refused the request: %+v", got)
	}
}

func TestUT27_TheForwardedPathIsExactlyTheClassifiedOne(t *testing.T) {
	got := classify(t, "GET", "/api/v1/namespaces/my-ns/pods/web-1/log")
	want := []string{"api", "v1", "namespaces", "my-ns", "pods", "web-1", "log"}
	if !got.Allowed || len(got.Target.Segments) != len(want) {
		t.Fatalf("%+v", got)
	}
	for i := range want {
		if got.Target.Segments[i] != want[i] {
			t.Errorf("segment %d = %q, want %q", i, got.Target.Segments[i], want[i])
		}
	}
	got = classify(t, "GET", "/apis/rbac.authorization.k8s.io/v1/clusterroles/system:aggregate-to-view")
	if !got.Allowed || got.Target.Name != "system:aggregate-to-view" {
		t.Errorf("a ClusterRole name with a colon: %+v", got)
	}
	if esc := escapeSegments(got.Target.Segments); esc != "apis/rbac.authorization.k8s.io/v1/clusterroles/system:aggregate-to-view" {
		t.Errorf("escaped path = %q", esc)
	}
}

func TestHopByHopHeadersIncludingConnectionTokensAreDropped(t *testing.T) {
	h := http.Header{}
	h.Set("Connection", "keep-alive, X-Secret-Hop")
	h.Set("X-Secret-Hop", "1")
	h.Set("Keep-Alive", "timeout=5")
	h.Set("Upgrade", "websocket")
	h.Set("Te", "trailers")
	h.Set("Trailer", "Expires")
	h.Set("Transfer-Encoding", "chunked")
	h.Set("Proxy-Authenticate", "Basic")
	h.Set("Content-Type", "application/json")
	dropHopByHop(h)
	if len(h) != 1 || h.Get("Content-Type") == "" {
		t.Errorf("headers after dropping = %v, want only Content-Type", h)
	}
}

func TestUT27_ABrokenEscapeIsRefused(t *testing.T) {
	got := Classify(Request{Method: "GET", Path: "/api/v1/namespaces/a/pods/%zz", Header: http.Header{}})
	if got.Allowed || got.Rule != RefusedPath {
		t.Errorf("= %+v", got)
	}
}
