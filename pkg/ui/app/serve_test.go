package app_test

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"encoding/pem"
	"io"
	"math/big"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"testing"
	"testing/fstest"
	"time"

	"github.com/kaddieorg/kaddie/pkg/ui/app"
)

// TestRun_ServesHTTPSWithAKeyPairAndPlainHTTPWithout runs kaddie-ui with the
// config the chart renders for each ui.tls.terminateAt: pod writes a key
// pair, ingress writes an empty one.
func TestRun_ServesHTTPSWithAKeyPairAndPlainHTTPWithout(t *testing.T) {
	dir := t.TempDir()
	roots := writeServingPair(t, dir)
	for _, tc := range []struct {
		name, tls, want, refused string
	}{
		{"pod", "tls:\n  certFile: " + filepath.Join(dir, "tls.crt") + "\n  keyFile: " + filepath.Join(dir, "tls.key") + "\n", "https", "http"},
		{"ingress", "tls:\n  certFile: \"\"\n  keyFile: \"\"\n", "http", "https"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			addr := freeAddr(t)
			cfg := validConfig + "listen: " + addr + "\nmetricsListen: " + freeAddr(t) + "\n" + tc.tls
			ctx, cancel := context.WithCancel(context.Background())
			done := make(chan error, 1)
			go func() {
				done <- app.Run(ctx, []string{"--config", writeConfig(t, cfg), "--kube-apiserver", "https://kube.example.com", "--kube-ca-file", "/ca"},
					fstest.MapFS{"index.html": {Data: []byte("<!doctype html>spa")}}, io.Discard)
			}()
			defer func() {
				cancel()
				if err := <-done; err != nil {
					t.Errorf("Run: %v", err)
				}
			}()

			c := &http.Client{Timeout: 2 * time.Second, Transport: &http.Transport{TLSClientConfig: &tls.Config{RootCAs: roots}}}
			get := func(scheme string) (int, error) {
				res, err := c.Get(scheme + "://" + addr + "/")
				if err != nil {
					return 0, err
				}
				res.Body.Close()
				return res.StatusCode, nil
			}
			var status int
			var err error
			for deadline := time.Now().Add(5 * time.Second); time.Now().Before(deadline); time.Sleep(20 * time.Millisecond) {
				if status, err = get(tc.want); err == nil {
					break
				}
			}
			if err != nil || status != http.StatusOK {
				t.Fatalf("%s GET / = %d, %v; want 200", tc.want, status, err)
			}
			if status, err := get(tc.refused); err == nil && status == http.StatusOK {
				t.Errorf("%s GET / = 200 as well; kaddie-ui must serve only %s", tc.refused, tc.want)
			}
		})
	}
}

func freeAddr(t *testing.T) string {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().String()
}

func writeServingPair(t *testing.T, dir string) *x509.CertPool {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), NotAfter: time.Now().Add(time.Hour), IPAddresses: []net.IP{net.IPv4(127, 0, 0, 1)}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for name, block := range map[string]*pem.Block{"tls.crt": {Type: "CERTIFICATE", Bytes: der}, "tls.key": {Type: "EC PRIVATE KEY", Bytes: keyDER}} {
		if err := os.WriteFile(filepath.Join(dir, name), pem.EncodeToMemory(block), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	cert, err := x509.ParseCertificate(der)
	if err != nil {
		t.Fatal(err)
	}
	roots := x509.NewCertPool()
	roots.AddCert(cert)
	return roots
}
