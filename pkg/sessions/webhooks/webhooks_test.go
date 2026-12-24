package webhooks

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kaddieorg/kaddie/pkg/sessions/triggers"
)

type delivery struct {
	path    string
	payload map[string]any
	raw     []byte
}

type fakeEvaluator struct {
	mu        sync.Mutex
	targets   map[string]triggers.WebhookTarget
	delivered []delivery
	lookups   int
	err       error
}

func (f *fakeEvaluator) LookupWebhook(path string) (triggers.WebhookTarget, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.lookups++
	t, ok := f.targets[path]
	return t, ok
}

func (f *fakeEvaluator) Deliver(_ context.Context, path string, payload map[string]any, raw []byte) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.delivered = append(f.delivered, delivery{path, payload, raw})
	return f.err
}

func (f *fakeEvaluator) count() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return len(f.delivered)
}

type fixture struct {
	eval    *fakeEvaluator
	h       *Handler
	dir     string
	metrics *Metrics
	now     time.Time
	serving bool
}

func newFixture(t *testing.T, limit int) *fixture {
	t.Helper()
	f := &fixture{
		eval: &fakeEvaluator{targets: map[string]triggers.WebhookTarget{
			"bearer": {Trigger: "t-bearer", AuthType: AuthBearer, SecretName: "bearer-secret"},
			"signed": {Trigger: "t-signed", AuthType: AuthHMAC, SecretName: "hmac-secret"},
		}},
		dir: t.TempDir(), metrics: NewMetrics(), now: time.Unix(1_700_000_000, 0), serving: true,
	}
	f.write(t, "bearer-secret", TokenKey, "s3cret-token")
	f.write(t, "hmac-secret", HMACKeyKey, "hmac-key")
	f.h = New(Config{
		Evaluator: f.eval, RateLimitPerMinute: limit, SecretsDir: f.dir, Metrics: f.metrics,
		Serving: func() bool { return f.serving }, Now: func() time.Time { return f.now },
	})
	return f
}

func (f *fixture) write(t *testing.T, secret, key, value string) {
	t.Helper()
	dir := filepath.Join(f.dir, secret)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, key), []byte(value), 0o600); err != nil {
		t.Fatal(err)
	}
}

func (f *fixture) do(method, target string, body io.Reader, headers map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(method, target, body)
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	return rec
}

func sign(key, body string) string {
	m := hmac.New(sha256.New, []byte(key))
	m.Write([]byte(body))
	return "sha256=" + hex.EncodeToString(m.Sum(nil))
}

func bearer(tok string) map[string]string { return map[string]string{"Authorization": "Bearer " + tok} }

func TestHT19_BearerAuth(t *testing.T) {
	f := newFixture(t, 60)
	for _, tc := range []struct {
		name    string
		headers map[string]string
		want    int
	}{
		{"good token", bearer("s3cret-token"), http.StatusAccepted},
		{"scheme is case-insensitive", map[string]string{"Authorization": "bearer s3cret-token"}, http.StatusAccepted},
		{"wrong token", bearer("s3cret-tokeN"), http.StatusUnauthorized},
		{"prefix of the token", bearer("s3cret"), http.StatusUnauthorized},
		{"token with extra bytes", bearer("s3cret-token-and-more"), http.StatusUnauthorized},
		{"empty token", bearer(""), http.StatusUnauthorized},
		{"no header", nil, http.StatusUnauthorized},
		{"another scheme", map[string]string{"Authorization": "Basic s3cret-token"}, http.StatusUnauthorized},
		{"a signature is no token", map[string]string{SignatureHeader: sign("s3cret-token", `{"name":"a"}`)}, http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do("POST", "/webhooks/bearer", strings.NewReader(`{"name":"a"}`), tc.headers)
			if rec.Code != tc.want {
				t.Errorf("status %d, want %d", rec.Code, tc.want)
			}
			if rec.Body.Len() != 0 {
				t.Errorf("body %q, want none", rec.Body)
			}
		})
	}
}

func TestHT19_BearerTokenFileNewlineIsIgnored(t *testing.T) {
	f := newFixture(t, 60)
	f.write(t, "bearer-secret", TokenKey, "s3cret-token\n")
	if rec := f.do("POST", "/webhooks/bearer", strings.NewReader(`{}`), bearer("s3cret-token")); rec.Code != http.StatusAccepted {
		t.Errorf("status %d, want 202", rec.Code)
	}
}

func TestHT19_HMACAuth(t *testing.T) {
	f := newFixture(t, 60)
	const body = `{"name":"a","n":1}`
	other := sha256.Sum256([]byte("x"))
	for _, tc := range []struct {
		name    string
		headers map[string]string
		body    string
		want    int
	}{
		{"good signature", map[string]string{SignatureHeader: sign("hmac-key", body)}, body, http.StatusAccepted},
		{"signature without the sha256= prefix", map[string]string{SignatureHeader: strings.TrimPrefix(sign("hmac-key", body), "sha256=")}, body, http.StatusAccepted},
		{"signed with another key", map[string]string{SignatureHeader: sign("nope", body)}, body, http.StatusUnauthorized},
		{"body changed after signing", map[string]string{SignatureHeader: sign("hmac-key", body)}, body + " ", http.StatusUnauthorized},
		{"missing signature", nil, body, http.StatusUnauthorized},
		{"not hex", map[string]string{SignatureHeader: "sha256=zz"}, body, http.StatusUnauthorized},
		{"wrong length", map[string]string{SignatureHeader: "sha256=" + hex.EncodeToString(other[:8])}, body, http.StatusUnauthorized},
		{"a bearer token is no signature", bearer("hmac-key"), body, http.StatusUnauthorized},
		{"empty body, signed", map[string]string{SignatureHeader: sign("hmac-key", "")}, "", http.StatusBadRequest},
		{"empty body, unsigned", nil, "", http.StatusUnauthorized},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := f.do("POST", "/webhooks/signed", strings.NewReader(tc.body), tc.headers); rec.Code != tc.want {
				t.Errorf("status %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestHT19_MissingSecretRefusesEveryRequest(t *testing.T) {
	f := newFixture(t, 60)
	for _, tc := range []struct{ secret, key string }{{"bearer-secret", TokenKey}, {"hmac-secret", HMACKeyKey}} {
		if err := os.Remove(filepath.Join(f.dir, tc.secret, tc.key)); err != nil {
			t.Fatal(err)
		}
	}
	body := `{"name":"a"}`
	if rec := f.do("POST", "/webhooks/bearer", strings.NewReader(body), bearer("")); rec.Code != http.StatusUnauthorized {
		t.Errorf("bearer with no token file: %d", rec.Code)
	}
	if rec := f.do("POST", "/webhooks/signed", strings.NewReader(body), map[string]string{SignatureHeader: sign("", body)}); rec.Code != http.StatusUnauthorized {
		t.Errorf("hmac with no key file: %d", rec.Code)
	}
	f.write(t, "bearer-secret", TokenKey, "")
	if rec := f.do("POST", "/webhooks/bearer", strings.NewReader(body), bearer("")); rec.Code != http.StatusUnauthorized {
		t.Errorf("an empty token file authenticates an empty token: %d", rec.Code)
	}
	if n := f.eval.count(); n != 0 {
		t.Errorf("%d deliveries, want none", n)
	}
	bearerGot := testutil.ToFloat64(f.metrics.requests.WithLabelValues("bearer", string(OutcomeSecretUnavailable)))
	signedGot := testutil.ToFloat64(f.metrics.requests.WithLabelValues("signed", string(OutcomeSecretUnavailable)))
	if bearerGot+signedGot != 3 {
		t.Errorf("secret_unavailable = %v on bearer and %v on signed, want 3 in all", bearerGot, signedGot)
	}
}

func TestHT19_SecretRotationNeedsNoRestart(t *testing.T) {
	f := newFixture(t, 60)
	do := func(tok string) int {
		return f.do("POST", "/webhooks/bearer", strings.NewReader(`{}`), bearer(tok)).Code
	}
	if do("s3cret-token") != http.StatusAccepted {
		t.Fatal("the first token is refused")
	}
	f.write(t, "bearer-secret", TokenKey, "rotated")
	if do("s3cret-token") != http.StatusUnauthorized || do("rotated") != http.StatusAccepted {
		t.Error("the rotated token isn't the only one accepted")
	}
}

func TestHT19_SecretNameCannotEscapeTheMount(t *testing.T) {
	f := newFixture(t, 60)
	if err := os.WriteFile(filepath.Join(f.dir, TokenKey), []byte("outside"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.eval.targets["escape"] = triggers.WebhookTarget{Trigger: "t", AuthType: AuthBearer, SecretName: ".."}
	if rec := f.do("POST", "/webhooks/escape", strings.NewReader(`{}`), bearer("outside")); rec.Code != http.StatusUnauthorized {
		t.Errorf("status %d, want 401", rec.Code)
	}
}

type countingBody struct {
	n, total int
}

func (c *countingBody) Read(p []byte) (int, error) {
	if c.n >= c.total {
		return 0, io.EOF
	}
	n := min(len(p), c.total-c.n)
	for i := range p[:n] {
		p[i] = 'x'
	}
	c.n += n
	return n, nil
}

func TestHT19_BodyOver64KiB(t *testing.T) {
	f := newFixture(t, 1000)
	jsonOf := func(n int) string {
		return `{"name":"a","pad":"` + strings.Repeat("x", n-len(`{"name":"a","pad":""}`)) + `"}`
	}
	exactly := jsonOf(MaxBodyBytes)
	over := jsonOf(MaxBodyBytes + 1)

	if rec := f.do("POST", "/webhooks/bearer", strings.NewReader(exactly), bearer("s3cret-token")); rec.Code != http.StatusAccepted {
		t.Errorf("64 KiB: %d, want 202", rec.Code)
	}
	if rec := f.do("POST", "/webhooks/bearer", strings.NewReader(over), bearer("s3cret-token")); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("64 KiB + 1: %d, want 413", rec.Code)
	}
	if rec := f.do("POST", "/webhooks/signed", strings.NewReader(over), map[string]string{SignatureHeader: sign("hmac-key", over)}); rec.Code != http.StatusRequestEntityTooLarge {
		t.Errorf("signed 64 KiB + 1: %d, want 413", rec.Code)
	}
	if got := string(f.eval.delivered[0].raw); got != exactly || len(f.eval.delivered) != 1 {
		t.Errorf("deliveries = %d, want only the 64 KiB one, as received", len(f.eval.delivered))
	}
}

func TestHT19_UnauthenticatedHugeBodyIsNotRead(t *testing.T) {
	const huge = 1 << 30
	for _, tc := range []struct {
		name, path string
		headers    map[string]string
		maxRead    int
	}{
		{"bearer with a bad token reads nothing", "bearer", bearer("bad"), 0},
		{"hmac without a signature reads nothing", "signed", nil, 0},
		{"hmac with a signature reads the cap and one byte", "signed", map[string]string{SignatureHeader: sign("hmac-key", "x")}, MaxBodyBytes + 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newFixture(t, 60)
			body := &countingBody{total: huge}
			req := httptest.NewRequest("POST", "/webhooks/"+tc.path, body)
			req.ContentLength = -1 // chunked: the length can't give the size away
			for k, v := range tc.headers {
				req.Header.Set(k, v)
			}
			rec := httptest.NewRecorder()
			f.h.ServeHTTP(rec, req)
			if rec.Code != http.StatusUnauthorized && rec.Code != http.StatusRequestEntityTooLarge {
				t.Errorf("status %d, want 401 or 413", rec.Code)
			}
			if body.n > tc.maxRead {
				t.Errorf("read %d bytes of a %d byte body, want at most %d", body.n, huge, tc.maxRead)
			}
			if f.eval.count() != 0 {
				t.Error("an unauthenticated request was delivered")
			}
		})
	}
}

func TestHT19_DeclaredLengthOverTheCapIsRefusedUnread(t *testing.T) {
	f := newFixture(t, 60)
	body := &countingBody{total: 10 << 20}
	req := httptest.NewRequest("POST", "/webhooks/bearer", body)
	req.ContentLength = int64(body.total)
	req.Header.Set("Authorization", "Bearer s3cret-token")
	rec := httptest.NewRecorder()
	f.h.ServeHTTP(rec, req)
	if rec.Code != http.StatusRequestEntityTooLarge || body.n != 0 {
		t.Errorf("status %d after reading %d bytes, want 413 after none", rec.Code, body.n)
	}
}

func TestHT19_RateLimitPerPath(t *testing.T) {
	f := newFixture(t, 3)
	post := func(path string) int {
		headers := bearer("s3cret-token")
		if path == "signed" {
			headers = map[string]string{SignatureHeader: sign("hmac-key", `{}`)}
		}
		return f.do("POST", "/webhooks/"+path, strings.NewReader(`{}`), headers).Code
	}
	for i := range 3 {
		if got := post("bearer"); got != http.StatusAccepted {
			t.Fatalf("request %d: %d, want 202", i+1, got)
		}
	}
	rec := f.do("POST", "/webhooks/bearer", strings.NewReader(`{}`), bearer("s3cret-token"))
	if rec.Code != http.StatusTooManyRequests || rec.Header().Get("Retry-After") == "" {
		t.Errorf("4th request: %d (Retry-After %q), want 429 with Retry-After", rec.Code, rec.Header().Get("Retry-After"))
	}
	if got := post("signed"); got != http.StatusAccepted {
		t.Errorf("another path is limited by the first one: %d", got)
	}
	f.now = f.now.Add(21 * time.Second)
	if got := post("bearer"); got != http.StatusAccepted {
		t.Errorf("after the refill: %d, want 202", got)
	}
	if got := post("bearer"); got != http.StatusTooManyRequests {
		t.Errorf("after using the refill: %d, want 429", got)
	}
}

func TestHT19_OnlyPostWebhooksPathIs404Elsewhere(t *testing.T) {
	f := newFixture(t, 60)
	f.eval.targets["bearer"] = triggers.WebhookTarget{Trigger: "t", AuthType: AuthBearer, SecretName: "bearer-secret"}
	for _, tc := range []struct {
		name, method, target string
	}{
		{"unknown path", "POST", "/webhooks/unknown"},
		{"invalid trigger's path is not served", "POST", "/webhooks/invalid"},
		{"GET", "GET", "/webhooks/bearer"},
		{"PUT", "PUT", "/webhooks/bearer"},
		{"HEAD", "HEAD", "/webhooks/bearer"},
		{"no path", "POST", "/webhooks/"},
		{"bare prefix", "POST", "/webhooks"},
		{"nested path", "POST", "/webhooks/bearer/extra"},
		{"another prefix", "POST", "/hooks/bearer"},
		{"API path", "POST", "/v1/sessions"},
		{"root", "POST", "/"},
		{"healthz", "GET", "/healthz"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := f.do(tc.method, tc.target, strings.NewReader(`{}`), bearer("s3cret-token"))
			if rec.Code != http.StatusNotFound {
				t.Errorf("status %d, want 404", rec.Code)
			}
		})
	}
	if f.eval.count() != 0 {
		t.Error("a request that got 404 was delivered")
	}
}

func TestHT19_StandbyAnswersNotLeaderBeforeLookingAnythingUp(t *testing.T) {
	f := newFixture(t, 60)
	f.serving = false
	rec := f.do("POST", "/webhooks/bearer", strings.NewReader(`{}`), bearer("s3cret-token"))
	if rec.Code != http.StatusServiceUnavailable || rec.Header().Get("Retry-After") != "1" {
		t.Errorf("status %d, Retry-After %q, want 503 and 1", rec.Code, rec.Header().Get("Retry-After"))
	}
	if rec := f.do("POST", "/webhooks/unknown", strings.NewReader(`{}`), bearer("s3cret-token")); rec.Code != http.StatusServiceUnavailable {
		t.Errorf("an unknown path on a standby: %d, want 503", rec.Code)
	}
	if rec := f.do("GET", "/webhooks/bearer", nil, nil); rec.Code != http.StatusNotFound {
		t.Errorf("a GET on a standby: %d, want 404", rec.Code)
	}
	f.eval.mu.Lock()
	lookups := f.eval.lookups
	f.eval.mu.Unlock()
	if lookups != 0 {
		t.Errorf("a standby looked up %d webhooks, want none", lookups)
	}
	f.serving = true
	if rec := f.do("POST", "/webhooks/bearer", strings.NewReader(`{}`), bearer("s3cret-token")); rec.Code != http.StatusAccepted {
		t.Errorf("once leading: %d, want 202", rec.Code)
	}
}

func TestHT19_PayloadMustBeAJSONObject(t *testing.T) {
	f := newFixture(t, 1000)
	for _, tc := range []struct {
		name, body string
		want       int
	}{
		{"object", `{"name":"a"}`, http.StatusAccepted},
		{"empty object", `{}`, http.StatusAccepted},
		{"array", `[1,2]`, http.StatusBadRequest},
		{"string", `"a"`, http.StatusBadRequest},
		{"number", `7`, http.StatusBadRequest},
		{"null", `null`, http.StatusBadRequest},
		{"not JSON", `name=a`, http.StatusBadRequest},
		{"truncated", `{"name":`, http.StatusBadRequest},
		{"two objects", `{} {}`, http.StatusBadRequest},
		{"empty", ``, http.StatusBadRequest},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if rec := f.do("POST", "/webhooks/bearer", strings.NewReader(tc.body), bearer("s3cret-token")); rec.Code != tc.want {
				t.Errorf("status %d, want %d", rec.Code, tc.want)
			}
		})
	}
}

func TestHT19_AcceptedDeliveryReachesTheEvaluatorAsReceived(t *testing.T) {
	f := newFixture(t, 60)
	const body = `{"name":"api-down", "labels": {"severity":"page"},  "n": 3}`
	rec := f.do("POST", "/webhooks/signed", strings.NewReader(body), map[string]string{SignatureHeader: sign("hmac-key", body)})
	if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Fatalf("status %d, body %q, want 202 and none", rec.Code, rec.Body)
	}
	if len(f.eval.delivered) != 1 {
		t.Fatalf("%d deliveries, want 1", len(f.eval.delivered))
	}
	d := f.eval.delivered[0]
	if d.path != "signed" || string(d.raw) != body || d.payload["name"] != "api-down" || d.payload["labels"].(map[string]any)["severity"] != "page" {
		t.Errorf("delivered %+v", d)
	}
}

func TestHT19_EvaluatorRefusalStillAnswers202(t *testing.T) {
	f := newFixture(t, 60)
	f.eval.err = triggers.ErrNotRunning
	rec := f.do("POST", "/webhooks/bearer", strings.NewReader(`{"name":"a"}`), bearer("s3cret-token"))
	if rec.Code != http.StatusAccepted || rec.Body.Len() != 0 {
		t.Errorf("status %d, body %q, want 202 and none", rec.Code, rec.Body)
	}
	f.eval.err = errors.New("anything")
	if rec := f.do("POST", "/webhooks/bearer", strings.NewReader(`{"name":"a"}`), bearer("s3cret-token")); rec.Code != http.StatusAccepted {
		t.Errorf("status %d, want 202", rec.Code)
	}
	if got := testutil.ToFloat64(f.metrics.requests.WithLabelValues("bearer", string(OutcomeDeliverFailed))); got != 2 {
		t.Errorf("deliver_failed = %v, want 2", got)
	}
}

func TestHT19_MetricsCountEachOutcome(t *testing.T) {
	f := newFixture(t, 2)
	reg := prometheus.NewRegistry()
	if err := f.metrics.Register(reg); err != nil {
		t.Fatal(err)
	}
	ok := func() { f.do("POST", "/webhooks/bearer", strings.NewReader(`{}`), bearer("s3cret-token")) }
	ok()
	ok()
	ok()
	f.do("POST", "/webhooks/signed", strings.NewReader(`{}`), nil)
	f.do("POST", "/webhooks/nope", strings.NewReader(`{}`), nil)
	big := bytes.NewReader(make([]byte, MaxBodyBytes+1))
	f.do("POST", "/webhooks/signed", big, map[string]string{SignatureHeader: sign("hmac-key", "")})
	f.serving = false
	f.do("POST", "/webhooks/bearer", strings.NewReader(`{}`), nil)
	// The path labels a series only where a valid trigger serves it.
	for _, tc := range []struct {
		path    string
		outcome Outcome
		want    float64
	}{
		{"bearer", OutcomeAccepted, 2},
		{"bearer", OutcomeRateLimited, 1},
		{"signed", OutcomeUnauthorized, 1},
		{"signed", OutcomeTooLarge, 1},
		{"", OutcomeNotFound, 1},
		{"", OutcomeNotLeader, 1},
		{"", OutcomeBadRequest, 0},
	} {
		if got := testutil.ToFloat64(f.metrics.requests.WithLabelValues(tc.path, string(tc.outcome))); got != tc.want {
			t.Errorf("path %q outcome %s = %v, want %v", tc.path, tc.outcome, got, tc.want)
		}
	}
	// One zero series per outcome without a path, then the four above.
	count := func() int {
		n, err := testutil.GatherAndCount(reg, "kaddie_sessions_webhook_requests_total")
		if err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := count(); n != len(outcomes)+4 {
		t.Errorf("series = %d, want %d", n, len(outcomes)+4)
	}
	f.metrics.Forget("bearer")
	f.metrics.Forget("")
	if n := count(); n != len(outcomes)+2 {
		t.Errorf("series after forgetting a path = %d, want %d", n, len(outcomes)+2)
	}
}

// deleteOnRead stands for a slow body: the path's last trigger goes while it
// is read.
type deleteOnRead struct {
	io.Reader
	delete func()
}

func (d *deleteOnRead) Read(p []byte) (int, error) {
	d.delete()
	return d.Reader.Read(p)
}

func TestARequestThatOutlivesItsTriggerDoesNotBringTheSeriesBack(t *testing.T) {
	f := newFixture(t, 2)
	body := &deleteOnRead{Reader: strings.NewReader(`{}`), delete: func() {
		f.eval.mu.Lock()
		delete(f.eval.targets, "signed")
		f.eval.mu.Unlock()
		f.metrics.Forget("signed")
	}}
	f.do("POST", "/webhooks/signed", body, map[string]string{SignatureHeader: sign("wrong-key", `{}`)})
	if n := f.metrics.requests.DeletePartialMatch(prometheus.Labels{"path": "signed"}); n != 0 {
		t.Errorf("%d series for a path no trigger serves", n)
	}
}
