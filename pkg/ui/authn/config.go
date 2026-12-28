package authn

import (
	"net/http"

	"github.com/kaddieorg/kaddie/pkg/ui/server"
)

// PublicConfig is the body of GET /api/config: what the SPA needs before
// sign-in, nothing secret.
//
// AuthorizationEndpoint and EndSession come from the issuer's discovery
// document and are filled in per request.
type PublicConfig struct {
	Issuer                string   `json:"issuer"`
	ClientID              string   `json:"clientID"`
	Scopes                []string `json:"scopes"`
	AuthorizationEndpoint string   `json:"authorizationEndpoint"`
	EndSession            bool     `json:"endSession"`
	InboxRefreshSeconds   int      `json:"inboxRefreshSeconds"`
	MaxConcurrentPreviews int      `json:"maxConcurrentPreviews"`
	ClientErrorReporting  bool     `json:"clientErrorReporting"`
	ProposalExpirySeconds int64    `json:"proposalExpirySeconds"`
	RecurrenceThreshold   int      `json:"recurrenceThreshold"`
	Version               string   `json:"version"`
}

func (h *Handlers) config(w http.ResponseWriter, _ *http.Request) {
	c := h.d.Public
	c.AuthorizationEndpoint, c.EndSession = h.d.Issuer.Endpoints()
	server.WriteJSON(w, c)
}
