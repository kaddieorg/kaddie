package app

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

// TT14: proxy variables on the pod change nothing, the API server client
// included; one that honoured them would send its requests to the proxy.
func TestTT14_TheKubeClientIgnoresProxyVariables(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusBadGateway)
	}))
	defer proxy.Close()
	for _, k := range []string{"HTTPS_PROXY", "https_proxy", "HTTP_PROXY", "http_proxy"} {
		t.Setenv(k, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")

	for _, host := range []string{"https://kube-apiserver.invalid", "http://kube-apiserver.invalid"} {
		kube, err := kubernetes.NewForConfig(kubeConfig(&rest.Config{Host: host, Timeout: 5 * time.Second}))
		if err != nil {
			t.Fatal(err)
		}
		if _, err := kube.Discovery().ServerVersion(); err == nil {
			t.Fatalf("%s answered", host)
		}
	}
	if n := proxied.Load(); n != 0 {
		t.Errorf("the API server client sent %d requests to the proxy", n)
	}
}

// The git tools find a repository in the SREConfig as it is at each call, and
// a credential in the mounted Secret.
func TestNew_GitToolsReadTheLiveSREConfig(t *testing.T) {
	var sreConfig atomic.Value
	sreConfig.Store("")
	apiServer := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		body := sreConfig.Load().(string)
		switch {
		case r.URL.Path == "/apis":
			_, _ = w.Write([]byte(`{"kind":"APIGroupList","apiVersion":"v1","groups":[{"name":"kaddie.org","versions":[{"groupVersion":"kaddie.org/v1alpha1","version":"v1alpha1"}],"preferredVersion":{"groupVersion":"kaddie.org/v1alpha1","version":"v1alpha1"}}]}`))
		case r.URL.Path == "/apis/kaddie.org/v1alpha1":
			_, _ = w.Write([]byte(`{"kind":"APIResourceList","apiVersion":"v1","groupVersion":"kaddie.org/v1alpha1","resources":[{"name":"sreconfigs","singularName":"sreconfig","namespaced":false,"kind":"SREConfig","verbs":["get"]},{"name":"sreproposals","singularName":"sreproposal","namespaced":true,"kind":"SREProposal","verbs":["get"]}]}`))
		case r.URL.Path == "/apis/kaddie.org/v1alpha1/sreconfigs/default" && body != "":
			_, _ = w.Write([]byte(body))
		default:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"kind":"Status","apiVersion":"v1","status":"Failure","reason":"NotFound","code":404}`))
		}
	}))
	defer apiServer.Close()

	creds := t.TempDir()
	a, err := New(Config{
		Rest: &rest.Config{Host: apiServer.URL}, Key: bytes.Repeat([]byte("k"), 40), Namespace: "kaddie-system",
		GitCredentialsDir: creds, GitCredentialsSecret: "my-git-credentials", GitCacheDir: t.TempDir(), GitCacheBytes: 1 << 20,
	})
	if err != nil {
		t.Fatal(err)
	}
	refusal := func() *api.Error {
		e, err := a.Sources.Store().Resolve("git__read_repo_file")
		if err != nil {
			t.Fatal(err)
		}
		_, err = e.Handle(context.Background(), catalog.Call{Args: json.RawMessage(`{"repository":"app","path":"a.txt"}`)})
		var refused *api.Error
		if !errors.As(err, &refused) {
			t.Fatalf("err = %v, want an api.Error", err)
		}
		return refused
	}
	if got := refusal().Reason; got != api.ReasonRepositoryNotRegistered {
		t.Errorf("with no SREConfig: %s", got)
	}
	sreConfig.Store(`{"apiVersion":"kaddie.org/v1alpha1","kind":"SREConfig","metadata":{"name":"default"},"spec":{"mode":"Enabled","repositories":[{"name":"app","url":"https://127.0.0.1:1/app.git","targetBranch":"main"}]}}`)
	if got := refusal(); got.Reason != api.ReasonNoGitCredential || !strings.Contains(got.Message, "the Secret my-git-credentials has no key 127.0.0.1") {
		t.Errorf("registered, no credential: %v", got)
	}
	if err := os.WriteFile(filepath.Join(creds, "127.0.0.1"), []byte("token"), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := refusal().Reason; got != api.ReasonDestination {
		t.Errorf("a loopback host: %s", got)
	}
	for _, tool := range []string{"list_repositories", "propose_repository"} {
		e, err := a.Sources.Store().Resolve(tool)
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(e.Def.Description, "the Secret my-git-credentials has") {
			t.Errorf("%s is described as %q", tool, e.Def.Description)
		}
	}
}
