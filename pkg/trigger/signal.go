package trigger

import (
	"bytes"
	"encoding/json"
	"strings"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// MaxPayloadBytes is the largest webhook payload a signal keeps.
const MaxPayloadBytes = 64 << 10

// ObjectRef is a watched object's reference. A signal holds this and never
// the object's body (harness §7.7). APIGroup and Kind are what
// session.Summary folds into the session's objects.
type ObjectRef struct {
	APIVersion      string `json:"apiVersion"`
	APIGroup        string `json:"apiGroup"`
	Resource        string `json:"resource"`
	Kind            string `json:"kind"`
	Namespace       string `json:"namespace"`
	Name            string `json:"name"`
	UID             string `json:"uid,omitempty"`
	ResourceVersion string `json:"resourceVersion,omitempty"`
}

// ProposalOutcome is what a proposal-outcome signal adds to the reference.
type ProposalOutcome struct {
	Type    string `json:"type"`
	Outcome string `json:"outcome"`
}

// Signal is what the agent sees when an instance fires. Everything in it is
// untrusted.
type Signal struct {
	Trigger         string               `json:"trigger"`
	TriggerInstance string               `json:"triggerInstance"`
	Fire            int                  `json:"fire"`
	Mode            v1alpha1.TriggerMode `json:"mode"`
	Goal            string               `json:"goal,omitempty"`
	MatchedAt       time.Time            `json:"matchedAt"`
	HeldFor         string               `json:"heldFor,omitempty"`
	Object          *ObjectRef           `json:"object,omitempty"`
	Subject         json.RawMessage      `json:"subject,omitempty"`
	Proposal        *ProposalOutcome     `json:"proposal,omitempty"`
	Payload         json.RawMessage      `json:"payload,omitempty"`
	BodyOmitted     bool                 `json:"bodyOmitted,omitempty"`
}

// JSON is the signal as stored in the signal record and the instance.
func (s Signal) JSON() json.RawMessage {
	s.MatchedAt = s.MatchedAt.UTC()
	return encode(s)
}

func encode(v any) []byte {
	b, err := marshal(v)
	if err != nil {
		panic("trigger: signal is not JSON: " + err.Error())
	}
	return b
}

func marshal(v any) ([]byte, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(buf.Bytes(), []byte("\n")), nil
}

// WithWebhook sets the webhook name and payload as received. A payload that
// is not JSON, or is over MaxPayloadBytes as received or as stored, is
// dropped, and the signal keeps the name with bodyOmitted, so the fire is
// never lost.
func (s Signal) WithWebhook(name string, raw []byte) Signal {
	n, _ := json.Marshal(name)
	s.Subject = n
	if len(raw) <= MaxPayloadBytes && json.Valid(raw) {
		if p := encode(json.RawMessage(raw)); len(p) <= MaxPayloadBytes {
			s.Payload = p
			return s
		}
	}
	s.BodyOmitted = true
	return s
}

// WithSubject records the object a subject expression picked, for a watch
// whose instance is keyed on something other than the matched object.
func (s Signal) WithSubject(o ObjectSubject) Signal {
	b, _ := json.Marshal(o)
	s.Subject = b
	return s
}

// ObjectRefOf is the reference of an unstructured object, from its metadata
// alone. resource is the watched resource's plural name.
func ObjectRefOf(object map[string]any, resource string) ObjectRef {
	meta, _ := object["metadata"].(map[string]any)
	apiVersion := str(object, "apiVersion")
	group := ""
	if g, _, ok := strings.Cut(apiVersion, "/"); ok {
		group = g
	}
	return ObjectRef{
		APIVersion: apiVersion, APIGroup: group, Resource: resource, Kind: str(object, "kind"),
		Namespace: str(meta, "namespace"), Name: str(meta, "name"),
		UID: str(meta, "uid"), ResourceVersion: str(meta, "resourceVersion"),
	}
}

func nested(obj map[string]any, path ...string) (map[string]any, bool) {
	cur := obj
	for _, p := range path {
		next, ok := cur[p].(map[string]any)
		if !ok {
			return nil, false
		}
		cur = next
	}
	return cur, true
}

// ProposalOutcomeOf reads a proposal's type and outcome from its status, in
// the order harness §7.4's `when` tests them. ok is false while the
// proposal has no outcome.
func ProposalOutcomeOf(object map[string]any) (ProposalOutcome, bool) {
	spec, _ := nested(object, "spec")
	out := ProposalOutcome{Type: str(spec, "type")}
	if m, ok := nested(object, "status", "execution"); ok && str(m, "phase") != "" {
		out.Outcome = str(m, "phase")
	} else if m, ok := nested(object, "status", "approval"); ok && str(m, "phase") == "Dismissed" {
		out.Outcome = "Dismissed"
	} else if m, ok := nested(object, "status", "render"); ok && str(m, "phase") == "Failed" {
		out.Outcome = "RenderFailed"
	} else if m, ok := nested(object, "status", "pr"); ok && (str(m, "state") == "Merged" || str(m, "state") == "Closed") {
		out.Outcome = str(m, "state")
	} else if _, ok := nested(object, "status", "pushFailure"); ok {
		out.Outcome = "PushFailed"
	}
	return out, out.Outcome != ""
}
