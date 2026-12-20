package app

import (
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"k8s.io/client-go/kubernetes"
	"k8s.io/client-go/rest"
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
