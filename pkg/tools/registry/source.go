package registry

import (
	"context"
	"encoding/json"
	"log/slog"

	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
)

// Source is one configured source, built by its type's Factory. The registry
// calls List on every catalog rebuild, so List must be cheap and must not
// touch the network.
type Source interface {
	// List returns what the source serves now.
	List() Listing
	// Run keeps the listing current until ctx ends, calling changed after
	// each change to what List returns. A type whose tools come from the
	// config returns at once.
	Run(ctx context.Context, changed func())
	// Up reports whether the source answers now. A source that is down keeps
	// its tools in the catalog, and their calls fail with SourceUnavailable
	// (Unreachable) without reaching the handler. The registry itself handles
	// an oauth2 source whose token endpoint fails (TokenRequestFailed).
	Up() bool
}

// Waker is a Source that retries at once, its backoff reset, when the
// registry sees its credential or client certificate come back, or an oauth2
// source gets a token after failing to.
type Waker interface {
	Wake()
}

// Listing is what a source serves, as plain data: the registry turns it into
// catalog entries.
type Listing struct {
	Tools []Tool
	// Unavailable are tools the source type could not serve (ToolNotOffered,
	// OverlayLoosens, SchemaInvalid). An entry with Tool empty makes the whole
	// source unavailable (Unreachable, ProtocolUnsupported), and Tools is
	// then ignored.
	Unavailable []Unavailable
	// Summary is what search_tools shows for a deferred (mcp) source.
	Summary string
	// Protocol is the protocol revision the source negotiated, for the
	// "source ready" log line; empty when there is none.
	Protocol string
	// LiveDefinitions says the definitions come from the server (mcp): the
	// registry logs and counts each change between listings (D20).
	LiveDefinitions bool
}

// Tool is one tool as its source type found it.
type Tool struct {
	// Name is the tool's name at its source. The registry derives the wire
	// and display names from it.
	Name string
	// Description is the source's, the code's or the installer's text, without §9.3's
	// leading line, which the registry adds.
	Description string
	// InputSchema is the effective schema, overlay applied. The registry
	// checks it against §9.4.
	InputSchema json.RawMessage
	// Handle runs a call with validated arguments. The registry wraps it with
	// the availability check and the source's limiter.
	Handle catalog.Handler
	// Overridden says an installer's tool entry applies to this tool.
	Overridden bool
	// Overlaid names the parameters the overlay changed, for the log line.
	Overlaid []string
}

// Unavailable is a tool, or with Tool empty the whole source, that the
// source type can't serve, with an api.Avail* reason.
type Unavailable struct {
	Tool   string
	Reason string
}

// Env is what a Factory builds a Source from.
type Env struct {
	Config config.Source
	// HTTP sends the source's requests with its credential. A handler returns
	// the *api.Error that HTTP or egress.ReadLimited gives as it is: the
	// server counts it. It is nil for a source with no url.
	HTTP *Sender
	Log  *slog.Logger
	// Metrics holds the counters a source type increments itself, such as
	// MCPServerRequestsRefused.
	Metrics *Metrics
}

// Factory builds the Source of one configured source. An error is a
// configuration error of that source alone: it is unavailable with
// ConfigInvalid.
type Factory func(Env) (Source, error)

// Factories are the source types this build serves.
type Factories map[config.SourceType]Factory
