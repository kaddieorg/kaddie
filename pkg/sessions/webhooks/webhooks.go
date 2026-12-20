// Package webhooks is the HTTP side of webhook triggers (Session Store §15.4):
// the handler of kaddie-sessions' dedicated webhook port. It authenticates a
// delivery against the trigger's mounted Secret and hands the parsed payload
// to the evaluator, which owns everything after that.
package webhooks

import (
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/time/rate"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/sessions/triggers"
)

const (
	// MaxBodyBytes is the largest body a delivery may carry (§15.4).
	MaxBodyBytes = 64 << 10
	// SecretsDir is where the chart mounts each Secret of
	// sessions.webhooks.secrets, as <SecretsDir>/<name>/<key>.
	SecretsDir = "/var/run/secrets/kaddie/webhooks" //nolint:gosec // a directory name, not a credential

	// SignatureHeader carries "sha256=<hex>", the HMAC-SHA256 of the body.
	SignatureHeader = "X-Kaddie-Signature"

	// Keys of a webhook Secret.
	TokenKey   = "token"
	HMACKeyKey = "hmacKey"

	AuthBearer v1alpha1.WebhookAuthType = "Bearer"
	AuthHMAC   v1alpha1.WebhookAuthType = "HMAC"

	pathPrefix = "/webhooks/"
)

// Evaluator is the part of the trigger evaluator the listener uses.
type Evaluator interface {
	LookupWebhook(path string) (triggers.WebhookTarget, bool)
	Deliver(ctx context.Context, path string, payload map[string]any, raw []byte) error
}

// Config wires a Handler.
type Config struct {
	Evaluator Evaluator
	// RateLimitPerMinute is the token bucket of each path: it allows that
	// many requests at once and refills at that rate.
	RateLimitPerMinute int
	// SecretsDir defaults to SecretsDir.
	SecretsDir string
	// Serving reports whether this process leads and is ready. A standby (or
	// a process still rebuilding, or draining) answers 503 with Retry-After,
	// as the session API does. Nil means always serving.
	Serving func() bool
	Metrics *Metrics
	Log     *slog.Logger
	// Now is for the rate limiter. Nil means time.Now.
	Now func() time.Time
}

// Handler serves POST /webhooks/{path} and nothing else.
type Handler struct {
	cfg Config
	log *slog.Logger

	mu       sync.Mutex
	limiters map[string]*rate.Limiter
}

func New(cfg Config) *Handler {
	if cfg.SecretsDir == "" {
		cfg.SecretsDir = SecretsDir
	}
	if cfg.Now == nil {
		cfg.Now = time.Now
	}
	if cfg.Log == nil {
		cfg.Log = slog.Default()
	}
	return &Handler{cfg: cfg, log: cfg.Log, limiters: map[string]*rate.Limiter{}}
}

func (h *Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	status, outcome := h.serve(r)
	h.cfg.Metrics.request(outcome)
	if status == http.StatusServiceUnavailable {
		w.Header().Set("Retry-After", "1")
	}
	if status == http.StatusTooManyRequests {
		w.Header().Set("Retry-After", strconv.Itoa(60/h.cfg.RateLimitPerMinute+1))
	}
	w.WriteHeader(status)
}

// serve answers with a bare status: the response is never an oracle for the
// controls behind it (§15.4), so no request gets a body.
func (h *Handler) serve(r *http.Request) (int, Outcome) {
	path, ok := strings.CutPrefix(r.URL.Path, pathPrefix)
	if !ok || path == "" || strings.Contains(path, "/") || r.Method != http.MethodPost {
		return http.StatusNotFound, OutcomeNotFound
	}
	if h.cfg.Serving != nil && !h.cfg.Serving() {
		return http.StatusServiceUnavailable, OutcomeNotLeader
	}
	target, ok := h.cfg.Evaluator.LookupWebhook(path)
	if !ok {
		return http.StatusNotFound, OutcomeNotFound
	}
	if !h.allow(path) {
		return http.StatusTooManyRequests, OutcomeRateLimited
	}

	bodyAuthentic, st, oc := h.authenticate(r, target)
	if st != 0 {
		return st, oc
	}
	body, st, oc := readBody(r)
	if st != 0 {
		return st, oc
	}
	if !bodyAuthentic(body) {
		return http.StatusUnauthorized, OutcomeUnauthorized
	}

	var payload map[string]any
	if err := json.Unmarshal(body, &payload); err != nil || payload == nil {
		return http.StatusBadRequest, OutcomeBadRequest
	}
	if err := h.cfg.Evaluator.Deliver(r.Context(), path, payload, body); err != nil {
		// The sender still gets 202: a refusal here (Halted, a stopping
		// loop) must not tell it anything about the controls.
		h.log.Warn("webhook delivery not queued", "trigger", target.Trigger, "error", err.Error())
		return http.StatusAccepted, OutcomeDeliverFailed
	}
	return http.StatusAccepted, OutcomeAccepted
}

// authenticate checks everything it can before the body is read, and returns
// a zero status and the check the body must still pass. A bearer request is
// authenticated by its header alone; an HMAC one is only once its body's MAC
// matches.
func (h *Handler) authenticate(r *http.Request, t triggers.WebhookTarget) (func(body []byte) bool, int, Outcome) {
	switch t.AuthType {
	case AuthBearer:
		if st, oc := h.bearer(r, t); st != 0 {
			return nil, st, oc
		}
		return func([]byte) bool { return true }, 0, ""
	case AuthHMAC:
		sig, ok := parseSignature(r.Header.Get(SignatureHeader))
		if !ok {
			return nil, http.StatusUnauthorized, OutcomeUnauthorized
		}
		key, err := h.secret(t.SecretName, HMACKeyKey)
		if err != nil {
			st, oc := h.unreadable(t, err)
			return nil, st, oc
		}
		return func(body []byte) bool {
			mac := hmac.New(sha256.New, key)
			mac.Write(body)
			return hmac.Equal(mac.Sum(nil), sig)
		}, 0, ""
	default:
		h.log.Warn("webhook trigger has an unknown auth type", "trigger", t.Trigger, "authType", string(t.AuthType))
		return nil, http.StatusUnauthorized, OutcomeUnauthorized
	}
}

// bearer checks the Authorization header against the token. It returns a
// zero status when the request is authenticated.
func (h *Handler) bearer(r *http.Request, t triggers.WebhookTarget) (int, Outcome) {
	token, err := h.secret(t.SecretName, TokenKey)
	if err != nil {
		return h.unreadable(t, err)
	}
	const scheme = "Bearer "
	got := r.Header.Get("Authorization")
	if len(got) < len(scheme) || !strings.EqualFold(got[:len(scheme)], scheme) {
		return http.StatusUnauthorized, OutcomeUnauthorized
	}
	// Trailing newlines are what `--from-file` leaves in the Secret; a header
	// value can't carry one, so the token never matches with it.
	want := strings.TrimRight(string(token), "\r\n")
	if !equalConstantTime([]byte(got[len(scheme):]), []byte(want)) {
		return http.StatusUnauthorized, OutcomeUnauthorized
	}
	return 0, ""
}

// unreadable is a Secret that is listed but absent or empty: nothing can
// authenticate, so every request is refused like an unauthenticated one, and
// the operator finds the reason in the log and the metric.
func (h *Handler) unreadable(t triggers.WebhookTarget, err error) (int, Outcome) {
	h.log.Warn("webhook Secret is not usable", "trigger", t.Trigger, "secret", t.SecretName, "error", err.Error())
	return http.StatusUnauthorized, OutcomeSecretUnavailable
}

// equalConstantTime hashes both sides first so that neither the content nor
// the length of the secret shows in the timing.
func equalConstantTime(a, b []byte) bool {
	ha, hb := sha256.Sum256(a), sha256.Sum256(b)
	return subtle.ConstantTimeCompare(ha[:], hb[:]) == 1 && len(b) > 0
}

// parseSignature reads "sha256=<hex>" (the prefix is optional) into the MAC
// bytes.
func parseSignature(v string) ([]byte, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "sha256=")
	sig, err := hex.DecodeString(v)
	return sig, err == nil && len(sig) == sha256.Size
}

// readBody reads at most MaxBodyBytes; one more byte means 413. It never
// reads the rest of an oversize body.
func readBody(r *http.Request) ([]byte, int, Outcome) {
	if r.ContentLength > MaxBodyBytes {
		return nil, http.StatusRequestEntityTooLarge, OutcomeTooLarge
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, MaxBodyBytes+1))
	switch {
	case err != nil:
		return nil, http.StatusBadRequest, OutcomeBadRequest
	case len(body) > MaxBodyBytes:
		return nil, http.StatusRequestEntityTooLarge, OutcomeTooLarge
	}
	return body, 0, ""
}

// secret reads <dir>/<name>/<key>. It reads the file on every request, so a
// rotated Secret takes effect when the kubelet refreshes the mount (about a
// minute) with no restart and no cache to expire. The cost is one small read
// per request that already passed the path lookup and the rate limit.
func (h *Handler) secret(name, key string) ([]byte, error) {
	if name == "" || name == "." || name == ".." || strings.ContainsAny(name, `/\`) {
		return nil, errors.New("invalid Secret name")
	}
	b, err := os.ReadFile(filepath.Join(h.cfg.SecretsDir, name, key)) //nolint:gosec // name is checked above to be one path element; key is a constant
	if err != nil {
		return nil, err
	}
	if len(b) == 0 {
		return nil, errors.New("key " + key + " is empty")
	}
	return b, nil
}

func (h *Handler) allow(path string) bool {
	h.mu.Lock()
	defer h.mu.Unlock()
	l := h.limiters[path]
	if l == nil {
		n := h.cfg.RateLimitPerMinute
		l = rate.NewLimiter(rate.Limit(float64(n)/60), n)
		h.limiters[path] = l
	}
	return l.AllowN(h.cfg.Now(), 1)
}
