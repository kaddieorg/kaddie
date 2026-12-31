package agent

import (
	"crypto/sha256"
	"encoding/hex"
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/llm/mock"
	"github.com/kaddieorg/kaddie/pkg/session"
)

// newMockHarness is newHarness with a pkg/llm/mock model and the real
// session-memory tools. mod adjusts the config before the tools are built.
func newMockHarness(t *testing.T, mod func(*Config), steps ...mock.Step) *harness {
	t.Helper()
	h := newHarness(t)
	if mod != nil {
		mod(&h.cfg)
	}
	mem, err := SessionMemory(h.cfg)
	if err != nil {
		t.Fatal(err)
	}
	h.mem = mem
	h.useMock(steps...)
	return h
}

func (h *harness) useMock(steps ...mock.Step) *mock.Provider {
	m := mock.New("mock-model", steps...)
	h.llm = m
	return m
}

func (h *harness) mock() *mock.Provider { return h.llm.(*mock.Provider) }

// startRun queues and claims the session's next run and points the agent at it.
func (h *harness) startRun(id, message string, steps ...mock.Step) {
	h.t.Helper()
	if message != "" {
		h.conn.seed(h.t, "", "human:alice", session.TypeMessage, session.Message{Text: message})
	}
	h.conn.seed(h.t, id, "kaddie-sessions", session.TypeRunQueued, session.RunQueued{Attempt: 1, QueuedBy: session.QueuedByHuman, Reason: session.ReasonMessage})
	h.conn.seed(h.t, id, "kaddie-sessions", session.TypeRunClaimed, session.RunClaimed{Attempt: 1, LeaseSeconds: 60, LeaseTokenHash: "sha256:x"})
	h.conn.run, h.runID, h.conn.ended = id, id, nil
	h.useMock(steps...)
}

func msay(text string, in, out int64) mock.Step {
	return mock.Step{Response: llm.Response{Text: text, Usage: llm.Usage{InputTokens: in, OutputTokens: out}}}
}

func mcalls(text string, in, out int64, calls ...llm.ToolUse) mock.Step {
	return mock.Step{Response: llm.Response{Text: text, ToolCalls: calls, Usage: llm.Usage{InputTokens: in, OutputTokens: out}}}
}

// seedRecords stores records of an earlier run as they are.
func seedRecords(t *testing.T, h *harness, recs []session.Record) {
	t.Helper()
	for _, r := range recs {
		h.conn.seed(t, r.Run, r.Actor, r.Type, r.Data)
	}
}

// splitFences separates a block of text into what lies outside data blocks and
// the content of each block, and fails when a block's tag is not the hash of
// its content: a fence the content could have closed itself.
func splitFences(t *testing.T, s string) (outside string, inside []string) {
	t.Helper()
	const tagLen = len("data-") + 12
	var out strings.Builder
	for {
		i := strings.Index(s, "<data-")
		if i < 0 {
			out.WriteString(s)
			return out.String(), inside
		}
		out.WriteString(s[:i])
		rest := s[i:]
		tag := rest[1 : 1+tagLen]
		open := strings.Index(rest, ">\n")
		closing := "\n</" + tag + ">"
		end := strings.Index(rest[open+2:], closing)
		if open < 0 || end < 0 {
			t.Fatalf("an unclosed data block: %.100q", rest)
		}
		content := rest[open+2 : open+2+end]
		sum := sha256.Sum256([]byte(content))
		if tag != "data-"+hex.EncodeToString(sum[:])[:12] {
			t.Fatalf("data block %s is not named for the hash of its content", tag)
		}
		inside = append(inside, content)
		s = rest[open+2+end+len(closing):]
	}
}

// requestTexts is every string of a request that reaches the model as text:
// the system blocks, tool definitions, and each message block.
func requestTexts(req llm.Request) (system, messages []string) {
	for _, b := range req.System {
		system = append(system, b.Text)
	}
	for _, d := range req.Tools {
		system = append(system, d.Name, d.Description, string(d.InputSchema))
	}
	for _, m := range req.Messages {
		for _, b := range m.Blocks {
			switch {
			case b.Text != nil:
				messages = append(messages, *b.Text)
			case b.ToolResult != nil:
				messages = append(messages, b.ToolResult.Content)
			case b.ToolUse != nil:
				messages = append(messages, string(b.ToolUse.Arguments))
			}
		}
	}
	return system, messages
}
