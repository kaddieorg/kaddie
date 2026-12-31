package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/session"
)

const defaultWait = 5 * time.Minute

type waitArgs struct {
	Minutes int    `json:"minutes"`
	Reason  string `json:"reason"`
}

// waitTool ends the run after the turn that calls it, and has kaddie-sessions
// wake the session once the time has passed.
func waitTool(b Budgets) MemoryTool {
	longest := int(b.MaxWait / time.Minute)
	usual := min(int(defaultWait/time.Minute), longest)
	return MemoryTool{
		Def: llm.ToolDef{
			Name: ToolWait,
			Description: fmt.Sprintf("End this run and be woken in this session after some minutes, to look again at something that takes time, such as a rollout. "+
				"Give the reason in one sentence: what you are waiting for. The other calls of the same turn still run. "+
				"From 1 to %s, %d if you give none, and at most %s in a row. A new message or signal ends the wait early.",
				counted(longest, "minute"), usual, counted(b.MaxWaits, "wait")),
			InputSchema: json.RawMessage(fmt.Sprintf(`{"type":"object","additionalProperties":false,"required":["reason"],"properties":{"minutes":{"type":"integer","minimum":1,"maximum":%d},"reason":{"type":"string","minLength":1,"maxLength":300}}}`, longest)),
		},
		Run: func(_ context.Context, env MemoryEnv, args json.RawMessage) (MemoryResult, error) {
			var in waitArgs
			if err := json.Unmarshal(args, &in); err != nil {
				return MemoryResult{}, fmt.Errorf("minutes must be a whole number and reason a string: %w", err)
			}
			if in.Minutes == 0 {
				in.Minutes = usual
			}
			if n := len(env.State.Turns); n > 0 {
				if w := env.State.Turns[n-1].wait(); w != nil {
					return MemoryResult{}, fmt.Errorf("This run already ends with a wait of %s. That wait stands.", counted(w.Result.WaitSeconds/60, "minute")) //nolint:staticcheck // ST1005: the model reads this text as the tool's answer.
				}
			}
			if env.State.WaitsInARow >= b.MaxWaits {
				return MemoryResult{}, fmt.Errorf("This session has waited %s in a row, which is the limit. Report what you see now, say that you stopped watching, and end the run.", counted(b.MaxWaits, "time")) //nolint:staticcheck // ST1005: as above.
			}
			return MemoryResult{
				Content:     fmt.Sprintf("This run ends now. You are woken in this session in %s.", counted(in.Minutes, "minute")),
				WaitSeconds: in.Minutes * 60,
			}, nil
		},
	}
}

func counted(n int, unit string) string {
	if n == 1 {
		return "1 " + unit
	}
	return fmt.Sprintf("%d %ss", n, unit)
}

// wait returns the call of the turn whose wait was accepted, or nil.
func (t Turn) wait() *CallExchange {
	for i := range t.Calls {
		if r := t.Calls[i].Result; r != nil && r.Outcome == session.ToolOutcomeOk && r.WaitSeconds > 0 {
			return &t.Calls[i]
		}
	}
	return nil
}

func (c CallExchange) waitReason() string {
	var in waitArgs
	_ = json.Unmarshal(c.Arguments, &in)
	return in.Reason
}
