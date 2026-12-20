package registry_test

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/common/expfmt"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

// mockSource records the credential each request carried.
type mockSource struct {
	*httptest.Server
	mu   sync.Mutex
	seen []string
}

func newMockSource(t *testing.T, clientCAs *x509.CertPool) *mockSource {
	t.Helper()
	m := &mockSource{}
	m.Server = httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		cn := ""
		if len(r.TLS.PeerCertificates) > 0 {
			cn = r.TLS.PeerCertificates[0].Subject.CommonName
		}
		line := fmt.Sprintf("auth=%s key=%s client=%s cn=%s", r.Header.Get("Authorization"), r.Header.Get("X-API-Key"), r.Header.Get("X-Client"), cn)
		m.mu.Lock()
		m.seen = append(m.seen, line)
		m.mu.Unlock()
		_, _ = fmt.Fprint(w, "ok")
	}))
	m.TLS = &tls.Config{ClientAuth: tls.VerifyClientCertIfGiven, ClientCAs: clientCAs, MinVersion: tls.VersionTLS12}
	m.StartTLS()
	t.Cleanup(m.Close)
	return m
}

func (m *mockSource) last() string {
	m.mu.Lock()
	defer m.mu.Unlock()
	if len(m.seen) == 0 {
		return ""
	}
	return m.seen[len(m.seen)-1]
}

func caPEM(srv *httptest.Server) []byte {
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
}

// clientCert is a self-signed client certificate and key as PEM.
func clientCert(t *testing.T, cn string, pool *x509.CertPool) (crt, key []byte) {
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
	leaf, _ := x509.ParseCertificate(der)
	pool.AddCert(leaf)
	kd, err := x509.MarshalECPrivateKey(k)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}), pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: kd})
}

// mountSecret lays files out as the kubelet does: the keys are symlinks
// through ..data to a timestamped directory, and an update swaps ..data.
func mountSecret(t *testing.T, dir string, files map[string][]byte) {
	t.Helper()
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	version := fmt.Sprintf("..%d", time.Now().UnixNano())
	if err := os.Mkdir(filepath.Join(dir, version), 0o700); err != nil {
		t.Fatal(err)
	}
	for k, v := range files {
		if err := os.WriteFile(filepath.Join(dir, version, k), v, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	tmp := filepath.Join(dir, "..data_tmp")
	if err := os.Symlink(version, tmp); err != nil {
		t.Fatal(err)
	}
	if err := os.Rename(tmp, filepath.Join(dir, "..data")); err != nil {
		t.Fatal(err)
	}
	entries, _ := os.ReadDir(dir)
	for _, e := range entries {
		if !strings.HasPrefix(e.Name(), "..") {
			if err := os.Remove(filepath.Join(dir, e.Name())); err != nil {
				t.Fatal(err)
			}
		}
	}
	for k := range files {
		if err := os.Symlink(filepath.Join("..data", k), filepath.Join(dir, k)); err != nil {
			t.Fatal(err)
		}
	}
}

func writeFile(t *testing.T, path string, b []byte) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, b, 0o600); err != nil {
		t.Fatal(err)
	}
}

const credentialsDoc = `
sources:
  - name: cat
    type: http
    url: %[1]s
    secretDir: %[2]s/cat
    auth: { type: bearer, keys: { token: token } }
    headers: { X-API-Key: { secretKey: apiKey }, X-Client: { value: kaddie } }
    tls: { caFile: %[2]s/cat-ca/ca.crt, clientCertDir: %[2]s/cat-client }
    tools:` + "%[3]s" + `
  - name: basic
    type: http
    url: %[1]s
    secretDir: %[2]s/basic
    auth: { type: basic, keys: { username: user, password: pass } }
    tls: { caFile: %[2]s/basic-ca/ca.crt }
    tools:` + "%[4]s" + `
  - name: late
    type: http
    url: %[1]s
    secretDir: %[2]s/late
    auth: { type: bearer, keys: { token: token } }
    tls: { caFile: %[2]s/late-ca/ca.crt }
    tools:` + "%[5]s" + `
`

func TestTT6_TT7_TT8_CredentialsReachTheSourceAndRotateWithoutARestart(t *testing.T) {
	pool := x509.NewCertPool()
	crt1, key1 := clientCert(t, "client-1", pool)
	crt2, key2 := clientCert(t, "client-2", pool)
	mock := newMockSource(t, pool)
	dir := t.TempDir()
	for _, s := range []string{"cat", "basic", "late"} {
		writeFile(t, filepath.Join(dir, s+"-ca", "ca.crt"), caPEM(mock.Server))
	}
	mountSecret(t, filepath.Join(dir, "cat"), map[string][]byte{"token": []byte("canary-tok-1"), "apiKey": []byte("canary-key-1\n")})
	mountSecret(t, filepath.Join(dir, "cat-client"), map[string][]byte{"tls.crt": crt1, "tls.key": key1})
	mountSecret(t, filepath.Join(dir, "basic"), map[string][]byte{"user": []byte("ops"), "pass": []byte("canary-pass")})
	if err := os.MkdirAll(filepath.Join(dir, "late"), 0o700); err != nil { // an optional Secret volume whose Secret is missing
		t.Fatal(err)
	}
	r := newRig(t, fmt.Sprintf(credentialsDoc, mock.URL, dir, httpTools("t"), httpTools("t"), httpTools("t")))
	r.run()

	// TT8: each credential is sent exactly as configured.
	if _, err := r.call("cat__t"); err != nil {
		t.Fatal(err)
	}
	if got := mock.last(); got != "auth=Bearer canary-tok-1 key=canary-key-1 client=kaddie cn=client-1" {
		t.Errorf("cat sent %q", got)
	}
	if _, err := r.call("basic__t"); err != nil {
		t.Fatal(err)
	}
	if got, want := mock.last(), "auth=Basic "+base64.StdEncoding.EncodeToString([]byte("ops:canary-pass"))+" key= client= cn="; got != want {
		t.Errorf("basic sent %q, want %q", got, want)
	}

	// TT6: a missing Secret makes only its source unavailable, and creating
	// it brings the source back.
	c := r.catalog()
	if !strings.Contains(fmt.Sprint(c.Unavailable), "{late  SecretNotMounted}") || strings.Contains(wires(c.Tools), "late__") {
		t.Fatalf("catalog = %+v", c)
	}
	mountSecret(t, filepath.Join(dir, "late"), map[string][]byte{"token": []byte("canary-late")})
	eventually(t, "late becomes available", func() error {
		if !strings.Contains(wires(r.catalog().Tools), "late__t") {
			return errors.New("not yet")
		}
		return nil
	})

	// TT7: rotating the Secret and the client certificate reaches the source
	// with no restart.
	mountSecret(t, filepath.Join(dir, "cat"), map[string][]byte{"token": []byte("canary-tok-2"), "apiKey": []byte("canary-key-2")})
	mountSecret(t, filepath.Join(dir, "cat-client"), map[string][]byte{"tls.crt": crt2, "tls.key": key2})
	eventually(t, "the rotated credential is sent", func() error {
		if _, err := r.call("cat__t"); err != nil {
			return err
		}
		if got := mock.last(); got != "auth=Bearer canary-tok-2 key=canary-key-2 client=kaddie cn=client-2" {
			return fmt.Errorf("sent %q", got)
		}
		return nil
	})
	if r.built("cat") != 1 {
		t.Errorf("cat was built %d times: rotation must not rebuild the source", r.built("cat"))
	}

	// A key that goes missing makes the source unavailable, in the catalog
	// and for a call already resolved.
	entry, err := r.reg.Store().Resolve("cat__t")
	if err != nil {
		t.Fatal(err)
	}
	mountSecret(t, filepath.Join(dir, "cat"), map[string][]byte{"token": []byte("canary-tok-2")})
	eventually(t, "cat is SecretKeyMissing", func() error {
		if !strings.Contains(fmt.Sprint(r.catalog().Unavailable), "{cat  SecretKeyMissing}") {
			return errors.New("not yet")
		}
		return nil
	})
	_, err = entry.Handle(t.Context(), callOf())
	if reason, details := reasonOf(err); reason != api.ReasonSourceUnavailable || details["reason"] != api.AvailSecretKeyMissing {
		t.Errorf("a call through the old entry: %v", err)
	}
	if v, _ := r.metric("kaddie_tools_source_up", "source", "cat"); v != 0 {
		t.Errorf("source_up{cat} = %v", v)
	}

	// No credential value ever reaches a log line, an error or a metric.
	fams, err := r.prom.Gather()
	if err != nil {
		t.Fatal(err)
	}
	var metrics strings.Builder
	for _, f := range fams {
		_, _ = expfmt.MetricFamilyToText(&metrics, f)
	}
	for where, text := range map[string]string{"logs": r.logs.String(), "metrics": metrics.String(), "error": fmt.Sprint(err)} {
		if strings.Contains(text, "canary") {
			t.Errorf("a credential value is in the %s", where)
		}
	}
}

func TestCAInvalid_UntilTheBundleParses(t *testing.T) {
	mock := newMockSource(t, x509.NewCertPool())
	dir := t.TempDir()
	caFile := filepath.Join(dir, "cat-ca", "ca.crt")
	writeFile(t, caFile, []byte("not a certificate"))
	r := newRig(t, fmt.Sprintf(`
sources:
  - name: cat
    type: http
    url: %s
    tls: { caFile: %s }
    tools:%s
`, mock.URL, caFile, httpTools("t")))
	r.run()
	if !strings.Contains(fmt.Sprint(r.catalog().Unavailable), "{cat  CAInvalid}") {
		t.Fatalf("catalog = %+v", r.catalog())
	}
	writeFile(t, caFile, caPEM(mock.Server))
	eventually(t, "cat becomes available", func() error {
		if !strings.Contains(wires(r.catalog().Tools), "cat__t") {
			return errors.New("not yet")
		}
		return nil
	})
	if _, err := r.call("cat__t"); err != nil {
		t.Errorf("a call with the fixed CA: %v", err)
	}
}

func TestClientCertDir_MissingOrIncomplete(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "half"), 0o700); err != nil {
		t.Fatal(err)
	}
	writeFile(t, filepath.Join(dir, "half", "tls.crt"), []byte("x"))
	r := newRig(t, fmt.Sprintf(`
sources:
  - { name: absent, type: mcp, url: "https://a.example", tls: { clientCertDir: %[1]s/none } }
  - { name: half, type: mcp, url: "https://b.example", tls: { clientCertDir: %[1]s/half } }
`, dir))
	got := fmt.Sprint(r.catalog().Unavailable)
	if got != "[{absent  SecretNotMounted} {half  SecretKeyMissing}]" {
		t.Errorf("unavailable = %s", got)
	}
}
