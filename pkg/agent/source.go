package agent

import (
	"encoding/json"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/prompts"
)

func RunSource(st State, claim session.Source) string {
	if st.Woken {
		return prompts.SourceWake
	}
	if n := len(st.Inputs); n > 0 {
		in := st.Inputs[n-1]
		if in.Type == session.TypeMessage {
			return prompts.SourceHuman
		}
		return signalSource(in.Data)
	}
	if claim == session.SourceHuman {
		return prompts.SourceHuman
	}
	return prompts.SourceSchedule
}

func signalSource(data json.RawMessage) string {
	var s struct {
		Trigger string `json:"trigger"`
		Object  *struct {
			Resource string `json:"resource"`
		} `json:"object"`
		Payload     json.RawMessage `json:"payload"`
		BodyOmitted bool            `json:"bodyOmitted"`
	}
	_ = json.Unmarshal(data, &s)
	switch {
	case s.Trigger == "proposal-outcome" || (s.Object != nil && s.Object.Resource == "sreproposals"):
		return prompts.SourceProposalOutcome
	case len(s.Payload) > 0 || s.BodyOmitted:
		return prompts.SourceWebhook
	case s.Object != nil:
		return prompts.SourceWatch
	}
	return prompts.SourceSchedule
}
