package trigger

import (
	"encoding/json"
	"time"

	"k8s.io/apimachinery/pkg/types"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// MaxInstanceBytes is the largest stored instance document (§15.6).
const MaxInstanceBytes = 80 << 10

// Instance is one trigger instance, stored whole as a tri_ document.
type Instance struct {
	ID              string               `json:"id"`
	Trigger         string               `json:"trigger"`
	TriggerUID      types.UID            `json:"triggerUID"`
	Mode            v1alpha1.TriggerMode `json:"mode"`
	Source          Source               `json:"source"`
	Subject         Subject              `json:"subject"`
	CurrentlyFiring bool                 `json:"currentlyFiring"`
	LastFired       *time.Time           `json:"lastFired,omitempty"`
	CountFired      int                  `json:"countFired"`
	Signal          json.RawMessage      `json:"signal,omitempty"`
}

// JSON is the instance as stored, encoded like its signal, so the payload
// keeps the size it was capped at.
func (in Instance) JSON() ([]byte, error) { return marshal(in) }

// Verdict is what a match does to an instance.
type Verdict int

const (
	Fire Verdict = iota
	AlreadyFiring
	CoolingDown
)

// Decide applies the transition rules of harness §7.5. A nil instance is a
// new one.
func Decide(in *Instance, cooldown time.Duration, now time.Time) Verdict {
	switch {
	case in == nil:
		return Fire
	case in.CurrentlyFiring:
		return AlreadyFiring
	case cooldown > 0 && in.LastFired != nil && now.Sub(*in.LastFired) < cooldown:
		return CoolingDown
	}
	return Fire
}

// Fired is the instance after a false-to-true transition at now. A schedule
// instance never stays firing.
func (in Instance) Fired(now time.Time, signal json.RawMessage) Instance {
	t := now.UTC()
	in.CountFired++
	in.LastFired = &t
	in.CurrentlyFiring = in.Source != SourceSchedule
	in.Signal = signal
	return in
}

// Cleared is the instance after its condition stopped holding: only
// currentlyFiring changes.
func (in Instance) Cleared() Instance {
	in.CurrentlyFiring = false
	return in
}
