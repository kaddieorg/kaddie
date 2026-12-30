// Package agent is the kaddie-agent harness (harness §4, base §10.1): it
// claims runs from kaddie-sessions, assembles what the model sees from the
// session's records, calls the model, executes its tool calls through
// kaddie-tools, and ends the run.
//
// A run's state is a fold over records. Apply is the one reducer, the live
// loop appends a record and applies it, and Render turns the state into the
// LLM request without reading anything else. Nothing about a run lives only in
// the agent's memory, so a resumed attempt rebuilds the same state by reading
// the records (harness §4.7.4).
package agent

import (
	"context"
	"encoding/json"
	"time"

	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
)

const Actor = "kaddie-agent"

type Tools interface {
	Catalog(ctx context.Context, ids api.IDs) (api.Catalog, error)
	Mode(ctx context.Context, ids api.IDs) (api.Mode, error)
	Call(ctx context.Context, ids api.IDs, wireName string, args json.RawMessage) (api.CallResult, error)
	SessionProposals(ctx context.Context, ids api.IDs) (api.Proposals, error)
	RunProposals(ctx context.Context, ids api.IDs) (api.Proposals, error)
}

// Conn is the lease-bound side of kaddie-sessions for one claimed run. Append
// numbers its own batches. It must be safe to call Heartbeat while another
// goroutine appends.
type Conn interface {
	Heartbeat(ctx context.Context) error
	ReadRun(ctx context.Context, fromSeq uint64) (agentwire.ReadResponse, error)
	Append(ctx context.Context, recs []agentwire.AppendRecord) (agentwire.AppendResponse, error)
	EndRun(ctx context.Context, req agentwire.EndRequest) error
}

type Claimed struct {
	agentwire.ClaimResponse
	Conn Conn
}

// Claimer long-polls kaddie-sessions. It returns nil, nil when nothing became
// eligible within wait.
type Claimer interface {
	ClaimRun(ctx context.Context, threadID string, wait time.Duration) (*Claimed, error)
}

// Budgets are the per-run limits of base §10.1 (harness §4.3), and the limits
// of the wait tool, which hold across the runs of a session. They bound cost
// and noise; they are not security controls.
type Budgets struct {
	MaxTurns             int
	MaxToolCalls         int
	MaxInputTokensPerRun int64
	// WallClock counts only time spent Running (harness §4.7.3).
	WallClock        time.Duration
	MaxProposals     int
	MaxReadProposals int
	// MaxWaits is how many runs in a row may end with a wait before a new
	// message or signal. 0 leaves the wait tool out.
	MaxWaits int
	// MaxWait is the longest single wait, in whole minutes.
	MaxWait time.Duration
}

// DefaultBudgets are the defaults of base §10.1.
func DefaultBudgets() Budgets {
	return Budgets{
		MaxTurns: 20, MaxToolCalls: 50, MaxInputTokensPerRun: 3_500_000,
		WallClock: 20 * time.Minute, MaxProposals: 3, MaxReadProposals: 10,
		MaxWaits: 12, MaxWait: 30 * time.Minute,
	}
}

// ContextConfig is harness §4.6.6's sessions.context.
type ContextConfig struct {
	ClearAt               float64
	SummarizeAt           float64
	KeepRecentToolResults int
	KeepRecentTurns       int
	TailRecords           int
	MaxCompactionsPerRun  int
	HeaderBytes           int
	CaseFileBytes         int
	TailBytes             int
}

func DefaultContext() ContextConfig {
	return ContextConfig{
		ClearAt: 0.60, SummarizeAt: 0.85, KeepRecentToolResults: 3, KeepRecentTurns: 4,
		TailRecords: 20, MaxCompactionsPerRun: 3,
		HeaderBytes: 73728, CaseFileBytes: 32768, TailBytes: 65536,
	}
}

type LLMConfig struct {
	ContextWindowTokens int
	MaxOutputTokens     int
}

type Config struct {
	Budgets Budgets
	Context ContextConfig
	LLM     LLMConfig
	// TranscriptLogging writes prompt and completion text to the logs (base
	// §9.2). Off, no log line carries any of it.
	TranscriptLogging bool
	// PromptVersion names the shipped prompt set; empty means v1.
	PromptVersion string
	// HeartbeatEvery is how often a ticker renews the lease while the run is
	// busy; it must stay under the lease and defaults to 15s (the spec asks
	// for at least every 20 s).
	HeartbeatEvery time.Duration
	// ClaimWait is the ClaimRun long-poll; defaults to 30s.
	ClaimWait time.Duration
}

// Run end reasons the agent owns (Session Store §5.2, design L5).
const (
	ReasonDone             = "Done"
	ReasonMaxTurns         = "MaxTurns"
	ReasonMaxToolCalls     = "MaxToolCalls"
	ReasonMaxInputTokens   = "MaxInputTokens"
	ReasonWallClock        = "WallClock"
	ReasonContextExhausted = "ContextExhausted"
	ReasonProviderError    = "ProviderError"
	// ReasonToolsUnavailable: kaddie-tools couldn't confirm the mode or serve
	// the catalog, so the harness could not safely call the model.
	ReasonToolsUnavailable = "ToolsUnavailable"
	// ReasonHalted is the kill switch (Session Store §5.2).
	ReasonHalted = "Halted"
)

// MaxSummaryRunes is the longest run summary (harness §4.2).
const MaxSummaryRunes = 2000
