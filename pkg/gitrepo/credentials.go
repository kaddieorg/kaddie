package gitrepo

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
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
// directory, the key or its content is missing, and ErrAppCredential for a JSON
// object.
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
		return Credential{}, ErrAppCredential
	}
	return Credential{token: string(b)}, nil
}

// Credential authenticates to one git host. Formatting it with any verb
// prints "[redacted]".
type Credential struct{ token string }

func (c Credential) String() string { return "[redacted]" }

func (c Credential) Format(f fmt.State, _ rune) { _, _ = f.Write([]byte(c.String())) }

// Fingerprint identifies the credential in a cache key. Don't log it.
func (c Credential) Fingerprint() string {
	sum := sha256.Sum256([]byte(c.token))
	return hex.EncodeToString(sum[:])
}
