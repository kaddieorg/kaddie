// Package oauth keeps the access token of one oauth2 tool source
// (kaddie-tools tab §8.5): the client-credentials grant of RFC 6749 §4.4,
// sent through the egress client pinned to the token endpoint's origin.
//
// # Caching
//
// A token is used until Margin before it expires. An answer with no
// expires_in is taken to live DefaultLifetime, so that an API that answers an
// expired token with something other than 401 can't hold the source on a dead
// token. Concurrent callers share one request, which runs on its own context
// with the source's timeout, so one caller giving up doesn't fail the others.
//
// # Failure
//
// After a failed request, Get and Refresh fail at once, without asking the
// endpoint again, and Run retries with a backoff from BackoffMin to
// BackoffMax until a request succeeds. A changed client id or secret drops the
// cached token and makes Run retry at once.
//
// Nothing here puts a token, a credential, the token URL or any text the
// server sent into an error or an Event: Code is one of RFC 6749 §5.2's error
// codes or empty, and Cause is one of a few fixed phrases.
package oauth

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
)

const (
	// Margin is how long before its expiry a token is replaced.
	Margin = 60 * time.Second
	// DefaultLifetime is the lifetime of a token that states none.
	DefaultLifetime = 5 * time.Minute
	BackoffMin      = 5 * time.Second
	BackoffMax      = 5 * time.Minute
	// maxResponseBytes bounds the token endpoint's answer.
	maxResponseBytes = 64 << 10
	// maxLifetime keeps an absurd expires_in from overflowing a Duration.
	maxLifetime = 365 * 24 * time.Hour
)

var (
	// ErrTokenRequest says the token endpoint gave no token.
	ErrTokenRequest = errors.New("no access token from the token endpoint")
	// ErrNoCredential says the client id and secret can't be read, so nothing
	// was asked.
	ErrNoCredential = errors.New("the client credential can't be read")
)

// State is where a source stands with its token endpoint.
type State int

const (
	// Waiting: no token yet, and no request has failed.
	Waiting State = iota
	// Refused: no token yet, and the last request failed.
	Refused
	// Serving: a token was issued, and no request has failed since.
	Serving
	// Failing: a token was issued, and the last request failed.
	Failing
)

// Issued reports whether a token was ever issued.
func (s State) Issued() bool { return s == Serving || s == Failing }

// Failed reports whether the last request failed.
func (s State) Failed() bool { return s == Refused || s == Failing }

// Outcome is how one token request ended: the values of
// kaddie_tools_token_refresh_total's outcome label.
type Outcome string

const (
	OutcomeSuccess Outcome = "success"
	// OutcomeHTTPStatus: the endpoint answered other than 200.
	OutcomeHTTPStatus Outcome = "http_status"
	// OutcomeInvalidResponse: a 200 that holds no usable Bearer token.
	OutcomeInvalidResponse Outcome = "invalid_response"
	// OutcomeRefused: the destination rules refused the request (§10.1).
	OutcomeRefused Outcome = "refused"
	// OutcomeRequestFailed: no answer, or one that couldn't be read.
	OutcomeRequestFailed Outcome = "request_failed"
)

// Event is one finished token request.
type Event struct {
	Outcome Outcome
	// Status is the HTTP status, 0 when there was no answer.
	Status int
	// Code is the answer's RFC 6749 §5.2 error code, or empty.
	Code string
	// Cause says why a request failed without a usable status.
	Cause string
	// State is the state after the request, and Changed says it differs from
	// the one before.
	State   State
	Changed bool
	// Recovered says a token arrived after requests had failed.
	Recovered bool
}

// Token is an access token and which one it is, so that a caller whose
// request was refused can say which token was refused.
type Token struct {
	Value string
	n     uint64
}

type Config struct {
	// Client is pinned to URL's origin.
	Client *egress.Client
	URL    *url.URL
	Scopes []string
	// Audience is sent when set.
	Audience string
	// InBody sends the client id and secret in the form (client_secret_post);
	// otherwise they go in the Authorization header (client_secret_basic).
	InBody bool
	// Timeout bounds one token request.
	Timeout time.Duration
	// Credential is the client id and secret now; ok is false while they
	// can't be read.
	Credential func() (id, secret string, ok bool)
	// Report is told of each finished request. It may be nil.
	Report func(Event)
	// Now is the clock; nil means time.Now.
	Now func() time.Time
	// BackoffMin and BackoffMax default to the constants.
	BackoffMin, BackoffMax time.Duration
}

type credential struct{ id, secret string }

// flight is one request in progress, which any number of callers wait for.
type flight struct {
	done  chan struct{}
	token Token
	err   error
}

// Tokens holds one source's token.
type Tokens struct {
	cfg Config

	mu      sync.Mutex
	state   State
	cred    credential
	token   Token // Value is empty when there is none to use
	expires time.Time
	issued  uint64
	flight  *flight

	// retry asks Run to request now, its backoff started over. failed tells
	// Run that a request failed.
	retry, failed chan struct{}
}

func New(cfg Config) *Tokens {
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.BackoffMin <= 0 {
		cfg.BackoffMin = BackoffMin
	}
	if cfg.BackoffMax <= 0 {
		cfg.BackoffMax = BackoffMax
	}
	return &Tokens{cfg: cfg, retry: make(chan struct{}, 1), failed: make(chan struct{}, 1)}
}

// State is the source's state now.
func (t *Tokens) State() State {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.state
}

// Get returns the cached token, or requests one. It fails with
// ErrTokenRequest, ErrNoCredential or ctx's error.
func (t *Tokens) Get(ctx context.Context) (Token, error) {
	t.mu.Lock()
	if !t.syncLocked() {
		t.mu.Unlock()
		return Token{}, ErrNoCredential
	}
	return t.useLocked(ctx)
}

// Refresh is Get after a source refused used: the cached token is dropped and
// a new one requested, unless another caller already replaced it.
func (t *Tokens) Refresh(ctx context.Context, used Token) (Token, error) {
	t.mu.Lock()
	if !t.syncLocked() {
		t.mu.Unlock()
		return Token{}, ErrNoCredential
	}
	if t.token.n == used.n {
		t.token = Token{}
	}
	return t.useLocked(ctx)
}

// useLocked returns the cached token or waits for a request. It unlocks t.mu.
func (t *Tokens) useLocked(ctx context.Context) (Token, error) {
	if t.state.Failed() {
		t.mu.Unlock()
		return Token{}, ErrTokenRequest
	}
	if t.token.Value != "" && t.cfg.Now().Before(t.expires.Add(-Margin)) {
		defer t.mu.Unlock()
		return t.token, nil
	}
	f := t.flyLocked()
	t.mu.Unlock()
	select {
	case <-f.done:
		return f.token, f.err
	case <-ctx.Done():
		return Token{}, ctx.Err()
	}
}

// Check reads the credential and drops the token if it changed, so that the
// new one is used from the next call.
func (t *Tokens) Check() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.syncLocked()
}

// Retry makes Run request a token now if it is waiting to, for when something
// the request needs came back or changed.
func (t *Tokens) Retry() { signal(t.retry) }

func signal(c chan struct{}) {
	select {
	case c <- struct{}{}:
	default:
	}
}

// syncLocked takes in the current credential. A different one drops the
// cached token, and the result of a request made with the old one is not
// kept. It reports false while the credential can't be read.
func (t *Tokens) syncLocked() bool {
	id, secret, ok := t.cfg.Credential()
	if !ok {
		return false
	}
	if c := (credential{id, secret}); c != t.cred {
		t.cred, t.token, t.flight = c, Token{}, nil
		signal(t.retry)
	}
	return true
}

// flyLocked joins the request in progress, or starts one.
func (t *Tokens) flyLocked() *flight {
	if t.flight == nil {
		f := &flight{done: make(chan struct{})}
		t.flight = f
		go t.run(f, t.cred)
	}
	return t.flight
}

func (t *Tokens) run(f *flight, c credential) {
	ctx, cancel := context.WithTimeout(context.Background(), t.cfg.Timeout)
	defer cancel()
	asked := t.cfg.Now()
	value, lifetime, ev := t.request(ctx, c)

	t.mu.Lock()
	ok := ev.Outcome == OutcomeSuccess
	if ok {
		t.issued++
		f.token = Token{Value: value, n: t.issued}
	} else {
		f.err = ErrTokenRequest
	}
	// A request made with a credential since replaced decides nothing.
	if t.flight == f {
		t.flight = nil
		before := t.state
		switch {
		case ok:
			t.state, t.token, t.expires = Serving, f.token, asked.Add(lifetime)
		case before.Issued():
			t.state, t.token = Failing, Token{}
		default:
			t.state = Refused
		}
		ev.Changed = t.state != before
		ev.Recovered = ok && before.Failed()
		if !ok {
			signal(t.failed)
		}
	}
	ev.State = t.state
	t.mu.Unlock()

	if t.cfg.Report != nil {
		t.cfg.Report(ev)
	}
	close(f.done)
}

// Run requests the first token, then retries while requests fail, until ctx
// ends. A Serving source's token is replaced by the calls that use it.
func (t *Tokens) Run(ctx context.Context) {
	delay := t.cfg.BackoffMin
	for ctx.Err() == nil {
		t.mu.Lock()
		readable := t.syncLocked()
		state := t.state
		t.mu.Unlock()
		switch {
		case !readable:
			select {
			case <-t.retry:
			case <-ctx.Done():
			}
			continue
		case state == Serving:
			delay = t.cfg.BackoffMin
			select {
			case <-t.failed:
			case <-ctx.Done():
			}
			continue
		case state.Failed():
			select {
			case <-t.retry:
				delay = t.cfg.BackoffMin
			case <-time.After(delay):
				delay = min(delay*2, t.cfg.BackoffMax)
			case <-ctx.Done():
				return
			}
		}
		t.mu.Lock()
		if !t.syncLocked() {
			t.mu.Unlock()
			continue
		}
		// The request about to be made takes in whatever asked for a retry
		// before it.
		select {
		case <-t.retry:
		default:
		}
		f := t.flyLocked()
		t.mu.Unlock()
		select {
		case <-f.done:
		case <-ctx.Done():
		}
	}
}

// errorCodes are RFC 6749 §5.2's: the only server text that reaches an Event.
var errorCodes = []string{"invalid_request", "invalid_client", "invalid_grant", "unauthorized_client", "unsupported_grant_type", "invalid_scope"}

// request sends one token request.
func (t *Tokens) request(ctx context.Context, c credential) (string, time.Duration, Event) {
	form := url.Values{"grant_type": {"client_credentials"}}
	if len(t.cfg.Scopes) > 0 {
		form.Set("scope", strings.Join(t.cfg.Scopes, " "))
	}
	if t.cfg.Audience != "" {
		form.Set("audience", t.cfg.Audience)
	}
	if t.cfg.InBody {
		form.Set("client_id", c.id)
		form.Set("client_secret", c.secret)
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, t.cfg.URL.String(), strings.NewReader(form.Encode()))
	if err != nil {
		return "", 0, Event{Outcome: OutcomeRequestFailed, Cause: "the request could not be built"}
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if !t.cfg.InBody {
		// RFC 6749 §2.3.1 form-encodes both before the base64.
		req.SetBasicAuth(url.QueryEscape(c.id), url.QueryEscape(c.secret))
	}
	resp, err := t.cfg.Client.Do(req)
	if err != nil {
		var ae *api.Error
		if errors.As(err, &ae) {
			return "", 0, Event{Outcome: OutcomeRefused, Cause: ae.Reason}
		}
		return "", 0, Event{Outcome: OutcomeRequestFailed, Cause: cause(err)}
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, maxResponseBytes+1))
	switch {
	case resp.StatusCode != http.StatusOK:
		return "", 0, Event{Outcome: OutcomeHTTPStatus, Status: resp.StatusCode, Code: errorCode(body)}
	case err != nil:
		return "", 0, Event{Outcome: OutcomeRequestFailed, Status: resp.StatusCode, Cause: cause(err)}
	}
	invalid := func(why string) (string, time.Duration, Event) {
		return "", 0, Event{Outcome: OutcomeInvalidResponse, Status: resp.StatusCode, Cause: why}
	}
	var answer struct {
		AccessToken string      `json:"access_token"`
		TokenType   string      `json:"token_type"`
		ExpiresIn   json.Number `json:"expires_in"`
	}
	switch {
	case len(body) > maxResponseBytes:
		return invalid("the answer is too large")
	case json.Unmarshal(body, &answer) != nil:
		return invalid("the answer is not a JSON token response")
	case answer.AccessToken == "":
		return invalid("the answer has no access_token")
	case !strings.EqualFold(answer.TokenType, "Bearer"):
		return invalid("the token_type is not Bearer")
	case slices.ContainsFunc([]byte(answer.AccessToken), func(b byte) bool { return b <= 0x20 || b >= 0x7f }):
		return invalid("the access_token can't be sent in a header")
	}
	lifetime := DefaultLifetime
	if answer.ExpiresIn != "" {
		seconds, err := answer.ExpiresIn.Float64()
		if err != nil {
			return invalid("expires_in is not a number")
		}
		lifetime = time.Duration(max(0, min(seconds, maxLifetime.Seconds())) * float64(time.Second))
	}
	return answer.AccessToken, lifetime, Event{Outcome: OutcomeSuccess, Status: resp.StatusCode}
}

func errorCode(body []byte) string {
	var answer struct {
		Error string `json:"error"`
	}
	if json.Unmarshal(body, &answer) != nil || !slices.Contains(errorCodes, answer.Error) {
		return ""
	}
	return answer.Error
}

// cause names a transport error without repeating it: its text can hold the
// URL's query or what the server sent.
func cause(err error) string {
	var (
		certErr *tls.CertificateVerificationError
		alert   tls.AlertError
		unknown x509.UnknownAuthorityError
		netErr  net.Error
		opErr   *net.OpError
	)
	switch {
	case errors.As(err, &netErr) && netErr.Timeout(), errors.Is(err, context.DeadlineExceeded):
		return "timed out"
	case errors.As(err, &certErr), errors.As(err, &unknown):
		return "the token endpoint's certificate was not accepted"
	case errors.As(err, &alert), errors.As(err, &opErr) && opErr.Op == "remote error":
		return "the token endpoint refused the TLS handshake"
	case errors.As(err, &opErr) && opErr.Op == "dial":
		return "could not connect"
	}
	return "the request failed"
}
