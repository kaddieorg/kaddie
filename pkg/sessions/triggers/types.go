// Package triggers is the trigger evaluator of kaddie-sessions (Session
// Store §15, harness §7): deterministic code in the leader that turns
// SRETrigger objects into trigger instances, sessions and signals. Its only
// cluster write is sretriggers/status. One goroutine owns all evaluator
// state; everything else reaches it through the loop.
package triggers

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime/schema"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

var (
	// ErrHalted is Sessions.Start or Resume refused by the kill switch.
	ErrHalted = errors.New("triggers: halted")
	// ErrBudget is Sessions.Start refused by triggered.maxRunsPerDay.
	ErrBudget = errors.New("triggers: trigger run budget exhausted")
	// ErrSessionGone is Sessions.Resume on a session that no longer exists.
	ErrSessionGone = errors.New("triggers: session no longer exists")
	// ErrNotServed is a kind or resource the API server does not serve.
	ErrNotServed = errors.New("triggers: not served by the API server")
	// ErrNotRunning is a call on an evaluator that has stopped.
	ErrNotRunning = errors.New("triggers: evaluator is not running")
)

// Sessions are the in-process entry points of Session Store §8.8. Start
// answers ErrHalted or ErrBudget; Resume answers ErrHalted or ErrSessionGone.
type Sessions interface {
	Start(ctx context.Context, trigger, instanceID string, fire int, signal json.RawMessage) error
	Resume(ctx context.Context, sessionID, trigger, instanceID string, fire int, signal json.RawMessage) error
}

// InstanceStore keeps the tri_ documents. Put replaces one whole; Get of an
// unknown ID is ok=false; List returns every instance.
type InstanceStore interface {
	Put(ctx context.Context, in trigger.Instance) error
	Get(ctx context.Context, id string) (trigger.Instance, bool, error)
	List(ctx context.Context) ([]trigger.Instance, error)
	Delete(ctx context.Context, id string) error
}

// Gate is the kill switch as the evaluator needs it: false while Halted or
// triggersPaused, or when the mode cannot be read.
type Gate interface {
	TriggersRunning(ctx context.Context) bool
}

// Resource is one discovered API resource.
type Resource struct {
	GVR        schema.GroupVersionResource
	Kind       string
	Namespaced bool
}

// Discovery maps what a trigger names to API resources. Both answer
// ErrNotServed when the API server serves no such resource.
type Discovery interface {
	// Resource finds a resource by its plural name in an apiVersion.
	Resource(ctx context.Context, apiVersion, resource string) (Resource, error)
	// ResourceOfKind finds the resource of a kind in an apiVersion.
	ResourceOfKind(ctx context.Context, apiVersion, kind string) (Resource, error)
}

// Access asks whether kaddie-sessions itself may list and watch a resource
// (a SelfSubjectAccessReview): its reads equal the agent's (H11).
type Access interface {
	CanListWatch(ctx context.Context, gvr schema.GroupVersionResource) (bool, error)
}

// Handler receives one informer's events. Synced is called once, after the
// initial list has been delivered through Add.
type Handler interface {
	Add(obj *unstructured.Unstructured)
	Update(obj *unstructured.Unstructured)
	Delete(obj *unstructured.Unstructured)
	Synced()
}

// Informers runs one shared informer per resource, reference-counted across
// handlers. A handler added to a running informer first receives the
// objects it already holds as Add.
type Informers interface {
	Watch(res Resource, resync time.Duration, h Handler) (stop func(), err error)
}

// StatusWriter updates sretriggers/status with the object's resourceVersion
// and returns the stored object.
type StatusWriter interface {
	UpdateStatus(ctx context.Context, t *v1alpha1.SRETrigger) (*v1alpha1.SRETrigger, error)
}

// WebhookTarget is what the webhook listener needs to authenticate a request
// for a path.
type WebhookTarget struct {
	Trigger    string
	AuthType   v1alpha1.WebhookAuthType
	SecretName string
}
