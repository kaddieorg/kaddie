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
	"fmt"
	"io"
	"math/big"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"slices"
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
	mu       sync.Mutex
	addrs    []string
	returned []bool
}

func (r *refusals) record(_ context.Context, addr string, returned bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.addrs = append(r.addrs, addr)
	r.returned = append(r.returned, returned)
}

func (r *refusals) seen() ([]string, []bool) {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.addrs...), append([]bool(nil), r.returned...)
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
			// localhost can resolve to both ::1 and 127.0.0.1: each refused
			// address is reported once, and exactly one is the one Do returns.
			addrs, returned := r.seen()
			seen, nReturned := map[string]bool{}, 0
			for i, a := range addrs {
				if a == "" || seen[a] {
					t.Errorf("OnRefused saw %v, want each refused address once", addrs)
				}
				seen[a] = true
				if returned[i] {
					nReturned++
				}
			}
			if len(addrs) == 0 || nReturned != 1 {
				t.Errorf("OnRefused saw %v %v, want each refused address once and exactly one as the one Do returns", addrs, returned)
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

// Every address refused at dial time is reported once, also when the dial
// goes on to another address, and whatever error the request ends with.
func TestTT13_EveryDialRefusalIsReportedOnce(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) {}))
	defer srv.Close()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	_, closed, _ := net.SplitHostPort(l.Addr().String())
	_ = l.Close()

	for name, tc := range map[string]struct {
		port     string
		addrs    []string
		reason   string
		refused  []string
		returned []bool
	}{
		"an allowed address that refuses the connection, then a refused one": {closed, []string{"127.0.0.1", "169.254.169.254"}, "",
			[]string{"169.254.169.254:" + closed}, []bool{false}},
		"two refused addresses": {closed, []string{"169.254.169.254", "0.0.0.0"}, api.ReasonDestination,
			nil, []bool{true, false}},
	} {
		t.Run(name, func(t *testing.T) {
			var r refusals
			cfg := egress.Config{URL: mustURL(t, "https://two.example:"+tc.port), CA: caOf(srv), OnRefused: r.record, AllowLoopback: true}
			c, err := egress.New(egress.WithResolver(cfg, fakeDNS(tc.addrs...)))
			if err != nil {
				t.Fatal(err)
			}
			resp, err := get(t, c, "https://two.example:"+tc.port+"/x")
			if err == nil {
				resp.Body.Close()
			}
			if tc.reason != "" && reason(err) != tc.reason {
				t.Errorf("err = %v, want %s", err, tc.reason)
			}
			addrs, returned := r.seen()
			if tc.refused != nil && fmt.Sprint(addrs) != fmt.Sprint(tc.refused) {
				t.Errorf("OnRefused saw %v, want %v", addrs, tc.refused)
			}
			if len(returned) != len(tc.returned) || slices.Contains(returned, true) != slices.Contains(tc.returned, true) {
				t.Errorf("OnRefused saw %v returned %v, want %v", addrs, returned, tc.returned)
			}
		})
	}
}

// A refused address is reported even when the dial goes on to an allowed
// one and the request succeeds. The server listens on a non-loopback
// address of this host, so that loopback, refused here, sorts first.
func TestTT13_ARefusalBeforeAnAddressThatAnswersIsReported(t *testing.T) {
	var local string
	addrs, _ := net.InterfaceAddrs()
	for _, a := range addrs {
		if p, ok := a.(*net.IPNet); ok && p.IP.To4() != nil && !p.IP.IsLoopback() && !p.IP.IsLinkLocalUnicast() {
			local = p.IP.String()
			break
		}
	}
	if local == "" {
		t.Skip("this host has no non-loopback IPv4 address")
	}
	var hits atomic.Int32
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	l, err := net.Listen("tcp", net.JoinHostPort(local, "0"))
	if err != nil {
		t.Skipf("can't listen on %s: %v", local, err)
	}
	srv.Listener = l
	srv.StartTLS()
	defer srv.Close()
	_, port, _ := net.SplitHostPort(l.Addr().String())

	var r refusals
	target := "https://example.com:" + port
	cfg := egress.Config{URL: mustURL(t, target), CA: caOf(srv), OnRefused: r.record}
	c, err := egress.New(egress.WithResolver(cfg, fakeDNS("127.0.0.1", local)))
	if err != nil {
		t.Fatal(err)
	}
	resp, err := get(t, c, target+"/x")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if got, returned := r.seen(); fmt.Sprint(got, returned) != fmt.Sprint([]string{"127.0.0.1:" + port}, []bool{false}) {
		t.Errorf("OnRefused saw %v %v, want 127.0.0.1 once, not returned", got, returned)
	}
	if hits.Load() != 1 {
		t.Errorf("the server saw %d requests", hits.Load())
	}
}

func TestHTTPClient_AppliesTheClientsRules(t *testing.T) {
	var hits atomic.Int32
	other := httptest.NewTLSServer(http.HandlerFunc(func(http.ResponseWriter, *http.Request) { hits.Add(1) }))
	defer other.Close()
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/same":
			http.Redirect(w, r, "/landed", http.StatusFound)
		case "/cross":
			http.Redirect(w, r, other.URL, http.StatusFound)
		}
	}))
	defer srv.Close()
	hc := client(t, srv).HTTPClient(100)

	resp, err := hc.Get(srv.URL + "/same")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.Request.URL.Path != "/landed" {
		t.Errorf("the response names %s as its request, want /landed", resp.Request.URL)
	}
	for url, want := range map[string]string{
		srv.URL + "/cross": api.ReasonRedirectRefused,
		other.URL:          api.ReasonDestination,
	} {
		resp, err := hc.Get(url)
		if err == nil {
			resp.Body.Close()
		}
		if reason(err) != want {
			t.Errorf("%s: err = %v, want %s", url, err, want)
		}
	}
	if hits.Load() != 0 {
		t.Error("the other origin was reached")
	}

	var r refusals
	blocked := client(t, srv, func(c *egress.Config) { c.AllowLoopback, c.OnRefused = false, r.record })
	resp, err = blocked.HTTPClient(100).Get(srv.URL)
	if err == nil {
		resp.Body.Close()
	}
	if addrs, _ := r.seen(); reason(err) != api.ReasonDestination || len(addrs) != 1 {
		t.Errorf("a loopback address: err = %v with refusals %v, want Destination and one", err, addrs)
	}
}

func TestHTTPClient_LimitsBodies(t *testing.T) {
	const errorLimit = 64 << 10
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var status, size int
		_, _ = fmt.Sscanf(r.URL.Path, "/%d/%d", &status, &size)
		w.WriteHeader(status)
		_, _ = w.Write(make([]byte, size))
	}))
	defer srv.Close()
	for _, tc := range []struct {
		max          int64
		status, size int
		want         int
		reason       string
	}{
		{100, 200, 100, 100, ""},
		{100, 200, 101, 100, api.ReasonResponseTooLarge},
		{2 * errorLimit, 200, 2 * errorLimit, 2 * errorLimit, ""},
		{2 * errorLimit, 500, errorLimit + 1, errorLimit, api.ReasonResponseTooLarge},
	} {
		resp, err := client(t, srv).HTTPClient(tc.max).Get(fmt.Sprintf("%s/%d/%d", srv.URL, tc.status, tc.size))
		if err != nil {
			t.Fatal(err)
		}
		b, err := io.ReadAll(resp.Body)
		resp.Body.Close()
		if len(b) != tc.want || reason(err) != tc.reason {
			t.Errorf("%+v: read %d bytes, err = %v", tc, len(b), err)
		}
	}
}
