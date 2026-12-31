package gitrepo_test

import (
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/gitrepo"
)

func privateKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	return key
}

func pemOf(block string, der []byte) string {
	return string(pem.EncodeToMemory(&pem.Block{Type: block, Bytes: der}))
}

func appDocument(t *testing.T, id, key string) string {
	t.Helper()
	b, err := json.Marshal(map[string]string{"appID": id, "privateKey": key})
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

type gitHub struct {
	*httptest.Server
	now    time.Time
	status int
	seen   []string
	jwts   []string
	minted int
}

func newGitHub(t *testing.T) *gitHub {
	t.Helper()
	g := &gitHub{now: time.Unix(1_800_000_000, 0).UTC()}
	g.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		auth := r.Header.Get("Authorization")
		g.seen = append(g.seen, r.Method+" "+r.URL.Path+" "+auth)
		app := strings.HasSuffix(r.URL.Path, "/installation") || strings.HasSuffix(r.URL.Path, "/access_tokens")
		if app {
			g.jwts = append(g.jwts, strings.TrimPrefix(auth, "Bearer "))
		}
		switch {
		case app && g.status != 0:
			w.WriteHeader(g.status)
		case r.URL.Path == "/api/v3/repos/acme/infra/installation":
			_, _ = fmt.Fprint(w, `{"id": 7}`)
		case r.Method == http.MethodPost && r.URL.Path == "/api/v3/app/installations/7/access_tokens":
			g.minted++
			w.WriteHeader(http.StatusCreated)
			_, _ = fmt.Fprintf(w, `{"token": "installation-%d", "expires_at": %q}`, g.minted, g.now.Add(time.Hour).Format(time.RFC3339))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(g.Close)
	return g
}

func (g *gitHub) remote(t *testing.T, document string) gitrepo.Remote {
	t.Helper()
	u, err := url.Parse(g.URL + "/acme/infra.git")
	if err != nil {
		t.Fatal(err)
	}
	return gitrepo.Remote{URL: u, HTTP: g.Client(), Credential: credential(t, document)}
}

func (g *gitHub) tokens() *gitrepo.AppTokens {
	return &gitrepo.AppTokens{Now: func() time.Time { return g.now }}
}

func TestAppTokens_TheTokenIsSentAsAPastedOneAndTheKeyNever(t *testing.T) {
	key := privateKey(t)
	pkcs8, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	for block, der := range map[string][]byte{"RSA PRIVATE KEY": x509.MarshalPKCS1PrivateKey(key), "PRIVATE KEY": pkcs8} {
		t.Run(block, func(t *testing.T) {
			g := newGitHub(t)
			remote := g.remote(t, appDocument(t, "Iv1.app", pemOf(block, der)))
			token, err := g.tokens().For(t.Context(), remote)
			if err != nil {
				t.Fatal(err)
			}
			if len(g.jwts) != 2 {
				t.Fatalf("GitHub received %v", g.seen)
			}
			for _, jwt := range g.jwts {
				checkJWT(t, jwt, &key.PublicKey, "Iv1.app", g.now)
			}

			remote.Credential, remote.API.Auth, g.seen = token, gitrepo.APIBearer, nil
			_, _ = remote.Tip(t.Context(), "main")
			req, err := http.NewRequest(http.MethodGet, g.URL+"/api/v3/user", nil)
			if err != nil {
				t.Fatal(err)
			}
			resp, err := remote.Do(req)
			if err != nil {
				t.Fatal(err)
			}
			_ = resp.Body.Close()
			basic := base64.StdEncoding.EncodeToString([]byte("x-access-token:installation-1"))
			want := []string{"GET /acme/infra.git/info/refs Basic " + basic, "GET /api/v3/user Bearer installation-1"}
			if strings.Join(g.seen, "\n") != strings.Join(want, "\n") {
				t.Errorf("sent %q, want %q", g.seen, want)
			}
		})
	}
}

func checkJWT(t *testing.T, jwt string, key *rsa.PublicKey, issuer string, now time.Time) {
	t.Helper()
	parts := strings.Split(jwt, ".")
	if len(parts) != 3 {
		t.Fatalf("not a JWT: %q", jwt)
	}
	decode := func(s string) []byte {
		b, err := base64.RawURLEncoding.DecodeString(s)
		if err != nil {
			t.Fatal(err)
		}
		return b
	}
	digest := sha256.Sum256([]byte(parts[0] + "." + parts[1]))
	if err := rsa.VerifyPKCS1v15(key, crypto.SHA256, digest[:], decode(parts[2])); err != nil {
		t.Errorf("the signature: %v", err)
	}
	var header struct{ Alg string }
	var claims struct {
		Iss      string
		Iat, Exp int64
	}
	if err := errors.Join(json.Unmarshal(decode(parts[0]), &header), json.Unmarshal(decode(parts[1]), &claims)); err != nil {
		t.Fatal(err)
	}
	if header.Alg != "RS256" || claims.Iss != issuer || claims.Iat > now.Unix() || claims.Exp <= now.Unix() || claims.Exp > now.Add(10*time.Minute).Unix() {
		t.Errorf("alg %s, claims %+v at %d", header.Alg, claims, now.Unix())
	}
}

func TestAppTokens_TakesAnAppIDWrittenAsANumber(t *testing.T) {
	key := privateKey(t)
	g := newGitHub(t)
	document := `{"appID": 12345, "privateKey": ` + strconv.Quote(pemOf("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(key))) + `}`
	if _, err := g.tokens().For(t.Context(), g.remote(t, document)); err != nil {
		t.Fatal(err)
	}
	checkJWT(t, g.jwts[0], &key.PublicKey, "12345", g.now)
}

func TestAppTokens_KeepsATokenUntilItIsAboutToExpire(t *testing.T) {
	g := newGitHub(t)
	key := pemOf("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(privateKey(t)))
	remote := g.remote(t, appDocument(t, "1", key))
	tokens := g.tokens()
	get := func(when string, wantRequests, wantToken int) {
		t.Helper()
		before := len(g.seen)
		got, err := tokens.For(t.Context(), remote)
		if err != nil {
			t.Fatalf("%s: %v", when, err)
		}
		want := credential(t, fmt.Sprintf("installation-%d", wantToken))
		if sent := len(g.seen) - before; sent != wantRequests || got.Fingerprint() != want.Fingerprint() {
			t.Errorf("%s: %d requests and another token than %d, or not; want %d requests", when, sent, wantToken, wantRequests)
		}
	}
	get("first", 2, 1)
	g.now = g.now.Add(49 * time.Minute)
	get("eleven minutes left", 0, 1)
	g.now = g.now.Add(2 * time.Minute)
	get("nine minutes left", 2, 2)
	remote.Credential = credential(t, appDocument(t, "2", key))
	get("another credential", 2, 3)
}

func TestAppTokens_ATokenIsReturnedAsItIs(t *testing.T) {
	g := newGitHub(t)
	got, err := g.tokens().For(t.Context(), g.remote(t, "pasted"))
	if err != nil || got.Fingerprint() != credential(t, "pasted").Fingerprint() || len(g.seen) != 0 {
		t.Errorf("For = %v, sent %v", err, g.seen)
	}
}

func TestAppTokens_WhatGitHubRefuses(t *testing.T) {
	document := appDocument(t, "1", pemOf("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(privateKey(t))))
	for status, want := range map[int]error{
		http.StatusNotFound:     gitrepo.ErrRepoNotFound,
		http.StatusUnauthorized: gitrepo.ErrUnauthorized,
		http.StatusBadGateway:   gitrepo.StatusError(http.StatusBadGateway),
	} {
		g := newGitHub(t)
		g.status = status
		if _, err := g.tokens().For(t.Context(), g.remote(t, document)); !errors.Is(err, want) {
			t.Errorf("HTTP %d: err = %v, want %v", status, err, want)
		}
	}
}

func TestRemote_SendsNoAppCredential(t *testing.T) {
	g := newGitHub(t)
	remote := g.remote(t, appDocument(t, "1", pemOf("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(privateKey(t)))))
	if _, err := remote.Tip(t.Context(), "main"); err == nil {
		t.Error("Tip with an app's credential succeeded")
	}
	req, err := http.NewRequest(http.MethodGet, g.URL+"/api/v3/user", nil)
	if err != nil {
		t.Fatal(err)
	}
	if resp, err := remote.Do(req); err == nil {
		_ = resp.Body.Close()
		t.Error("Do with an app's credential succeeded")
	}
	if len(g.seen) != 0 {
		t.Errorf("sent %v", g.seen)
	}
	if got := fmt.Sprintf("%+v", remote.Credential); got != "[redacted]" {
		t.Errorf("an app's credential prints %s", got)
	}
}

func TestCredentials_RefusesADocumentItCannotUse(t *testing.T) {
	key := pemOf("RSA PRIVATE KEY", x509.MarshalPKCS1PrivateKey(privateKey(t)))
	for name, document := range map[string]string{
		"another document": `{"type": "service_account"}`,
		"no ID":            appDocument(t, "", key),
		"a list as ID":     `{"appID": [1], "privateKey": ` + strconv.Quote(key) + `}`,
		"no PEM":           appDocument(t, "1", "not a key"),
		"a broken key":     appDocument(t, "1", pemOf("PRIVATE KEY", []byte("broken"))),
	} {
		dir := t.TempDir()
		writeFile(t, dir+"/host", document)
		if _, err := gitrepo.NewCredentials(dir, "s").For("host"); !errors.Is(err, gitrepo.ErrAppCredential) {
			t.Errorf("%s: err = %v, want ErrAppCredential", name, err)
		}
	}
}
