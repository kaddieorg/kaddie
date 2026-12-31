package gitrepo

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	renewBefore       = 10 * time.Minute
	maxAppAnswerBytes = 1 << 20
)

// StatusError is an answer of GitHub's API that the trade of an app's
// credential doesn't expect. It leaves out the host's text.
type StatusError int

func (e StatusError) Error() string { return fmt.Sprintf("the git host answered HTTP %d", int(e)) }

// AppTokens trades the credential of a GitHub App for installation tokens and
// keeps each one until it is about to expire. It is safe for concurrent use,
// and its zero value is ready.
type AppTokens struct {
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	mu     sync.Mutex
	tokens map[appTokenKey]appToken
}

type appTokenKey struct{ fingerprint, lookupURL string }

type appToken struct {
	credential Credential
	expires    time.Time
}

// For returns r.Credential when it is a token. For an app it returns a token of
// the app's installation on the repository at r.URL, which stays valid for at
// least ten minutes. It asks GitHub's API through r.API, and returns
// ErrRepoNotFound when the app isn't installed on the repository and
// ErrUnauthorized when GitHub refuses the app's ID or key.
func (t *AppTokens) For(ctx context.Context, r Remote) (Credential, error) {
	app := r.Credential.app
	if app == nil {
		return r.Credential, nil
	}
	api := GitHubAPI(r.URL)
	segments := strings.Split(strings.TrimSuffix(strings.Trim(r.URL.Path, "/"), ".git"), "/")
	if len(segments) != 2 || segments[0] == "" || segments[1] == "" || segments[0] == ".." || segments[1] == ".." {
		return Credential{}, fmt.Errorf("%w: the path of a GitHub repository is /<owner>/<name>", ErrRepoNotFound)
	}
	lookup := api.JoinPath("repos", url.PathEscape(segments[0]), url.PathEscape(segments[1]), "installation")
	key := appTokenKey{r.Credential.Fingerprint(), lookup.String()}
	now := time.Now
	if t.Now != nil {
		now = t.Now
	}

	// Two first calls at once may each get a token, and both work.
	t.mu.Lock()
	kept := t.tokens[key]
	t.mu.Unlock()
	if now().Before(kept.expires.Add(-renewBefore)) {
		return kept.credential, nil
	}

	jwt, err := app.jwt(now())
	if err != nil {
		return Credential{}, err
	}
	r.Credential, r.API.Auth = Credential{token: jwt}, APIBearer
	var installation struct {
		ID int64 `json:"id"`
	}
	err = askApp(ctx, r, http.MethodGet, lookup, http.StatusOK, &installation)
	if errors.Is(err, StatusError(http.StatusNotFound)) {
		return Credential{}, fmt.Errorf("%w: the GitHub App is not installed on it", ErrRepoNotFound)
	}
	if err != nil {
		return Credential{}, err
	}
	if installation.ID <= 0 {
		return Credential{}, errors.New("GitHub named no installation")
	}
	var minted struct {
		Token     string    `json:"token"`
		ExpiresAt time.Time `json:"expires_at"`
	}
	mint := api.JoinPath("app", "installations", strconv.FormatInt(installation.ID, 10), "access_tokens")
	if err := askApp(ctx, r, http.MethodPost, mint, http.StatusCreated, &minted); err != nil {
		return Credential{}, err
	}
	if minted.Token == "" || minted.ExpiresAt.IsZero() {
		return Credential{}, errors.New("GitHub gave no installation token")
	}

	t.mu.Lock()
	defer t.mu.Unlock()
	if t.tokens == nil {
		t.tokens = map[appTokenKey]appToken{}
	}
	for k, old := range t.tokens {
		if !now().Before(old.expires) {
			delete(t.tokens, k)
		}
	}
	credential := Credential{token: minted.Token}
	t.tokens[key] = appToken{credential, minted.ExpiresAt}
	return credential, nil
}

// jwt is the app's proof of who it is, signed with RS256. It starts a minute
// ago and ends within GitHub's ten minutes, so that clocks may differ.
func (a *appCredential) jwt(now time.Time) (string, error) {
	claims, err := json.Marshal(map[string]any{
		"iss": a.id, "iat": now.Add(-time.Minute).Unix(), "exp": now.Add(9 * time.Minute).Unix(),
	})
	if err != nil {
		return "", err
	}
	encode := base64.RawURLEncoding.EncodeToString
	signed := encode([]byte(`{"alg":"RS256","typ":"JWT"}`)) + "." + encode(claims)
	digest := sha256.Sum256([]byte(signed))
	signature, err := rsa.SignPKCS1v15(rand.Reader, a.key, crypto.SHA256, digest[:])
	if err != nil {
		return "", fmt.Errorf("sign with the GitHub App's key: %w", err)
	}
	return signed + "." + encode(signature), nil
}

func askApp(ctx context.Context, r Remote, method string, u *url.URL, want int, answer any) error {
	req, err := http.NewRequestWithContext(ctx, method, u.String(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/vnd.github+json")
	req.Header.Set("User-Agent", "kaddie")
	resp, err := r.Do(req)
	if err != nil {
		return fmt.Errorf("ask for a GitHub App installation token: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	switch resp.StatusCode {
	case want:
	case http.StatusUnauthorized:
		return ErrUnauthorized
	default:
		return fmt.Errorf("ask for a GitHub App installation token: %w", StatusError(resp.StatusCode))
	}
	if json.NewDecoder(io.LimitReader(resp.Body, maxAppAnswerBytes)).Decode(answer) != nil {
		return errors.New("ask for a GitHub App installation token: the git host's answer can't be read")
	}
	return nil
}
