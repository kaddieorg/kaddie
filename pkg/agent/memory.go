package agent

import (
	"context"
	"encoding/json"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
)

const (
	ToolUpdateCaseFile = "update_case_file"
	ToolRecallRecords  = "recall_records"
	ToolWait           = "wait"
)

type Rec struct {
	Type string
	Data any
}

// MemoryResult is a served tool's answer. Loaded is the deferred tools a
// search_tools call adds to the run's active set. WaitSeconds, when set, ends
// the run after this turn and wakes the session that much later.
type MemoryResult struct {
	Content     string
	Records     []Rec
	Loaded      []string
	WaitSeconds int
}

type MemoryEnv struct {
	State State
	Read  func(ctx context.Context, fromSeq uint64) (agentwire.ReadResponse, error)
}

// MemoryTool is a tool the agent serves itself. An error from Run reaches the
// model as the tool's error result.
type MemoryTool struct {
	Def llm.ToolDef
	Run func(ctx context.Context, env MemoryEnv, args json.RawMessage) (MemoryResult, error)
}

func SessionMemory(cfg Config) ([]MemoryTool, error) {
	v, err := NewCaseFileValidator(cfg.Context.CaseFileBytes)
	if err != nil {
		return nil, err
	}
	tools := []MemoryTool{updateCaseFile(v), recallRecords()}
	if cfg.Budgets.MaxWaits > 0 {
		tools = append(tools, waitTool(cfg.Budgets))
	}
	return tools, nil
}
