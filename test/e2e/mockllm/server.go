package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

// Script is what the mock serves: one Step per call to the Messages API, in
// order, whichever conversation the call belongs to, unless a Route claims it. A test pushes a script
// for each scenario (PUT /admin/script), which also clears the recorded
// requests, so the cursor is the scenario's own.
type Script struct {
	Steps []Step `json:"steps"`
}

// Route scripts the conversations that carry Match in their first user
// message, apart from the shared script: conversations that run at once each
// get their own steps. A request's step is the one indexed by the assistant
// messages it already holds, so the mock keeps no state per conversation and a
// retried request gets the same answer. PUT /admin/routes replaces the routes;
// pushing a script leaves them in place.
type Route struct {
	Match string `json:"match"`
	Steps []Step `json:"steps"`
	// Repeat serves the last step again once the steps are used up: a model
	// that never stops. Its tool uses carry no IDs, so each turn gets its own.
	Repeat bool `json:"repeat,omitempty"`
}

// Routes is the body of PUT /admin/routes. The first match wins.
type Routes struct {
	Routes []Route `json:"routes"`
}

func (rs Routes) validate() error {
	for i, r := range rs.Routes {
		if r.Match == "" || len(r.Steps) == 0 {
			return fmt.Errorf("routes[%d]: match and steps are required", i)
		}
		if err := (Script{Steps: r.Steps}).validate(); err != nil {
			return fmt.Errorf("routes[%d]: %w", i, err)
		}
		if r.Repeat {
			for _, tu := range r.Steps[len(r.Steps)-1].ToolUses {
				if tu.ID != "" {
					return fmt.Errorf("routes[%d]: a repeated step's tool use has the ID %q, which every turn would reuse", i, tu.ID)
				}
			}
		}
	}
	return nil
}

// Step is one assistant message: optional text, then tool_use blocks.
type Step struct {
	Text     string    `json:"text,omitempty"`
	ToolUses []ToolUse `json:"toolUses,omitempty"`
	Usage    Usage     `json:"usage"`
	// DelayMs holds the reply back that long, so a test can change the
	// cluster while a run waits on the model.
	DelayMs int `json:"delayMs,omitempty"`
	// Echo repeats part of what the request carries: the excerpt stands where
	// the text or a tool input's string says {{echo}}.
	Echo *Echo `json:"echo,omitempty"`
}

// Echo picks an excerpt of the request, so that a reply or a tool's arguments
// are made from what the model was really sent. A request that doesn't carry
// After is an API error.
type Echo struct {
	// From is EchoLastToolResult, or EchoRequestText for every text block and
	// tool result of the messages.
	From string `json:"from"`
	// After is where the excerpt starts: its first occurrence, included.
	After string `json:"after"`
	// Runes is the excerpt's longest length.
	Runes int `json:"runes"`
}

const (
	EchoLastToolResult = "lastToolResult"
	EchoRequestText    = "requestText"
	echoMark           = "{{echo}}"
)

// apply is st with its echo marks replaced by the excerpt of body. It leaves
// st itself alone, which a route may serve again.
func (st Step) apply(body []byte) (Step, error) {
	if st.Echo == nil {
		return st, nil
	}
	sent, last := sentText(body)
	if st.Echo.From == EchoLastToolResult {
		sent = last
	}
	at := strings.Index(sent, st.Echo.After)
	if at < 0 {
		return st, fmt.Errorf("mockllm: echo: the request's %s does not carry %q", st.Echo.From, st.Echo.After)
	}
	excerpt := []rune(sent[at:])
	text := string(excerpt[:min(len(excerpt), st.Echo.Runes)])
	quoted, _ := json.Marshal(text)
	inString := string(quoted[1 : len(quoted)-1])
	st.Text = strings.ReplaceAll(st.Text, echoMark, text)
	uses := append([]ToolUse(nil), st.ToolUses...)
	for i := range uses {
		uses[i].Input = json.RawMessage(strings.ReplaceAll(string(uses[i].Input), echoMark, inString))
	}
	st.ToolUses = uses
	return st, nil
}

// sentText is the text blocks and tool results of a request's messages, in
// order, and the last tool result alone.
func sentText(body []byte) (all, lastResult string) {
	type block struct {
		Type    string          `json:"type"`
		Text    string          `json:"text"`
		Content json.RawMessage `json:"content"`
	}
	var req struct {
		Messages []struct {
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &req) != nil {
		return "", ""
	}
	// content is a string, or a list of blocks.
	blocks := func(raw json.RawMessage) []block {
		var s string
		if json.Unmarshal(raw, &s) == nil {
			return []block{{Type: "text", Text: s}}
		}
		var bs []block
		_ = json.Unmarshal(raw, &bs)
		return bs
	}
	var out []string
	for _, msg := range req.Messages {
		for _, b := range blocks(msg.Content) {
			switch b.Type {
			case "text":
				out = append(out, b.Text)
			case "tool_result":
				var parts []string
				for _, c := range blocks(b.Content) {
					parts = append(parts, c.Text)
				}
				lastResult = strings.Join(parts, "\n")
				out = append(out, lastResult)
			}
		}
	}
	return strings.Join(out, "\n"), lastResult
}

// ToolUse is one tool_use block. Input is the arguments object, as written.
type ToolUse struct {
	// ID defaults to toolu_<step>_<index>.
	ID    string          `json:"id,omitempty"`
	Name  string          `json:"name"`
	Input json.RawMessage `json:"input"`
}

// Usage is what the reply reports; a zero field takes a fixed default so a
// run's token budget moves.
type Usage struct {
	InputTokens  int `json:"inputTokens,omitempty"`
	OutputTokens int `json:"outputTokens,omitempty"`
}

const (
	defaultInputTokens  = 1000
	defaultOutputTokens = 100
	chunkRunes          = 24
)

func (s Script) validate() error {
	for i, st := range s.Steps {
		if st.Text == "" && len(st.ToolUses) == 0 {
			return fmt.Errorf("step %d has no text and no toolUses", i)
		}
		if e := st.Echo; e != nil {
			if (e.From != EchoLastToolResult && e.From != EchoRequestText) || e.After == "" || e.Runes <= 0 {
				return fmt.Errorf("step %d: echo needs from (%s or %s), after and runes", i, EchoLastToolResult, EchoRequestText)
			}
			marked := strings.Contains(st.Text, echoMark) || slices.ContainsFunc(st.ToolUses, func(tu ToolUse) bool {
				return strings.Contains(string(tu.Input), echoMark)
			})
			if !marked {
				return fmt.Errorf("step %d: echo is set and nothing says %s", i, echoMark)
			}
		}
		for j, tu := range st.ToolUses {
			if tu.Name == "" {
				return fmt.Errorf("step %d toolUses[%d]: name is empty", i, j)
			}
			var obj map[string]json.RawMessage
			if err := json.Unmarshal(tu.Input, &obj); err != nil || obj == nil {
				return fmt.Errorf("step %d toolUses[%d] (%s): input must be a JSON object", i, j, tu.Name)
			}
		}
	}
	return nil
}

type Recorded struct {
	N             int             `json:"n"`
	ReceivedAt    time.Time       `json:"receivedAt"`
	Path          string          `json:"path"`
	HasCredential bool            `json:"hasCredential"`
	Body          json.RawMessage `json:"body"`
}

type Mock struct {
	mu     sync.Mutex
	script Script
	next   int
	reqs   []Recorded
	routes []Route
}

func NewMock(s Script) *Mock { return &Mock{script: s} }

// SetScript replaces the script, rewinds the cursor and forgets the requests.
func (m *Mock) SetScript(s Script) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.script, m.next, m.reqs = s, 0, nil
}

// Handler is the API listener: POST /v1/messages.
func (m *Mock) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("POST /v1/messages", m.messages)
	return mux
}

type state struct {
	Served    int        `json:"served"`
	Remaining int        `json:"remaining"`
	Requests  []Recorded `json:"requests"`
}

// AdminHandler is the plain-HTTP listener the test drives:
//
//	GET  /healthz        200
//	GET  /admin/requests every recorded request, and the script's cursor
//	PUT  /admin/script   replace the script (JSON Script), reset cursor and requests
//	PUT  /admin/routes   replace the routes (JSON Routes)
//	POST /admin/reset    rewind the cursor and forget the requests
func (m *Mock) AdminHandler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	mux.HandleFunc("GET /admin/requests", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		st := state{Served: m.next, Remaining: len(m.script.Steps) - m.next, Requests: append([]Recorded{}, m.reqs...)}
		m.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(st)
	})
	mux.HandleFunc("PUT /admin/script", func(w http.ResponseWriter, r *http.Request) {
		var s Script
		dec := json.NewDecoder(io.LimitReader(r.Body, 8<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&s); err != nil {
			http.Error(w, "script: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := s.validate(); err != nil {
			http.Error(w, "script: "+err.Error(), http.StatusBadRequest)
			return
		}
		m.SetScript(s)
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("PUT /admin/routes", func(w http.ResponseWriter, r *http.Request) {
		var rs Routes
		dec := json.NewDecoder(io.LimitReader(r.Body, 8<<20))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&rs); err != nil {
			http.Error(w, "routes: "+err.Error(), http.StatusBadRequest)
			return
		}
		if err := rs.validate(); err != nil {
			http.Error(w, "routes: "+err.Error(), http.StatusBadRequest)
			return
		}
		m.mu.Lock()
		m.routes = rs.Routes
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	mux.HandleFunc("POST /admin/reset", func(w http.ResponseWriter, _ *http.Request) {
		m.mu.Lock()
		m.next, m.reqs = 0, nil
		m.mu.Unlock()
		w.WriteHeader(http.StatusNoContent)
	})
	return mux
}

func (m *Mock) messages(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(io.LimitReader(r.Body, 64<<20))
	if err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "reading the body: "+err.Error())
		return
	}
	var req struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal(body, &req); err != nil {
		apiError(w, http.StatusBadRequest, "invalid_request_error", "the body is not JSON: "+err.Error())
		return
	}

	first, turn := conversation(body)
	m.mu.Lock()
	rec := Recorded{N: len(m.reqs), ReceivedAt: time.Now().UTC(), Path: r.URL.Path, HasCredential: strings.HasPrefix(r.Header.Get("Authorization"), "Bearer "), Body: json.RawMessage(body)}
	m.reqs = append(m.reqs, rec)
	idx := m.next
	var step Step
	var failed, msgID string
	if route, ri := m.route(first); route != nil {
		msgID = fmt.Sprintf("r%d_%d", ri, turn)
		switch {
		case turn < len(route.Steps):
			step = route.Steps[turn]
		case route.Repeat:
			step = route.Steps[len(route.Steps)-1]
		default:
			failed = fmt.Sprintf("mockllm: route %q is exhausted (turn %d, %d steps)", route.Match, turn+1, len(route.Steps))
		}
	} else if idx < len(m.script.Steps) {
		msgID = strconv.Itoa(idx)
		step = m.script.Steps[idx]
		m.next++
	} else {
		failed = fmt.Sprintf("mockllm: the script is exhausted (call %d, %d steps)", idx+1, idx)
	}
	m.mu.Unlock()

	if failed == "" {
		echoed, err := step.apply(body)
		if err != nil {
			failed = err.Error()
		}
		step = echoed
	}
	if failed != "" {
		apiError(w, http.StatusBadRequest, "invalid_request_error", failed)
		return
	}
	if step.DelayMs > 0 {
		select {
		case <-time.After(time.Duration(step.DelayMs) * time.Millisecond):
		case <-r.Context().Done():
			return
		}
	}
	writeStream(w, req.Model, msgID, step)
}

// route is the first route whose match the first user message carries. The
// caller holds m.mu.
func (m *Mock) route(first string) (*Route, int) {
	for i := range m.routes {
		if strings.Contains(first, m.routes[i].Match) {
			return &m.routes[i], i
		}
	}
	return nil, 0
}

// conversation is the text of a request's first user message and the number of
// assistant messages in it.
func conversation(body []byte) (first string, turns int) {
	var req struct {
		Messages []struct {
			Role    string          `json:"role"`
			Content json.RawMessage `json:"content"`
		} `json:"messages"`
	}
	if json.Unmarshal(body, &req) != nil {
		return "", 0
	}
	for i, msg := range req.Messages {
		if msg.Role == "assistant" {
			turns++
		}
		if i != 0 {
			continue
		}
		var blocks []struct {
			Text string `json:"text"`
		}
		if json.Unmarshal(msg.Content, &blocks) == nil {
			for _, b := range blocks {
				first += b.Text + "\n"
			}
			continue
		}
		_ = json.Unmarshal(msg.Content, &first)
	}
	return first, turns
}

func apiError(w http.ResponseWriter, status int, typ, msg string) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(map[string]any{"type": "error", "error": map[string]string{"type": typ, "message": msg}})
}

func writeStream(w http.ResponseWriter, model, msgID string, st Step) {
	in, out := st.Usage.InputTokens, st.Usage.OutputTokens
	if in == 0 {
		in = defaultInputTokens
	}
	if out == 0 {
		out = defaultOutputTokens
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	flusher, _ := w.(http.Flusher)
	send := func(ev any) {
		b, _ := json.Marshal(ev)
		var typ struct {
			Type string `json:"type"`
		}
		_ = json.Unmarshal(b, &typ)
		fmt.Fprintf(w, "event: %s\ndata: %s\n\n", typ.Type, b)
		if flusher != nil {
			flusher.Flush()
		}
	}
	type obj = map[string]any

	send(obj{"type": "message_start", "message": obj{
		"id": "msg_mock_" + msgID, "type": "message", "role": "assistant", "model": model,
		"content": []any{}, "stop_reason": nil, "stop_sequence": nil,
		"usage": obj{"input_tokens": in, "cache_creation_input_tokens": 0, "cache_read_input_tokens": 0, "output_tokens": 1},
	}})
	block := 0
	if st.Text != "" {
		send(obj{"type": "content_block_start", "index": block, "content_block": obj{"type": "text", "text": ""}})
		for _, c := range chunks(st.Text) {
			send(obj{"type": "content_block_delta", "index": block, "delta": obj{"type": "text_delta", "text": c}})
		}
		send(obj{"type": "content_block_stop", "index": block})
		block++
	}
	for j, tu := range st.ToolUses {
		id := tu.ID
		if id == "" {
			id = fmt.Sprintf("toolu_%s_%d", msgID, j)
		}
		var compact bytes.Buffer
		_ = json.Compact(&compact, tu.Input)
		send(obj{"type": "content_block_start", "index": block, "content_block": obj{"type": "tool_use", "id": id, "name": tu.Name, "input": obj{}}})
		for _, c := range chunks(compact.String()) {
			send(obj{"type": "content_block_delta", "index": block, "delta": obj{"type": "input_json_delta", "partial_json": c}})
		}
		send(obj{"type": "content_block_stop", "index": block})
		block++
	}
	stop := "end_turn"
	if len(st.ToolUses) > 0 {
		stop = "tool_use"
	}
	send(obj{"type": "message_delta", "delta": obj{"stop_reason": stop, "stop_sequence": nil}, "usage": obj{"output_tokens": out}})
	send(obj{"type": "message_stop"})
}

func chunks(s string) []string {
	var out []string
	for len(s) > 0 {
		n, size := 0, 0
		for size < len(s) && n < chunkRunes {
			_, w := utf8.DecodeRuneInString(s[size:])
			size += w
			n++
		}
		out = append(out, s[:size])
		s = s[size:]
	}
	return out
}

func parseScript(b []byte) (Script, error) {
	var s Script
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&s); err != nil {
		return Script{}, fmt.Errorf("script: %w", err)
	}
	return s, s.validate()
}
