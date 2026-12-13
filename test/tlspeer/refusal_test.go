// Package tlspeer checks that every in-cluster TLS client refuses a server
// whose certificate doesn't chain to kaddie-ca or doesn't name the Service it
// dialled (implementation plan T6.13). Each client is built as its component
// builds it, from the ca.crt file the chart mounts.
package tlspeer_test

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
	"log"
	"math/big"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/agent/sessions"
	"github.com/kaddieorg/kaddie/pkg/agent/tools"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/ui/upstream"
)

type ca struct {
	cert *x509.Certificate
	key  *ecdsa.PrivateKey
}

func newCA(t *testing.T, name string) *ca {
	t.Helper()
	key := newKey(t)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: name},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageCertSign, BasicConstraintsValid: true, IsCA: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	return &ca{cert: cert, key: key}
}

// caFile writes ca.crt as the chart mounts it from kaddie-ca.
func (c *ca) caFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "ca.crt")
	if err := os.WriteFile(path, pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: c.cert.Raw}), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

func (c *ca) serving(t *testing.T, dnsName string) tls.Certificate {
	t.Helper()
	key := newKey(t)
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(2), Subject: pkix.Name{CommonName: dnsName},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		KeyUsage: x509.KeyUsageDigitalSignature, ExtKeyUsage: []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		DNSNames: []string{dnsName},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, c.cert, &key.PublicKey, c.key)
	if err != nil {
		t.Fatal(err)
	}
	return tls.Certificate{Certificate: [][]byte{der}, PrivateKey: key}
}

func newKey(t *testing.T) *ecdsa.PrivateKey {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

// server answers every request with body and counts the requests that got
// past the handshake. Clients dial it as localhost, standing in for the
// Service name.
func server(t *testing.T, cert tls.Certificate, status int, body string) (endpoint string, reached *atomic.Int32) {
	t.Helper()
	reached = new(atomic.Int32)
	srv := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		reached.Add(1)
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = w.Write([]byte(body))
	}))
	srv.TLS = &tls.Config{Certificates: []tls.Certificate{cert}, MinVersion: tls.VersionTLS12}
	srv.Config.ErrorLog = log.New(io.Discard, "", 0)
	srv.StartTLS()
	t.Cleanup(srv.Close)
	u, err := url.Parse(srv.URL)
	if err != nil {
		t.Fatal(err)
	}
	return "https://localhost:" + u.Port(), reached
}

func tokenFile(t *testing.T) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "token")
	if err := os.WriteFile(path, []byte("audience-token"), 0o600); err != nil {
		t.Fatal(err)
	}
	return path
}

// client is one in-cluster TLS client: call sends one request to endpoint,
// trusting only the CA in caFile.
type client struct {
	name   string
	status int
	body   string
	call   func(t *testing.T, endpoint, caFile string) error
}

var clients = []client{
	{
		name: "kaddie-agent to kaddie-sessions", status: http.StatusNoContent,
		call: func(t *testing.T, endpoint, caFile string) error {
			c, err := sessions.New(sessions.Config{
				Endpoint: endpoint, TokenFile: tokenFile(t), CAFile: caFile,
				MaxRetries: 1, RetryBase: time.Millisecond,
			})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.ClaimRun(context.Background(), "thread", 0)
			return err
		},
	},
	{
		name: "kaddie-agent to kaddie-tools", status: http.StatusOK, body: `{"mode":"Enabled"}`,
		call: func(t *testing.T, endpoint, caFile string) error {
			c, err := tools.New(tools.Config{Endpoint: endpoint, TokenFile: tokenFile(t), CAFile: caFile})
			if err != nil {
				t.Fatal(err)
			}
			_, err = c.Mode(context.Background(), api.IDs{Session: "s", Run: "r"})
			return err
		},
	},
	{
		name: "kaddie-ui to kaddie-sessions", status: http.StatusOK, body: `{}`,
		call: func(t *testing.T, endpoint, caFile string) error {
			hc := &http.Client{Transport: upstream.NewTransport(caFile, upstream.Options{}), Timeout: 10 * time.Second}
			resp, err := hc.Get(endpoint + "/v1/sessions")
			if err == nil {
				_ = resp.Body.Close()
			}
			return err
		},
	},
}

func TestTLS_ClientsRefuseAPeerOutsideKaddieCA(t *testing.T) {
	kaddieCA, otherCA := newCA(t, "kaddie-ca"), newCA(t, "another-ca")
	caFile := kaddieCA.caFile(t)
	unknownAuthority := func(err error) bool { var e x509.UnknownAuthorityError; return errors.As(err, &e) }
	wrongName := func(err error) bool { var e x509.HostnameError; return errors.As(err, &e) }
	peers := []struct {
		name string
		cert tls.Certificate
		// refused tells the expected verification error; nil for a peer the
		// client accepts.
		refused func(error) bool
	}{
		{"chains to kaddie-ca and names the Service", kaddieCA.serving(t, "localhost"), nil},
		{"signed by another CA", otherCA.serving(t, "localhost"), unknownAuthority},
		{"names another Service", kaddieCA.serving(t, "kaddie-tools.kaddie-system.svc"), wrongName},
	}
	for _, c := range clients {
		for _, p := range peers {
			t.Run(c.name+"/"+p.name, func(t *testing.T) {
				endpoint, reached := server(t, p.cert, c.status, c.body)
				err := c.call(t, endpoint, caFile)
				if p.refused == nil {
					if err != nil || reached.Load() == 0 {
						t.Fatalf("a valid peer: err %v, %d requests reached it", err, reached.Load())
					}
					return
				}
				if !p.refused(err) {
					t.Fatalf("err %v, want the client to refuse the certificate", err)
				}
				if n := reached.Load(); n != 0 {
					t.Fatalf("%d requests reached a refused peer", n)
				}
			})
		}
	}
}
