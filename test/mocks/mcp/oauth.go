package mcp

import (
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// DefaultTokenPath is where the token endpoint answers unless OAuth says
// otherwise.
const DefaultTokenPath = "/oauth/token"

// OAuth is a scripted OAuth 2 client-credentials token endpoint. With it set,
// every other request to the main handler must also carry, as a bearer token,
// one the endpoint issued that has neither expired nor been revoked.
type OAuth struct {
	TokenPath    string `json:"tokenPath,omitempty"`
	ClientID     string `json:"clientId"`
	ClientSecret string `json:"clientSecret"`
	// ExpiresIn is each token's lifetime in seconds; 0 leaves expires_in out
	// of the answer, and the token lasts until revoked.
	ExpiresIn int `json:"expiresIn,omitempty"`
	// Fail, when set, is the status the endpoint answers instead of a token.
	Fail int `json:"fail,omitempty"`
	// Delay holds the answer back.
	Delay Duration `json:"delay,omitempty"`
}

func (o *OAuth) path() string {
	if o.TokenPath == "" {
		return DefaultTokenPath
	}
	return o.TokenPath
}

// SetOAuth replaces the token endpoint's script; issued tokens stay valid.
func (s *Server) SetOAuth(o OAuth) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.OAuth = &o
}

// RevokeTokens makes every token issued so far invalid.
func (s *Server) RevokeTokens() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tokens = map[string]time.Time{}
}

// validToken reports whether r carries a token the endpoint issued that still
// holds.
func (s *Server) validToken(r *http.Request) bool {
	token, ok := strings.CutPrefix(r.Header.Get("Authorization"), "Bearer ")
	s.mu.Lock()
	defer s.mu.Unlock()
	expires, issued := s.tokens[token]
	return ok && issued && (expires.IsZero() || time.Now().Before(expires))
}

// issueToken is the token endpoint (RFC 6749 §4.4), taking the client's id
// and secret from the Authorization header or the body.
func (s *Server) issueToken(w http.ResponseWriter, r *http.Request, o OAuth, body []byte) {
	refuse := func(status int, code string) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		// The description is text no caller may repeat.
		_, _ = w.Write(mustJSON(map[string]string{"error": code, "error_description": "mock token endpoint refusal: do-not-repeat"}))
	}
	select {
	case <-time.After(time.Duration(o.Delay)):
	case <-r.Context().Done():
		return
	}
	if o.Fail != 0 {
		refuse(o.Fail, "temporarily_unavailable")
		return
	}
	form, err := url.ParseQuery(string(body))
	if r.Method != http.MethodPost || err != nil || form.Get("grant_type") != "client_credentials" {
		refuse(http.StatusBadRequest, "unsupported_grant_type")
		return
	}
	id, secret := form.Get("client_id"), form.Get("client_secret")
	if u, p, ok := r.BasicAuth(); ok {
		// §2.3.1 form-encodes both inside the header.
		id, _ = url.QueryUnescape(u)
		secret, _ = url.QueryUnescape(p)
	}
	if id != o.ClientID || secret != o.ClientSecret {
		refuse(http.StatusUnauthorized, "invalid_client")
		return
	}
	s.mu.Lock()
	s.issued++
	token := fmt.Sprintf("mock-token-%d-%s", s.issued, newID())
	var expires time.Time
	if o.ExpiresIn > 0 {
		expires = time.Now().Add(time.Duration(o.ExpiresIn) * time.Second)
	}
	s.tokens[token] = expires
	s.mu.Unlock()
	answer := map[string]any{"access_token": token, "token_type": "Bearer"}
	if o.ExpiresIn > 0 {
		answer["expires_in"] = o.ExpiresIn
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(mustJSON(answer))
}
