package egress_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
)

func mustURL(t *testing.T, raw string) *url.URL {
	t.Helper()
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	return u
}

func caOf(srv *httptest.Server) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

// client is a test client for srv's origin. AllowLoopback is set because a
// test server listens on 127.0.0.1.
func client(t *testing.T, srv *httptest.Server, edit ...func(*egress.Config)) *egress.Client {
	t.Helper()
	cfg := egress.Config{URL: mustURL(t, srv.URL), ClusterDomain: "cluster.local", AllowLoopback: true}
	if srv.TLS != nil {
		cfg.CA = caOf(srv)
	}
	for _, e := range edit {
		e(&cfg)
	}
	c, err := egress.New(cfg)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func get(t *testing.T, c *egress.Client, raw string) (*http.Response, error) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	return c.Do(req)
}

// fetch sends a GET and reads the body: what came back and where it landed.
func fetch(t *testing.T, c *egress.Client, raw string) (body, path string, err error) {
	t.Helper()
	req, err := http.NewRequestWithContext(context.Background(), http.MethodGet, raw, nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := c.Do(req)
	if err != nil {
		return "", "", err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	return string(b), resp.Request.URL.Path, err
}

func reason(err error) string {
	var e *api.Error
	if errors.As(err, &e) {
		return e.Reason
	}
	return ""
}

func TestTT12_SameOriginRedirectsAreFollowedUpToThree(t *testing.T) {
	// /hopN redirects N times before /final.
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/final" {
			_, _ = io.WriteString(w, "ok")
			return
		}
		n := int(r.URL.Path[len("/hop")] - '0')
		next := "/final"
		if n > 1 {
			next = "/hop" + string(rune('0'+n-1))
		}
		http.Redirect(w, r, next, http.StatusFound)
	}))
	defer srv.Close()
	c := client(t, srv)

	body, path, err := fetch(t, c, srv.URL+"/hop3")
	if err != nil {
		t.Fatalf("three redirects: %v", err)
	}
	if body != "ok" || path != "/final" {
		t.Fatalf("landed on %s with %q", path, body)
	}
	if _, _, err := fetch(t, c, srv.URL+"/hop4"); reason(err) != api.ReasonRedirectRefused {
		t.Fatalf("four redirects: err = %v, want RedirectRefused", err)
	}
}

func TestTT12_CrossOriginRedirectIsRefusedBeforeAnyConnection(t *testing.T) {
	var otherConns atomic.Int32
	other := httptest.NewUnstartedServer(http.NotFoundHandler())
	other.Config.ConnState = func(net.Conn, http.ConnState) { otherConns.Add(1) }
	other.StartTLS()
	defer other.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, other.URL+"/steal", http.StatusFound)
	}))
	defer srv.Close()
	// The other server is on the same IP but another port: another origin.
	if _, _, err := fetch(t, client(t, srv), srv.URL+"/x"); reason(err) != api.ReasonRedirectRefused {
		t.Fatalf("err = %v, want RedirectRefused", err)
	}
	if n := otherConns.Load(); n != 0 {
		t.Errorf("the other origin saw %d connection events", n)
	}
}

func TestDo_RefusesARequestForAnotherOrigin(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer other.Close()
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	if _, _, err := fetch(t, client(t, srv), other.URL+"/x"); reason(err) != api.ReasonDestination {
		t.Fatalf("err = %v, want Destination", err)
	}
	if hits.Load() != 0 {
		t.Error("the other origin was reached")
	}
}

type refusals struct {
	mu    sync.Mutex
	addrs []string
}

func (r *refusals) record(_ context.Context, addr string) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addrs = append(r.addrs, addr)
}

func TestTT13_LoopbackAndMetadataAreRefusedAtDialTime(t *testing.T) {
	var hits atomic.Int32
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer srv.Close()
	_, port, _ := net.SplitHostPort(mustURL(t, srv.URL).Host)

	for _, target := range []string{
		"https://127.0.0.1:" + port, // a literal loopback address
		"https://localhost:" + port, // a hostname that resolves to loopback
		"https://169.254.169.254",   // a literal metadata address
		"https://[::ffff:127.0.0.1]:" + port,
	} {
		t.Run(target, func(t *testing.T) {
			var r refusals
			c, err := egress.New(egress.Config{URL: mustURL(t, target), ClusterDomain: "cluster.local", CA: caOf(srv), OnRefused: r.record})
			if err != nil {
				t.Fatal(err)
			}
			_, _, err = fetch(t, c, target+"/x")
			if reason(err) != api.ReasonDestination {
				t.Fatalf("err = %v, want Destination", err)
			}
			if len(r.addrs) != 1 || r.addrs[0] == "" {
				t.Errorf("OnRefused saw %v, want the refused address once", r.addrs)
			}
		})
	}
	if hits.Load() != 0 {
		t.Errorf("the server saw %d requests", hits.Load())
	}
}

func TestTT14_ProxyEnvironmentIsIgnored(t *testing.T) {
	var proxied atomic.Int32
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		proxied.Add(1)
		w.WriteHeader(http.StatusOK)
	}))
	defer proxy.Close()
	for _, k := range []string{"HTTP_PROXY", "HTTPS_PROXY", "http_proxy", "https_proxy"} {
		t.Setenv(k, proxy.URL)
	}
	t.Setenv("NO_PROXY", "")
	t.Setenv("no_proxy", "")
	// A proxy would be asked to CONNECT to the host without resolving it.
	// Without one the name doesn't resolve, and the proxy sees nothing.
	c, err := egress.New(egress.Config{URL: mustURL(t, "https://kaddie-egress-test.invalid"), AllowLoopback: true})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := fetch(t, c, "https://kaddie-egress-test.invalid/x"); err == nil {
		t.Fatal("a request to an unresolvable host succeeded")
	}
	if proxied.Load() != 0 {
		t.Errorf("the proxy saw %d requests", proxied.Load())
	}
}

func TestTT14_PlainHTTPOnlyToInClusterHosts(t *testing.T) {
	for raw, ok := range map[string]bool{
		"http://grafana-mcp.monitoring.svc:8000/mcp":          true,
		"http://grafana-mcp.monitoring.svc.cluster.local/mcp": true,
		"https://grafana.example.com/mcp":                     true,
		"http://grafana.example.com/mcp":                      false,
		"http://grafana-mcp.monitoring.svc.evil.example/mcp":  false,
		"http://svc/mcp":            false,
		"http://127.0.0.1:8080/mcp": false,
		"ftp://grafana-mcp.monitoring.svc.cluster.local/files": false,
	} {
		_, err := egress.New(egress.Config{URL: mustURL(t, raw), ClusterDomain: "cluster.local"})
		if (err == nil) != ok {
			t.Errorf("%s: err = %v, want accepted %v", raw, err, ok)
		}
	}
}

func TestTT9_ReadLimitedFailsOverMaxResponseBytes(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		_, _ = io.WriteString(w, strings.Repeat("x", 100))
	}))
	defer srv.Close()
	c := client(t, srv)
	resp, err := get(t, c, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if b, err := egress.ReadLimited(resp, 100); err != nil || len(b) != 100 {
		t.Fatalf("at the cap: %d bytes, %v", len(b), err)
	}
	resp2, err := get(t, c, srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	defer resp2.Body.Close()
	if _, err := egress.ReadLimited(resp2, 99); reason(err) != api.ReasonResponseTooLarge {
		t.Fatalf("over the cap: %v, want ResponseTooLarge", err)
	}
}

func TestTLS_TheSourceCAIsTrustedAndNothingElse(t *testing.T) {
	srv := httptest.NewTLSServer(http.NotFoundHandler())
	defer srv.Close()
	noCA := client(t, srv, func(c *egress.Config) { c.CA = nil })
	if _, _, err := fetch(t, noCA, srv.URL); err == nil {
		t.Error("a certificate from an unknown CA was accepted")
	}
	if _, _, err := fetch(t, client(t, srv), srv.URL); err != nil {
		t.Errorf("with the CA: %v", err)
	}
	_, err := egress.New(egress.Config{URL: mustURL(t, srv.URL), CA: []byte("not a PEM bundle"), AllowLoopback: true})
	if !errors.Is(err, egress.ErrCAInvalid) {
		t.Errorf("a bad CA bundle: %v, want ErrCAInvalid", err)
	}
}

func selfSigned(t *testing.T, cn string) tls.Certificate {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func TestTLS_ClientCertificateIsAskedForAtEachHandshake(t *testing.T) {
	first, second := selfSigned(t, "first"), selfSigned(t, "second")
	pool := x509.NewCertPool()
	for _, c := range []tls.Certificate{first, second} {
		leaf, err := x509.ParseCertificate(c.Certificate[0])
		if err != nil {
			t.Fatal(err)
		}
		pool.AddCert(leaf)
	}
	var mu sync.Mutex
	var seen []string
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(_ http.ResponseWriter, r *http.Request) {
		mu.Lock()
		defer mu.Unlock()
		seen = append(seen, r.TLS.PeerCertificates[0].Subject.CommonName)
	}))
	srv.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool, MinVersion: tls.VersionTLS12}
	srv.StartTLS()
	defer srv.Close()

	var current atomic.Pointer[tls.Certificate]
	current.Store(&first)
	c := client(t, srv, func(cfg *egress.Config) {
		cfg.ClientCert = func() (*tls.Certificate, error) { return current.Load(), nil }
	})
	if _, _, err := fetch(t, c, srv.URL); err != nil {
		t.Fatal(err)
	}
	current.Store(&second)
	c.CloseIdleConnections()
	if _, _, err := fetch(t, c, srv.URL); err != nil {
		t.Fatal(err)
	}
	if strings.Join(seen, ",") != "first,second" {
		t.Errorf("the server saw %v, want first then the rotated second", seen)
	}
}
