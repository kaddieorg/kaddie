package oauth_test

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/oauth"
)

const (
	testID     = "client id:with/odd+chars%"
	testSecret = "s3cr3t &=+:% é canary"
)

// rig is one Tokens against a TLS token endpoint, on a clock the test moves.
type rig struct {
	t      *testing.T
	tokens *oauth.Tokens

	requests atomic.Int32

	mu         sync.Mutex
	now        time.Time
	id, secret string
	readable   bool
	answer     func(n int32, w http.ResponseWriter, r *http.Request)
	events     []oauth.Event
	forms      []url.Values
	headers    []http.Header
	// hold, when set, keeps the endpoint from answering until it is closed.
	hold chan struct{}
}

func issue(lifetime string) func(int32, http.ResponseWriter, *http.Request) {
	return func(n int32, w http.ResponseWriter, _ *http.Request) {
		_, _ = fmt.Fprintf(w, `{"access_token":"token-%d","token_type":"Bearer"%s}`, n, lifetime)
	}
}

func status(code int, body string) func(int32, http.ResponseWriter, *http.Request) {
	return func(_ int32, w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(code)
		_, _ = w.Write([]byte(body))
	}
}

func newRig(t *testing.T, edit ...func(*oauth.Config)) *rig {
	t.Helper()
	r := &rig{t: t, now: time.Unix(1_800_000_000, 0), id: testID, secret: testSecret, readable: true, answer: issue(`,"expires_in":3600`)}
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		n := r.requests.Add(1)
		_ = req.ParseForm()
		r.mu.Lock()
		r.forms = append(r.forms, req.PostForm)
		r.headers = append(r.headers, req.Header.Clone())
		answer, hold := r.answer, r.hold
		r.mu.Unlock()
		if hold != nil {
			<-hold
		}
		answer(n, w, req)
	}))
	t.Cleanup(srv.Close)
	u, _ := url.Parse(srv.URL + "/token")
	client, err := egress.New(egress.Config{URL: u, AllowLoopback: true,
		CA: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})})
	if err != nil {
		t.Fatal(err)
	}
	cfg := oauth.Config{
		Client: client, URL: u, Timeout: 5 * time.Second,
		Credential: func() (string, string, bool) {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.id, r.secret, r.readable
		},
		Report: func(e oauth.Event) {
			r.mu.Lock()
			defer r.mu.Unlock()
			r.events = append(r.events, e)
		},
		Now: func() time.Time {
			r.mu.Lock()
			defer r.mu.Unlock()
			return r.now
		},
		BackoffMin: 5 * time.Millisecond, BackoffMax: 20 * time.Millisecond,
	}
	for _, e := range edit {
		e(&cfg)
	}
	r.tokens = oauth.New(cfg)
	return r
}

func (r *rig) set(f func()) {
	r.mu.Lock()
	defer r.mu.Unlock()
	f()
}

func (r *rig) advance(d time.Duration) { r.set(func() { r.now = r.now.Add(d) }) }

func (r *rig) run() {
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	go func() { defer close(done); r.tokens.Run(ctx) }()
	r.t.Cleanup(func() { cancel(); <-done })
}

func (r *rig) get() (string, error) {
	r.t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	tok, err := r.tokens.Get(ctx)
	return tok.Value, err
}

func (r *rig) want(token string, requests int32) {
	r.t.Helper()
	got, err := r.get()
	if err != nil || got != token || r.requests.Load() != requests {
		r.t.Fatalf("Get = %q, %v after %d requests, want %q after %d", got, err, r.requests.Load(), token, requests)
	}
}

func eventually(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for deadline := time.Now().Add(5 * time.Second); !cond(); time.Sleep(time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("never: " + what)
		}
	}
}

func TestTT20_ATokenIsCachedUntil60sBeforeItExpires(t *testing.T) {
	for name, tc := range map[string]struct {
		expiresIn string
		usable    time.Duration
	}{
		"expires_in":                  {`,"expires_in":3600`, 3540 * time.Second},
		"expires_in as a string":      {`,"expires_in":"600"`, 540 * time.Second},
		"no expires_in means 5m":      {``, 4 * time.Minute},
		"shorter than the margin":     {`,"expires_in":30`, 0},
		"an absurd expires_in clamps": {`,"expires_in":1e30`, 365*24*time.Hour - time.Minute},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.answer = issue(tc.expiresIn)
			r.want("token-1", 1)
			if tc.usable == 0 {
				r.want("token-2", 2)
				return
			}
			r.advance(tc.usable - time.Second)
			r.want("token-1", 1)
			r.advance(time.Second)
			r.want("token-2", 2)
		})
	}
}

func TestTT20_ConcurrentCallsShareOneRequest(t *testing.T) {
	r := newRig(t)
	hold := make(chan struct{})
	r.hold = hold
	// One caller gives up while the request is in flight.
	quit, cancel := context.WithCancel(context.Background())
	gaveUp := make(chan error, 1)
	go func() { _, err := r.tokens.Get(quit); gaveUp <- err }()
	eventually(t, "the request starts", func() bool { return r.requests.Load() == 1 })
	var wg sync.WaitGroup
	got := make([]string, 20)
	for i := range got {
		wg.Add(1)
		go func() { defer wg.Done(); got[i], _ = r.get() }()
	}
	cancel()
	if err := <-gaveUp; !errors.Is(err, context.Canceled) {
		t.Fatalf("the caller that gave up got %v", err)
	}
	close(hold)
	wg.Wait()
	for _, v := range got {
		if v != "token-1" {
			t.Fatalf("callers got %q", got)
		}
	}
	if n := r.requests.Load(); n != 1 {
		t.Fatalf("%d requests, want 1", n)
	}
}

func TestTT20_ConcurrentRefusalsOfOneTokenMakeOneRefresh(t *testing.T) {
	r := newRig(t)
	first, err := r.tokens.Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	got := make([]string, 30)
	for i := range got {
		wg.Add(1)
		go func() {
			defer wg.Done()
			tok, _ := r.tokens.Refresh(context.Background(), first)
			got[i] = tok.Value
		}()
	}
	wg.Wait()
	for _, v := range got {
		if v != "token-2" {
			t.Fatalf("refreshes got %q", got)
		}
	}
	// A refusal that names a token already replaced asks for nothing.
	if tok, err := r.tokens.Refresh(context.Background(), first); err != nil || tok.Value != "token-2" || r.requests.Load() != 2 {
		t.Fatalf("late refresh = %q, %v after %d requests", tok.Value, err, r.requests.Load())
	}
}

func TestTT20_AFailedRequestFailsCallsAtOnceAndRunRecovers(t *testing.T) {
	r := newRig(t)
	r.answer = status(500, "")
	if _, err := r.get(); !errors.Is(err, oauth.ErrTokenRequest) || r.tokens.State() != oauth.Refused {
		t.Fatalf("err %v, state %v", err, r.tokens.State())
	}
	for range 5 {
		if _, err := r.get(); !errors.Is(err, oauth.ErrTokenRequest) {
			t.Fatal(err)
		}
	}
	if n := r.requests.Load(); n != 1 {
		t.Fatalf("%d requests while failed and with no Run, want 1", n)
	}
	r.run()
	eventually(t, "Run retries", func() bool { return r.requests.Load() >= 4 })
	r.set(func() { r.answer = issue("") })
	eventually(t, "Run recovers with no call", func() bool { return r.tokens.State() == oauth.Serving })
	n := r.requests.Load()
	if _, err := r.get(); err != nil || r.requests.Load() != n {
		t.Fatalf("after recovery: %v, %d requests, had %d", err, r.requests.Load(), n)
	}
	// Failing after serving: the refresh after a refusal fails.
	tok, _ := r.tokens.Get(context.Background())
	r.set(func() { r.answer = status(503, "") })
	if _, err := r.tokens.Refresh(context.Background(), tok); !errors.Is(err, oauth.ErrTokenRequest) || r.tokens.State() != oauth.Failing {
		t.Fatalf("refresh: %v, state %v", err, r.tokens.State())
	}
	r.set(func() { r.answer = issue("") })
	eventually(t, "Run recovers a served source", func() bool { return r.tokens.State() == oauth.Serving })
}

func TestTT20_RunRequestsTheFirstTokenOnceTheCredentialCanBeRead(t *testing.T) {
	r := newRig(t)
	r.readable = false
	r.run()
	if _, err := r.get(); !errors.Is(err, oauth.ErrNoCredential) {
		t.Fatal(err)
	}
	time.Sleep(20 * time.Millisecond)
	if n := r.requests.Load(); n != 0 || r.tokens.State() != oauth.Waiting {
		t.Fatalf("%d requests with no credential", n)
	}
	r.set(func() { r.readable = true })
	r.tokens.Retry()
	eventually(t, "Run gets the first token", func() bool { return r.tokens.State() == oauth.Serving })
}

func TestTT20_ARotatedCredentialDropsTheToken(t *testing.T) {
	r := newRig(t)
	r.want("token-1", 1)
	r.set(func() { r.secret = "rotated" })
	r.tokens.Check()
	r.want("token-2", 2)
	req := &http.Request{Header: r.headers[1]}
	if u, p, _ := req.BasicAuth(); u != url.QueryEscape(testID) || p != "rotated" {
		t.Fatalf("the refresh sent %q %q", u, p)
	}
}

// A request made with the old secret that fails after the rotation must not
// put the source into the failed state.
func TestTT20_AResultForAReplacedCredentialIsNotKept(t *testing.T) {
	r := newRig(t)
	hold := make(chan struct{})
	r.hold, r.answer = hold, status(401, "")
	old := make(chan error, 1)
	go func() { _, err := r.get(); old <- err }()
	eventually(t, "the request starts", func() bool { return r.requests.Load() == 1 })
	r.set(func() { r.secret = "rotated" })
	r.tokens.Check()
	close(hold)
	if err := <-old; !errors.Is(err, oauth.ErrTokenRequest) {
		t.Fatal(err)
	}
	if s := r.tokens.State(); s != oauth.Waiting {
		t.Fatalf("state %v after a stale failure, want Waiting", s)
	}
}

func TestTT20_TheTokenRequest(t *testing.T) {
	for _, inBody := range []bool{false, true} {
		t.Run(fmt.Sprintf("client_secret_post=%v", inBody), func(t *testing.T) {
			r := newRig(t, func(c *oauth.Config) {
				c.InBody, c.Scopes, c.Audience = inBody, []string{"metrics_read", "logs_read"}, "https://api.example.com"
			})
			r.want("token-1", 1)
			form, h := r.forms[0], r.headers[0]
			if form.Get("grant_type") != "client_credentials" || form.Get("scope") != "metrics_read logs_read" || form.Get("audience") != "https://api.example.com" {
				t.Fatalf("form %v", form)
			}
			if h.Get("Content-Type") != "application/x-www-form-urlencoded" {
				t.Fatalf("Content-Type %q", h.Get("Content-Type"))
			}
			if inBody {
				if form.Get("client_id") != testID || form.Get("client_secret") != testSecret || h.Get("Authorization") != "" {
					t.Fatalf("form %v, Authorization %q", form, h.Get("Authorization"))
				}
				return
			}
			want := "Basic " + base64.StdEncoding.EncodeToString([]byte("client+id%3Awith%2Fodd%2Bchars%25:s3cr3t+%26%3D%2B%3A%25+%C3%A9+canary"))
			if h.Get("Authorization") != want || form.Has("client_id") || form.Has("client_secret") {
				t.Fatalf("Authorization %q, want %q; form %v", h.Get("Authorization"), want, form)
			}
		})
	}
}

func TestTT20_AnswersThatGiveNoToken(t *testing.T) {
	const leak = "do-not-repeat-this"
	ok := func(body string) func(int32, http.ResponseWriter, *http.Request) { return status(200, body) }
	for name, tc := range map[string]struct {
		answer  func(int32, http.ResponseWriter, *http.Request)
		outcome oauth.Outcome
		status  int
		code    string
	}{
		"401 with a code":       {status(401, `{"error":"invalid_client","error_description":"`+leak+`"}`), oauth.OutcomeHTTPStatus, 401, "invalid_client"},
		"an unlisted code":      {status(400, `{"error":"`+leak+`"}`), oauth.OutcomeHTTPStatus, 400, ""},
		"201":                   {status(201, `{"access_token":"a","token_type":"Bearer"}`), oauth.OutcomeHTTPStatus, 201, ""},
		"not JSON":              {ok(leak), oauth.OutcomeInvalidResponse, 200, ""},
		"no access_token":       {ok(`{"token_type":"Bearer","note":"` + leak + `"}`), oauth.OutcomeInvalidResponse, 200, ""},
		"no token_type":         {ok(`{"access_token":"a"}`), oauth.OutcomeInvalidResponse, 200, ""},
		"a MAC token":           {ok(`{"access_token":"a","token_type":"mac"}`), oauth.OutcomeInvalidResponse, 200, ""},
		"a token with a CR":     {ok(`{"access_token":"a\r\nX-Evil: 1","token_type":"Bearer"}`), oauth.OutcomeInvalidResponse, 200, ""},
		"expires_in not a num":  {ok(`{"access_token":"a","token_type":"Bearer","expires_in":true}`), oauth.OutcomeInvalidResponse, 200, ""},
		"an oversized response": {ok(`{"access_token":"a","token_type":"Bearer","x":"` + strings.Repeat("x", 70<<10) + `"}`), oauth.OutcomeInvalidResponse, 200, ""},
		"a cross-origin redirect": {func(_ int32, w http.ResponseWriter, r *http.Request) {
			http.Redirect(w, r, "https://elsewhere.example/token", http.StatusTemporaryRedirect)
		}, oauth.OutcomeRefused, 0, ""},
		"a dropped connection": {func(int32, http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }, oauth.OutcomeRequestFailed, 0, ""},
	} {
		t.Run(name, func(t *testing.T) {
			r := newRig(t)
			r.answer = tc.answer
			_, err := r.get()
			if !errors.Is(err, oauth.ErrTokenRequest) || err.Error() != oauth.ErrTokenRequest.Error() {
				t.Fatalf("err = %v", err)
			}
			eventually(t, "reported", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.events) == 1 })
			e := r.events[0]
			if e.Outcome != tc.outcome || e.Status != tc.status || e.Code != tc.code || !e.Changed || e.State != oauth.Refused {
				t.Fatalf("event %+v", e)
			}
			raw, _ := json.Marshal(e)
			for _, secret := range []string{leak, "canary", "elsewhere"} {
				if strings.Contains(string(raw), secret) {
					t.Fatalf("the event holds %q: %s", secret, raw)
				}
			}
		})
	}
}

func TestTT20_ARequestPastTheTimeoutFails(t *testing.T) {
	r := newRig(t, func(c *oauth.Config) { c.Timeout = 30 * time.Millisecond })
	hold := make(chan struct{})
	r.hold = hold
	t.Cleanup(func() { close(hold) })
	if _, err := r.get(); !errors.Is(err, oauth.ErrTokenRequest) {
		t.Fatal(err)
	}
	eventually(t, "reported", func() bool { r.mu.Lock(); defer r.mu.Unlock(); return len(r.events) == 1 })
	if e := r.events[0]; e.Outcome != oauth.OutcomeRequestFailed || e.Cause != "timed out" {
		t.Fatalf("event %+v", e)
	}
}
