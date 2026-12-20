package server

import (
	"context"
	"encoding/json"
	"errors"
	"math"
	"net/http"
	"strconv"
	"time"

	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
	"github.com/kaddieorg/kaddie/pkg/sessions/quota"
	"github.com/kaddieorg/kaddie/pkg/sessions/triggers"
)

// ErrNotLeader and ErrNotReady are what the lifecycle gate answers: this
// process is not the leader (or is handing over), or is still rebuilding.
var (
	ErrNotLeader = errors.New("not the leader")
	ErrNotReady  = errors.New("rebuild in progress")
)

var errInvalidArgument = queue.ErrInvalidArgument

var errTooLargeBody = journal.ErrTooLarge

// Error codes of Session Store §7.2.
const (
	CodeInvalidArgument       = "InvalidArgument"
	CodeUnauthenticated       = "Unauthenticated"
	CodeForbidden             = "Forbidden"
	CodeVisibilityDenied      = "VisibilityDenied"
	CodeNotFound              = "NotFound"
	CodeInvalidState          = "InvalidState"
	CodeHalted                = "Halted"
	CodeStaleLease            = "StaleLease"
	CodeTooLarge              = "TooLarge"
	CodeSessionTooLarge       = "SessionTooLarge"
	CodeInvalidRecord         = "InvalidRecord"
	CodeQuotaExceeded         = "QuotaExceeded"
	CodeNotLeader             = "NotLeader"
	CodeNotReady              = "NotReady"
	CodeStoreUnavailable      = "StoreUnavailable"
	CodeAuthorizerUnavailable = "AuthorizerUnavailable"
	// CodeInternal is outside §7.2: an error no package here declares.
	CodeInternal = "Internal"
)

type rule struct {
	target     error
	code       string
	status     int
	retryable  bool
	retryAfter bool
}

var errorTable = []rule{
	{target: ErrNotLeader, code: CodeNotLeader, status: http.StatusServiceUnavailable, retryable: true, retryAfter: true},
	{target: journal.ErrLostLeadership, code: CodeNotLeader, status: http.StatusServiceUnavailable, retryable: true, retryAfter: true},
	{target: ErrNotReady, code: CodeNotReady, status: http.StatusServiceUnavailable, retryable: true, retryAfter: true},
	{target: triggers.ErrNotRunning, code: CodeNotReady, status: http.StatusServiceUnavailable, retryable: true, retryAfter: true},
	{target: authn.ErrUnauthenticated, code: CodeUnauthenticated, status: http.StatusUnauthorized},
	{target: authn.ErrVisibilityDenied, code: CodeVisibilityDenied, status: http.StatusForbidden},
	{target: authn.ErrForbidden, code: CodeForbidden, status: http.StatusForbidden},
	{target: authn.ErrAuthorizerUnavailable, code: CodeAuthorizerUnavailable, status: http.StatusServiceUnavailable, retryable: true},
	{target: queue.ErrInvalidArgument, code: CodeInvalidArgument, status: http.StatusBadRequest},
	{target: journal.ErrNotFound, code: CodeNotFound, status: http.StatusNotFound},
	{target: queue.ErrHalted, code: CodeHalted, status: http.StatusConflict},
	{target: queue.ErrStaleLease, code: CodeStaleLease, status: http.StatusConflict},
	{target: queue.ErrInvalidState, code: CodeInvalidState, status: http.StatusConflict},
	{target: journal.ErrExists, code: CodeInvalidState, status: http.StatusConflict},
	{target: journal.ErrSessionTooLarge, code: CodeSessionTooLarge, status: http.StatusRequestEntityTooLarge},
	{target: journal.ErrTooLarge, code: CodeTooLarge, status: http.StatusRequestEntityTooLarge},
	{target: session.ErrInvalidRecord, code: CodeInvalidRecord, status: http.StatusUnprocessableEntity},
	{target: quota.ErrExceeded, code: CodeQuotaExceeded, status: http.StatusTooManyRequests, retryAfter: true},
	{target: queue.ErrBudget, code: CodeQuotaExceeded, status: http.StatusTooManyRequests, retryAfter: true},
	{target: journal.ErrStoreUnavailable, code: CodeStoreUnavailable, status: http.StatusServiceUnavailable, retryable: true},
	{target: session.ErrIntegrity, code: CodeStoreUnavailable, status: http.StatusServiceUnavailable, retryable: true},
	{target: context.DeadlineExceeded, code: CodeStoreUnavailable, status: http.StatusServiceUnavailable, retryable: true},
	{target: context.Canceled, code: CodeStoreUnavailable, status: http.StatusServiceUnavailable, retryable: true},
}

var internalRule = rule{code: CodeInternal, status: http.StatusInternalServerError}

func classify(err error) rule {
	for _, r := range errorTable {
		if errors.Is(err, r.target) {
			return r
		}
	}
	return internalRule
}

// Code returns the §7.2 code err maps to.
func Code(err error) string { return classify(err).code }

const maxMessageBytes = 300

func message(r rule, err error) string {
	if r.status >= 500 && r.code != CodeNotLeader && r.code != CodeNotReady {
		return r.code
	}
	m := err.Error()
	if len(m) > maxMessageBytes {
		m = m[:maxMessageBytes]
	}
	return m
}

func writeError(w http.ResponseWriter, err error) rule {
	r := classify(err)
	if r.retryAfter {
		w.Header().Set("Retry-After", retryAfterSeconds(err))
	}
	writeJSON(w, r.status, agentwire.ErrorBody{Error: agentwire.ErrorDetail{Code: r.code, Message: message(r, err), Retryable: r.retryable}})
	return r
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

func notFoundBody() agentwire.ErrorBody {
	return agentwire.ErrorBody{Error: agentwire.ErrorDetail{Code: CodeNotFound, Message: "not found"}}
}

func retryAfterSeconds(err error) string {
	var w interface{ RetryAfter() time.Duration }
	if errors.As(err, &w) {
		return strconv.Itoa(max(1, int(math.Ceil(w.RetryAfter().Seconds()))))
	}
	return "1"
}
