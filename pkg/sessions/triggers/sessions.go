package triggers

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
)

// QueueSessions is the in-process Sessions: the same kill-switch and
// triggered.maxRunsPerDay checks as a human request, and nothing more
// granted for being in-process (harness §7.9).
type QueueSessions struct{ Sched *queue.Scheduler }

func requestID(instanceID string, fire int) string { return instanceID + "/" + strconv.Itoa(fire) }

func (q QueueSessions) Start(ctx context.Context, trigger, instanceID string, fire int, signal json.RawMessage) error {
	_, err := q.Sched.StartSession(ctx, queue.StartInput{
		Input: queue.Input{
			Source: session.SourceTrigger, Trigger: trigger, Signal: signal, ClientRequestID: requestID(instanceID, fire),
		},
		TriggerInstance: instanceID, Fire: fire,
	})
	return mapQueueError(err)
}

func (q QueueSessions) Resume(ctx context.Context, sessionID, trigger, instanceID string, fire int, signal json.RawMessage) error {
	_, err := q.Sched.PostInput(ctx, sessionID, queue.Input{
		Source: session.SourceTrigger, Trigger: trigger, Signal: signal, ClientRequestID: requestID(instanceID, fire),
	})
	return mapQueueError(err)
}

func mapQueueError(err error) error {
	switch {
	case errors.Is(err, queue.ErrHalted):
		return ErrHalted
	case errors.Is(err, queue.ErrBudget):
		return ErrBudget
	case errors.Is(err, journal.ErrNotFound):
		return ErrSessionGone
	}
	return err
}
