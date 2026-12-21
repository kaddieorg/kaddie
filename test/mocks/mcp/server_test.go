package mcp_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/json"
	"io"
	"math/big"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	mock "github.com/kaddieorg/kaddie/test/mocks/mcp"
)

type harness struct {
	t     *testing.T
	srv   *mock.Server
	api   *httptest.Server
	admin *mock.Client
}

func start(t *testing.T, cfg mock.Config) *harness {
	t.Helper()
	srv := mock.New(cfg)
	api := httptest.NewServer(srv.Handler())
	adm := httptest.NewServer(srv.Admin())
	t.Cleanup(func() { api.Close(); adm.Close() })
	return &harness{t: t, srv: srv, api: api, admin: &mock.Client{URL: adm.URL}}
}

// post sends body to the MCP endpoint and returns the answer's status,
// headers and body.
func (h *harness) post(session, body string) (int, http.Header, string) {
	h.t.Helper()
	req, _ := http.NewRequest(http.MethodPost, h.api.URL+"/mcp", strings.NewReader(body))
	req.Header.Set("Content-Type", "application/json")
	if session != "" {
		req.Header.Set("Mcp-Session-Id", session)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		h.t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, resp.Header, string(b)
}

func (h *harness) initialize() string {
	h.t.Helper()
	_, header, body := h.post("", `{"jsonrpc":"2.0","id":1,"method":"initialize","params":{"protocolVersion":"2025-03-26"}}`)
	if !strings.Contains(body, `"protocolVersion":"2025-03-26"`) {
		h.t.Fatalf("initialize answered %s", body)
	}
	return header.Get("Mcp-Session-Id")
}

func TestMock_MCPSessionPagingAndCalls(t *testing.T) {
	h := start(t, mock.Config{PageSize: 1, Tools: []mock.Tool{
		{Name: "a", Result: mock.Result{Text: []string{"ab"}, Repeat: 2}},
		{Name: "b", Result: mock.Result{EchoArguments: true, IsError: true}},
	}})
	sid := h.initialize()
	if sid == "" {
		t.Fatal("no session id")
	}
	if status, _, _ := h.post("", `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`); status != http.StatusBadRequest {
		t.Errorf("no session: %d", status)
	}
	_, _, page := h.post(sid, `{"jsonrpc":"2.0","id":2,"method":"tools/list"}`)
	if !strings.Contains(page, `"name":"a"`) || !strings.Contains(page, `"nextCursor":"1"`) {
		t.Errorf("first page %s", page)
	}
	_, _, page = h.post(sid, `{"jsonrpc":"2.0","id":3,"method":"tools/list","params":{"cursor":"1"}}`)
	if !strings.Contains(page, `"name":"b"`) || strings.Contains(page, "nextCursor") {
		t.Errorf("last page %s", page)
	}
	_, _, res := h.post(sid, `{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"a"}}`)
	if !strings.Contains(res, `"text":"abab"`) {
		t.Errorf("a answered %s", res)
	}
	_, _, res = h.post(sid, `{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"b","arguments":{"x":1}}}`)
	if !strings.Contains(res, `"text":"{\"x\":1}"`) || !strings.Contains(res, `"isError":true`) {
		t.Errorf("b answered %s", res)
	}
	if err := h.admin.ExpireSessions(context.Background()); err != nil {
		t.Fatal(err)
	}
	if status, _, _ := h.post(sid, `{"jsonrpc":"2.0","id":6,"method":"ping"}`); status != http.StatusNotFound {
		t.Errorf("expired session: %d", status)
	}
}

// An injected request with no stream open rides ahead of the next answer,
// which is then SSE; the client's answer is recorded.
func TestMock_InjectionAndRecording(t *testing.T) {
	h := start(t, mock.Config{Tools: []mock.Tool{{Name: "a"}}})
	ctx := context.Background()
	sid := h.initialize()
	if err := h.admin.Inject(ctx, "sampling/createMessage", json.RawMessage(`{"x":1}`)); err != nil {
		t.Fatal(err)
	}
	_, header, body := h.post(sid, `{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"a"}}`)
	if header.Get("Content-Type") != "text/event-stream" || !strings.Contains(body, `"method":"sampling/createMessage"`) || !strings.Contains(body, `"id":2`) {
		t.Errorf("answer %s: %s", header.Get("Content-Type"), body)
	}
	h.post(sid, `{"jsonrpc":"2.0","id":"srv-1","error":{"code":-32601,"message":"no"}}`)
	got, err := h.admin.Responses(ctx)
	if err != nil || len(got) != 1 || !strings.Contains(string(got[0]), "srv-1") {
		t.Errorf("responses %s, %v", got, err)
	}
	reqs, err := h.admin.Requests(ctx)
	if err != nil || len(reqs) != 3 || reqs[1].RPCMethod != "tools/call" || reqs[2].RPCMethod != "response" || reqs[1].Header.Get("Mcp-Session-Id") != sid {
		t.Errorf("requests %+v, %v", reqs, err)
	}
	if err := h.admin.Reset(ctx); err != nil {
		t.Fatal(err)
	}
	if reqs, _ := h.admin.Requests(ctx); len(reqs) != 0 {
		t.Errorf("after reset %+v", reqs)
	}
}

func TestMock_Auth(t *testing.T) {
	h := start(t, mock.Config{Auth: mock.Auth{Bearer: "t0k", Headers: map[string]string{"X-Key": "k"}}, Routes: []mock.Route{{Path: "/ok", Body: "fine"}}})
	for name, tc := range map[string]struct {
		headers map[string]string
		status  int
	}{
		"both":           {map[string]string{"Authorization": "Bearer t0k", "X-Key": "k"}, 200},
		"wrong token":    {map[string]string{"Authorization": "Bearer nope", "X-Key": "k"}, 401},
		"missing header": {map[string]string{"Authorization": "Bearer t0k"}, 401},
	} {
		req, _ := http.NewRequest(http.MethodGet, h.api.URL+"/ok", nil)
		for k, v := range tc.headers {
			req.Header.Set(k, v)
		}
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != tc.status {
			t.Errorf("%s: %d, want %d", name, resp.StatusCode, tc.status)
		}
	}
	cfg := h.srv.Config()
	cfg.Auth = mock.Auth{Basic: &mock.BasicAuth{Username: "u", Password: "p"}}
	if err := h.admin.SetConfig(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, h.api.URL+"/ok", nil)
	req.SetBasicAuth("u", "p")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 200 {
		t.Errorf("basic: %d", resp.StatusCode)
	}
}

func TestMock_MTLSClientCertificate(t *testing.T) {
	srv := mock.New(mock.Config{Auth: mock.Auth{ClientCN: "kaddie-tools"}, Routes: []mock.Route{{Path: "/ok", Body: "fine"}}})
	ts := httptest.NewUnstartedServer(srv.Handler())
	pool := x509.NewCertPool()
	good := clientCert(t, "kaddie-tools", pool)
	other := clientCert(t, "someone", pool)
	ts.TLS = &tls.Config{ClientAuth: tls.RequireAndVerifyClientCert, ClientCAs: pool, MinVersion: tls.VersionTLS12}
	ts.StartTLS()
	t.Cleanup(ts.Close)
	for cn, want := range map[string]int{"kaddie-tools": 200, "someone": 401} {
		cert := good
		if cn != "kaddie-tools" {
			cert = other
		}
		tr := ts.Client().Transport.(*http.Transport).Clone()
		tr.TLSClientConfig.Certificates = []tls.Certificate{cert}
		c := &http.Client{Transport: tr}
		resp, err := c.Get(ts.URL + "/ok")
		if err != nil {
			t.Fatal(err)
		}
		resp.Body.Close()
		if resp.StatusCode != want {
			t.Errorf("%s: %d, want %d", cn, resp.StatusCode, want)
		}
	}
	reqs := srv.Requests()
	if len(reqs) != 2 || (reqs[0].ClientCN != "kaddie-tools" && reqs[1].ClientCN != "kaddie-tools") {
		t.Errorf("recorded %+v", reqs)
	}
}

// The plain HTTP API: an echo shows the path as it arrived, encoding
// included; redirects and statuses are scripted.
func TestMock_HTTPRoutes(t *testing.T) {
	h := start(t, mock.Config{})
	err := h.admin.SetRoutes(context.Background(), []mock.Route{
		{Path: "/services/*", Echo: true},
		{Path: "/moved", Location: "/elsewhere", Status: 307},
		{Path: "/text", ContentType: "text/plain", Body: "ab", Repeat: 3},
	})
	if err != nil {
		t.Fatal(err)
	}
	req, _ := http.NewRequest(http.MethodGet, h.api.URL+"/services/a%2Fb?view=owners&x=1", nil)
	req.Header.Set("Authorization", "Bearer t0k")
	req.Header.Set("X-Api-Key", "k3y")
	req.Header.Set("Cookie", "c=1")
	req.Header.Set("Accept", "application/json")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	var echo mock.Echo
	if err := json.NewDecoder(resp.Body).Decode(&echo); err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if echo.RawPath != "/services/a%2Fb" || echo.Path != "/services/a/b" || echo.Query != "view=owners&x=1" {
		t.Errorf("echo %+v", echo)
	}
	// Credential headers stay out of the echo and in the request log.
	if echo.Header.Get("Accept") != "application/json" || echo.Header.Get("Authorization") != "" || echo.Header.Get("X-Api-Key") != "" || echo.Header.Get("Cookie") != "" {
		t.Errorf("echoed headers %v", echo.Header)
	}
	reqs, err := h.admin.Requests(context.Background())
	if err != nil || len(reqs) == 0 || reqs[len(reqs)-1].Header.Get("Authorization") != "Bearer t0k" || reqs[len(reqs)-1].Header.Get("X-Api-Key") != "k3y" {
		t.Errorf("the request log lost the credentials: %v %+v", err, reqs)
	}
	noFollow := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	resp, err = noFollow.Get(h.api.URL + "/moved")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 307 || resp.Header.Get("Location") != "/elsewhere" {
		t.Errorf("redirect %d %s", resp.StatusCode, resp.Header.Get("Location"))
	}
	resp, err = http.Get(h.api.URL + "/text")
	if err != nil {
		t.Fatal(err)
	}
	b, _ := io.ReadAll(resp.Body)
	resp.Body.Close()
	if string(b) != "ababab" || resp.Header.Get("Content-Type") != "text/plain" {
		t.Errorf("text %q %s", b, resp.Header.Get("Content-Type"))
	}
	resp, err = http.Get(h.api.URL + "/nothing")
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != 404 {
		t.Errorf("unrouted: %d", resp.StatusCode)
	}
}

func clientCert(t *testing.T, cn string, pool *x509.CertPool) tls.Certificate {
	t.Helper()
	k, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(time.Now().UnixNano()), Subject: pkix.Name{CommonName: cn},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageClientAuth}, KeyUsage: x509.KeyUsageDigitalSignature,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &k.PublicKey, k)
	if err != nil {
		t.Fatal(err)
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	pool.AddCert(leaf)
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: k, Leaf: leaf}
}
