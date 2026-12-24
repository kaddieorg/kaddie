package registry

import (
	"bytes"
	"cmp"
	"crypto/tls"
	"encoding/base64"
	"errors"
	"io/fs"
	"net/http"
	"os"
	"slices"
	"strings"
	"sync"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
)

// Credentials hold one source's credential, read from its mounted Secret
// (§8). The registry re-reads them every 30 s, so a rotated value is used
// from the next request and a Secret created late brings the source back,
// both without a restart (§8.4). Values live only here and in the mounted
// files: they are never logged, and never in an error or a metric.
type Credentials struct {
	src config.Source

	mu      sync.RWMutex
	values  map[string]string
	cert    *tls.Certificate
	certPEM []byte
	reason  string
}

func newCredentials(src config.Source) *Credentials {
	c := &Credentials{src: src}
	c.refresh()
	return c
}

// keys are the Secret keys the source's auth and headers name.
func (c *Credentials) keys() []string {
	var out []string
	for _, k := range c.src.Auth.Keys {
		out = append(out, k)
	}
	for _, h := range c.src.Headers {
		if h.SecretKey != "" {
			out = append(out, h.SecretKey)
		}
	}
	slices.Sort(out)
	return slices.Compact(out)
}

// refresh re-reads the files. It reports whether the availability reason
// changed, which changes the catalog, and whether the client certificate
// changed, which needs new connections. A new header value alone needs
// neither: apply reads the current one.
func (c *Credentials) refresh() (reasonChanged, certChanged bool) {
	values, reason := readKeys(c.src.SecretDir, c.keys())
	var cert *tls.Certificate
	var certPEM []byte
	if reason == "" && c.src.TLS.ClientCertDir != "" {
		cert, certPEM, reason = readClientCert(c.src.TLS.ClientCertDir)
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	reasonChanged, certChanged = c.reason != reason, !bytes.Equal(c.certPEM, certPEM)
	c.values, c.cert, c.certPEM, c.reason = values, cert, certPEM, reason
	return reasonChanged, certChanged
}

func readKeys(dir string, keys []string) (map[string]string, string) {
	if len(keys) == 0 {
		return nil, ""
	}
	root, reason := openMounted(dir)
	if reason != "" {
		return nil, reason
	}
	defer root.Close()
	values := make(map[string]string, len(keys))
	for _, k := range keys {
		b, err := root.ReadFile(k)
		if err != nil {
			return nil, api.AvailSecretKeyMissing
		}
		values[k] = strings.TrimRight(string(b), "\r\n")
	}
	return values, ""
}

// openMounted opens a mounted Secret directory. An optional Secret volume
// whose Secret doesn't exist holds only kubelet's own ..-prefixed entries, so
// a directory with no other entry counts as not mounted.
func openMounted(dir string) (*os.Root, string) {
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, api.AvailSecretNotMounted
	}
	entries, err := fs.ReadDir(root.FS(), ".")
	if err != nil || !slices.ContainsFunc(entries, func(e fs.DirEntry) bool { return !strings.HasPrefix(e.Name(), "..") }) {
		_ = root.Close()
		return nil, api.AvailSecretNotMounted
	}
	return root, ""
}

func readClientCert(dir string) (*tls.Certificate, []byte, string) {
	root, reason := openMounted(dir)
	if reason != "" {
		return nil, nil, reason
	}
	defer root.Close()
	crt, err1 := root.ReadFile("tls.crt")
	key, err2 := root.ReadFile("tls.key")
	if err := errors.Join(err1, err2); err != nil {
		return nil, nil, api.AvailSecretKeyMissing
	}
	pair, err := tls.X509KeyPair(crt, key)
	if err != nil {
		return nil, nil, api.AvailSecretKeyMissing
	}
	return &pair, append(crt, key...), ""
}

// Reason is the availability reason the credential gives the source now:
// empty, SecretNotMounted or SecretKeyMissing.
func (c *Credentials) Reason() string {
	c.mu.RLock()
	defer c.mu.RUnlock()
	return c.reason
}

// client is the oauth2 client id and secret as last read; ok is false while
// the credential can't be read.
func (c *Credentials) client() (id, secret string, ok bool) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.reason != "" {
		return "", "", false
	}
	return c.values[c.src.Auth.Keys["clientId"]], c.values[c.src.Auth.Keys["clientSecret"]], true
}

// apply sets the source's static auth header and its headers on h; an oauth2
// token is the Sender's to set. It fails with SourceUnavailable when the
// credential can't be read.
func (c *Credentials) apply(h http.Header) error {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.reason != "" {
		return sourceUnavailable(c.src.Name, c.reason)
	}
	keys := c.src.Auth.Keys
	switch c.src.Auth.Type {
	case config.AuthBearer:
		h.Set("Authorization", "Bearer "+c.values[keys["token"]])
	case config.AuthBasic:
		h.Set("Authorization", "Basic "+base64.StdEncoding.EncodeToString([]byte(c.values[keys["username"]]+":"+c.values[keys["password"]])))
	}
	for name, v := range c.src.Headers {
		if v.Value != nil {
			h.Set(name, *v.Value)
		} else {
			h.Set(name, c.values[v.SecretKey])
		}
	}
	return nil
}

// ClientCert is the mTLS certificate from tls.clientCertDir, as last read.
func (c *Credentials) ClientCert() (*tls.Certificate, error) {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if c.cert == nil {
		return nil, sourceUnavailable(c.src.Name, cmp.Or(c.reason, api.AvailSecretNotMounted))
	}
	return c.cert, nil
}

func sourceUnavailable(source, reason string) *api.Error {
	e := api.NewError(api.ReasonSourceUnavailable, "tool source "+source+" is unavailable: "+reason)
	e.Details = map[string]any{"reason": reason}
	return e
}
