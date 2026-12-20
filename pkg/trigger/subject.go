package trigger

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"

	"k8s.io/apimachinery/pkg/types"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
)

// IDPrefix starts every trigger instance document ID.
const IDPrefix = "tri_"

// ObjectSubject is a watch instance's subject: the object, or the
// reference its subject expression picked, resolved to a resource.
type ObjectSubject struct {
	APIVersion string `json:"apiVersion"`
	Resource   string `json:"resource"`
	Namespace  string `json:"namespace"`
	Name       string `json:"name"`
}

// Subject is what a trigger instance is keyed on: an object (watch), a name
// (webhook) or nothing (schedule). It marshals as an object, a string or
// null.
type Subject struct {
	Object *ObjectSubject
	Name   string
}

func (s Subject) MarshalJSON() ([]byte, error) {
	switch {
	case s.Object != nil:
		return json.Marshal(s.Object)
	case s.Name != "":
		return json.Marshal(s.Name)
	}
	return []byte("null"), nil
}

func (s *Subject) UnmarshalJSON(b []byte) error {
	*s = Subject{}
	b = bytes.TrimSpace(b)
	switch {
	case string(b) == "null":
		return nil
	case len(b) > 0 && b[0] == '"':
		return json.Unmarshal(b, &s.Name)
	}
	s.Object = new(ObjectSubject)
	return json.Unmarshal(b, s.Object)
}

// Namespace is the namespace the subject lives in, empty for a webhook, a
// schedule and a cluster-scoped object.
func (s Subject) Namespace() string {
	if s.Object == nil {
		return ""
	}
	return s.Object.Namespace
}

// InstanceID is "tri_" and the first 32 hex characters of the SHA-256 of the
// canonical JSON (RFC 8785) of {trigger, triggerUID, mode, subject}.
func InstanceID(trigger string, uid types.UID, mode v1alpha1.TriggerMode, s Subject) string {
	b, err := canonicaljson.Marshal(struct {
		Trigger    string               `json:"trigger"`
		TriggerUID types.UID            `json:"triggerUID"`
		Mode       v1alpha1.TriggerMode `json:"mode"`
		Subject    Subject              `json:"subject"`
	}{trigger, uid, mode, s})
	if err != nil {
		panic("trigger: instance ID inputs are not JSON: " + err.Error())
	}
	sum := sha256.Sum256(b)
	return IDPrefix + hex.EncodeToString(sum[:])[:32]
}
