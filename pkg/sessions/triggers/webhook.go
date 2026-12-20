package triggers

import (
	"context"
	"slices"
	"time"

	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// LookupWebhook answers the webhook listener: the target of a path, only while its
// trigger is Valid. It is safe to call from any goroutine.
func (e *Evaluator) LookupWebhook(path string) (WebhookTarget, bool) {
	t, ok := (*e.webhooks.Load())[path]
	return t, ok
}

// Deliver hands one authenticated webhook delivery to the loop. payload is
// the parsed body and raw the bytes as received. The caller answers 202
// whatever happens next.
func (e *Evaluator) Deliver(ctx context.Context, path string, payload map[string]any, raw []byte) error {
	return e.post(ctx, func() { e.deliver(path, payload, raw) })
}

func (e *Evaluator) publishWebhooks() {
	m := map[string]WebhookTarget{}
	for _, ts := range e.triggers {
		if ts.active && ts.comp != nil && ts.comp.Source == trigger.SourceWebhook {
			m[ts.spec.Webhook.Path] = WebhookTarget{Trigger: ts.name, AuthType: ts.spec.Webhook.Auth.Type, SecretName: ts.spec.Webhook.Auth.SecretName}
		}
	}
	e.webhooks.Store(&m)
}

func (e *Evaluator) checkWebhook(ts *tstate) *trigger.InvalidError {
	w := ts.spec.Webhook
	switch {
	case !e.cfg.WebhooksEnabled:
		return &trigger.InvalidError{Reason: trigger.WebhooksDisabled, Message: "webhooks are disabled: set sessions.webhooks.enabled"}
	case e.pathTaken(ts):
		return &trigger.InvalidError{Reason: trigger.DuplicatePath, Message: "another trigger serves webhook path " + w.Path}
	case !slices.Contains(e.cfg.WebhookSecrets, w.Auth.SecretName):
		return &trigger.InvalidError{Reason: trigger.SecretNotMounted, Message: "Secret " + w.Auth.SecretName + " is not in sessions.webhooks.secrets"}
	}
	return nil
}

func (e *Evaluator) pathTaken(ts *tstate) bool {
	for _, o := range e.triggers {
		if o != ts && webhookPath(o.spec) == ts.spec.Webhook.Path {
			return true
		}
	}
	return false
}

// revalidateWebhooks re-checks every other trigger sharing ts's path, since
// a duplicate makes both invalid.
func (e *Evaluator) revalidateWebhooks(ts *tstate) {
	if path := webhookPath(ts.spec); path != "" {
		e.revalidatePath(path, ts)
	}
}

func (e *Evaluator) revalidatePath(path string, except *tstate) {
	for _, o := range e.triggers {
		if o != except && webhookPath(o.spec) == path && o.compErr == nil {
			e.revalidate(o)
		}
	}
}

func (e *Evaluator) deliver(path string, payload map[string]any, raw []byte) {
	var ts *tstate
	for _, o := range e.triggers {
		if o.active && o.comp.Source == trigger.SourceWebhook && o.spec.Webhook.Path == path {
			ts = o
		}
	}
	if ts == nil {
		return
	}
	if !e.running() {
		e.count(ts, trigger.SuppressHalted)
		return
	}
	when, err := ts.comp.WebhookWhen(e.ctx, payload)
	if err != nil {
		if e.ctx.Err() == nil {
			e.invalidate(ts, err)
		}
		return
	}
	name, ok := ts.comp.WebhookSubject(e.ctx, payload)
	if !ok {
		e.count(ts, trigger.SuppressMissingName)
		return
	}
	sub := trigger.Subject{Name: name}
	id := trigger.InstanceID(ts.name, ts.uid, ts.mode, sub)
	if !when {
		e.clearInstance(id)
		return
	}
	now := e.now()
	sig := trigger.Signal{Trigger: ts.name, Goal: ts.spec.Session.Goal, MatchedAt: now}.WithWebhook(name, raw)
	if o := e.fire(ts, fireReq{id: id, subject: sub, sig: sig}, now); o.suppressed != "" {
		e.count(ts, o.suppressed)
	}
}

// expire clears the firing instances of a webhook trigger that fired
// expireAfter ago and that no delivery has cleared, and those a mode change
// left behind while the kill switch kept it from clearing them.
func (e *Evaluator) expire(ts *tstate, now time.Time) {
	e.clearOtherMode(ts)
	for _, id := range e.idx.firingIDs(ts.uid, ts.mode) {
		in := e.idx.firing(id)
		if in != nil && in.LastFired != nil && now.Sub(*in.LastFired) >= ts.comp.ExpireAfter {
			e.clearInstance(id)
		}
	}
}
