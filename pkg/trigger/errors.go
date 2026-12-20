// Package trigger is the pure core of the trigger evaluator (harness §7,
// Session Store §15): CEL environments, `for` holds, subjects and instance
// IDs, instance transitions, signals and cron schedules. It never talks to
// the API server; the evaluator in pkg/sessions/triggers supplies reads
// through the interfaces declared here.
package trigger

import (
	"errors"
	"fmt"
)

// Source is where a trigger's matches come from.
type Source string

const (
	SourceWatch    Source = "watch"
	SourceSchedule Source = "schedule"
	SourceWebhook  Source = "webhook"
)

// Suppression is a reason a match started nothing. The strings are metric
// label values and keys of status.suppressedToday.
type Suppression string

const (
	SuppressCooldown      Suppression = "Cooldown"
	SuppressBudget        Suppression = "Budget"
	SuppressHalted        Suppression = "Halted"
	SuppressSessionGone   Suppression = "SessionGone"
	SuppressInstanceLimit Suppression = "InstanceLimit"
	SuppressMissingName   Suppression = "MissingName"
)

// InvalidReason is the reason of a Valid: False condition.
type InvalidReason string

const (
	InvalidExpression InvalidReason = "InvalidExpression"
	InvalidSchedule   InvalidReason = "InvalidSchedule"
	Unreadable        InvalidReason = "Unreadable"
	WebhooksDisabled  InvalidReason = "WebhooksDisabled"
	DuplicatePath     InvalidReason = "DuplicatePath"
	SecretNotMounted  InvalidReason = "SecretNotMounted"
)

// InvalidError says why a trigger cannot be evaluated.
type InvalidError struct {
	Reason  InvalidReason
	Message string
	Err     error
}

func (e *InvalidError) Error() string {
	return fmt.Sprintf("%s: %s", e.Reason, e.Message)
}

func (e *InvalidError) Unwrap() error { return e.Err }

func invalidf(reason InvalidReason, cause error, format string, args ...any) *InvalidError {
	return &InvalidError{Reason: reason, Message: fmt.Sprintf(format, args...), Err: cause}
}

var (
	// ErrOverLimit is an expression that ran past the cost limit or the
	// timeout. It always arrives wrapped in an InvalidError, so the trigger
	// is invalid rather than slow.
	ErrOverLimit = errors.New("expression exceeded the cost limit or timeout")
	// ErrTransient is an owner lookup that failed for a reason that says
	// nothing about the trigger (not a 403 or 404). The evaluation is
	// skipped and retried on the next event or resync.
	ErrTransient = errors.New("transient lookup failure")
	// ErrUnreadable is a 403 or 404 on a lookup: the object is not there or
	// not readable with the agent's role.
	ErrUnreadable = errors.New("object unreadable")
)
