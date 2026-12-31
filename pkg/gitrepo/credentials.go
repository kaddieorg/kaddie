package gitrepo

import (
	"bytes"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"regexp"
	"strings"
)

// username goes with every credential. GitHub requires this one for an app's
// installation token; hosts that take a token as the password ignore it.
const username = "x-access-token"

// Credentials reads the Secret named secret, mounted as the directory dir with
// one key per host. Every call reads the file, so a key that is added, changed
// or removed counts as soon as the mount shows it.
type Credentials struct{ dir, secret string }

func NewCredentials(dir, secret string) Credentials { return Credentials{dir: dir, secret: secret} }

// Secret is the name to give in a message to a person.
func (c Credentials) Secret() string { return c.secret }

// secretKey is what Kubernetes accepts as a Secret key. A leading dot is left
// out: the kubelet keeps its own entries, such as ..data, under such names.
var secretKey = regexp.MustCompile(`^[a-z0-9_-][a-z0-9._-]*$`)

// For returns the credential of a URL's hostname, given without its port. It
// returns ErrNoCredential, wrapped to name the Secret and the key, when the
// directory, the key or its content is missing. A JSON object is the credential
// of a GitHub App, {"appID": "...", "privateKey": "<PEM>"}, and one that can't
// be used is ErrAppCredential.
func (c Credentials) For(host string) (Credential, error) {
	key := strings.ToLower(host)
	missing := fmt.Errorf("%w: the Secret %s has no key %s", ErrNoCredential, c.secret, key)
	if !secretKey.MatchString(key) {
		return Credential{}, missing
	}
	root, err := os.OpenRoot(c.dir)
	if errors.Is(err, fs.ErrNotExist) {
		return Credential{}, missing
	}
	if err != nil {
		return Credential{}, fmt.Errorf("open the git credentials: %w", err)
	}
	defer root.Close()
	b, err := root.ReadFile(key)
	if errors.Is(err, fs.ErrNotExist) {
		return Credential{}, missing
	}
	if err != nil {
		return Credential{}, fmt.Errorf("read the git credential: %w", err)
	}
	b = bytes.TrimSpace(b)
	if len(b) == 0 {
		return Credential{}, missing
	}
	var doc map[string]json.RawMessage
	if json.Unmarshal(b, &doc) == nil && doc != nil {
		app, err := parseApp(b)
		if err != nil {
			return Credential{}, err
		}
		return Credential{app: app}, nil
	}
	return Credential{token: string(b)}, nil
}

// Credential authenticates to one git host: it is a token, or the ID and
// private key of a GitHub App, which AppTokens trades for a token. Formatting
// it with any verb prints "[redacted]".
type Credential struct {
	token string
	app   *appCredential
}

type appCredential struct {
	id  string
	key *rsa.PrivateKey
}

func parseApp(b []byte) (*appCredential, error) {
	var doc struct {
		// AppID is the app's ID, which GitHub shows as a number, or its client
		// ID. Either may be written as a string.
		AppID      json.RawMessage `json:"appID"`
		PrivateKey string          `json:"privateKey"`
	}
	if json.Unmarshal(b, &doc) != nil {
		return nil, ErrAppCredential
	}
	var id string
	var number json.Number
	if json.Unmarshal(doc.AppID, &id) != nil && json.Unmarshal(doc.AppID, &number) == nil {
		id = number.String()
	}
	if id == "" {
		return nil, ErrAppCredential
	}
	block, _ := pem.Decode([]byte(doc.PrivateKey))
	if block == nil {
		return nil, ErrAppCredential
	}
	var key any
	var err error
	switch block.Type {
	case "RSA PRIVATE KEY":
		key, err = x509.ParsePKCS1PrivateKey(block.Bytes)
	case "PRIVATE KEY":
		key, err = x509.ParsePKCS8PrivateKey(block.Bytes)
	}
	private, ok := key.(*rsa.PrivateKey)
	if err != nil || !ok {
		return nil, ErrAppCredential
	}
	return &appCredential{id: id, key: private}, nil
}

// IsApp says whether the credential is a GitHub App's, which no request
// carries: AppTokens.For gives the token to send.
func (c Credential) IsGitHubApp() bool { return c.app != nil }

func (c Credential) String() string { return "[redacted]" }

func (c Credential) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(c.String())) }

// Fingerprint identifies the credential in a cache key. Don't log it.
func (c Credential) Fingerprint() string {
	b := []byte(c.token)
	if c.app != nil {
		// No token starts with a NUL byte: it couldn't be sent in a header.
		b = append([]byte("\x00app\x00"+c.app.id+"\x00"), x509.MarshalPKCS1PrivateKey(c.app.key)...)
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:])
}
