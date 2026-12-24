package registry

import (
	"github.com/prometheus/client_golang/prometheus"
)

// Config reload outcomes, the values of kaddie_tools_config_reloads_total's
// outcome label.
const (
	ReloadApplied  = "applied"
	ReloadRejected = "rejected"
)

// Metrics are the source registry's collectors of §15.1. Labels hold source
// names and display names only: never arguments or credentials.
type Metrics struct {
	SourceUp          *prometheus.GaugeVec
	ToolAvailable     *prometheus.GaugeVec
	DefinitionChanged *prometheus.CounterVec
	// MCPServerRequestsRefused is incremented by the mcp source type for each
	// request a server sends to the client.
	MCPServerRequestsRefused *prometheus.CounterVec
	// TokenRefresh counts the token requests of oauth2 sources by outcome.
	TokenRefresh       *prometheus.CounterVec
	ConfigReloads      *prometheus.CounterVec
	ConfigReloadFailed prometheus.Gauge
	// Rejected is the server's kaddie_tools_rejected_total, registered there.
	// The registry counts dial-time Destination refusals made outside a call;
	// the server counts the ones a call returns.
	Rejected *prometheus.CounterVec
}

func NewMetrics(rejected *prometheus.CounterVec) *Metrics {
	return &Metrics{
		SourceUp: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kaddie_tools_source_up", Help: "1 while the source is configured, its credential mounted and, for mcp, its server answering, else 0.",
		}, []string{"source"}),
		ToolAvailable: prometheus.NewGaugeVec(prometheus.GaugeOpts{
			Name: "kaddie_tools_tool_available", Help: "1 while the tool (display name) is in the catalog, 0 while it is listed unavailable.",
		}, []string{"source", "tool"}),
		DefinitionChanged: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_tools_definition_changed_total", Help: "Changes a source's server made to a tool's definition (D20).",
		}, []string{"source", "tool"}),
		MCPServerRequestsRefused: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_tools_mcp_server_requests_refused_total", Help: "Requests an MCP server sent to kaddie-tools (sampling, elicitation, roots), all refused.",
		}, []string{"source", "method"}),
		TokenRefresh: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_tools_token_refresh_total", Help: "Token requests of oauth2 sources, by outcome: success, http_status, invalid_response, refused or request_failed.",
		}, []string{"source", "outcome"}),
		ConfigReloads: prometheus.NewCounterVec(prometheus.CounterOpts{
			Name: "kaddie_tools_config_reloads_total", Help: "Changes to config.yaml, by outcome: applied or rejected.",
		}, []string{"outcome"}),
		ConfigReloadFailed: prometheus.NewGauge(prometheus.GaugeOpts{
			Name: "kaddie_tools_config_reload_failed", Help: "1 while a rejected config.yaml leaves the previous one in force.",
		}),
		Rejected: rejected,
	}
}

// Register registers every collector but Rejected.
func (m *Metrics) Register(r prometheus.Registerer) error {
	for _, c := range []prometheus.Collector{m.SourceUp, m.ToolAvailable, m.DefinitionChanged, m.MCPServerRequestsRefused, m.TokenRefresh, m.ConfigReloads, m.ConfigReloadFailed} {
		if err := r.Register(c); err != nil {
			return err
		}
	}
	return nil
}
