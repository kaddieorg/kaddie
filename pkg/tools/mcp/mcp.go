// Package mcp is the mcp source type (kaddie-tools tab §7.2, D24, D27): a
// small MCP client over Streamable HTTP, written by hand on the source's
// egress client, that uses only initialize, tools/list and tools/call.
//
// # Session
//
// kaddie-tools offers protocol revision ProtocolOffered and accepts any of
// ProtocolsAccepted; a server answering another, or refusing POST as one
// that only speaks the old HTTP+SSE transport does, makes the source
// ProtocolUnsupported. It declares no client capabilities, sends the
// initialized notification, then carries Mcp-Session-Id (when the server
// issues one) and MCP-Protocol-Version on every request, with the source's
// credential. A 404 to the session's id re-initializes once. Answers come as
// JSON or as an SSE stream. Every request the server sends the client
// (sampling, elicitation, roots, anything) is answered with JSON-RPC error
// -32601 and counted in kaddie_tools_mcp_server_requests_refused_total.
//
// # Tool list
//
// Run re-lists at start, every RelistInterval, and on
// notifications/tools/list_changed, which arrives on the optional GET stream
// (a server answering 405 has none; the interval then does) or inside a POST
// answer, at most once per ListChangedGap. tools/list is followed across
// pages up to MaxTools; one that takes more than MaxListPages pages or
// ListTimeouts source timeouts fails. Every tool the server offers is listed
// (D24); the installer's tool entries overlay the ones they name
// (schema.ApplyOverlay), and one naming a tool the server doesn't offer is
// ToolNotOffered. A tool that isn't what MCP specifies is unavailable on its
// own, and a name listed twice keeps its first tool. The registry checks
// names and schemas, and logs and counts definition changes, since the
// Listing has LiveDefinitions.
//
// Until the first list succeeds the source is Unreachable (or
// ProtocolUnsupported), retried with a backoff from BackoffMin to
// BackoffMax, and at once, the backoff started over, when the registry sees
// the source's credential come back (Wake). A source that has listed keeps
// its last good list when the server goes away; Up is false and its calls
// fail SourceUnavailable until a re-list succeeds.
//
// # Calls
//
// tools/call carries the validated arguments plus the overlay's fixed
// values. Text content is joined with newlines; structuredContent, as
// compact JSON, is used only when there is no text; any other content is
// dropped with a one-line note. isError becomes ToolError with the text, cut
// at MaxErrorBytes. Nothing in a result or definition is ever fetched.
package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
	"github.com/kaddieorg/kaddie/pkg/tools/result"
	"github.com/kaddieorg/kaddie/pkg/tools/schema"
)

// ProtocolOffered is the revision kaddie-tools asks for at initialize.
const ProtocolOffered = "2025-06-18"

// ProtocolsAccepted are the revisions a server may answer.
var ProtocolsAccepted = []string{"2025-03-26", "2025-06-18", "2025-11-25"}

const (
	RelistInterval = 5 * time.Minute
	BackoffMin     = 5 * time.Second
	BackoffMax     = 5 * time.Minute
	// ListChangedGap is the least time between the starts of two re-lists
	// when the second is one list_changed (or a failed call) asks for.
	ListChangedGap = 10 * time.Second
	// MaxTools is the most tools one server's list may hold.
	MaxTools = 1000
	// MaxListPages is the most pages one tools/list may take, and
	// ListTimeouts how many source timeouts it may take in all: a list
	// that needs more fails.
	MaxListPages = 100
	ListTimeouts = 10
	// MaxErrorBytes cuts an isError result's text.
	MaxErrorBytes = 4 << 10
	// MaxSummaryRunes cuts the summary search_tools shows for the source.
	MaxSummaryRunes = 200
	// maxLogBytes cuts text the server controls in a log line.
	maxLogBytes = 1 << 10
)

// Source is one mcp source.
type Source struct {
	env  registry.Env
	conn *conn
	timing

	// wake asks for a re-list, no sooner than listChangedGap after the last;
	// now asks for one at once.
	wake, now chan struct{}
	// reset makes the next re-list start the backoff over.
	reset atomic.Bool
	up    atomic.Bool

	mu      sync.Mutex
	listing registry.Listing
	served  bool
}

// timing is when a Source re-lists.
type timing struct {
	relistEvery, backoffMin, backoffMax, listChangedGap time.Duration
}

// New is the mcp Factory.
func New(env registry.Env) (registry.Source, error) {
	return newSource(env, timing{relistEvery: RelistInterval, backoffMin: BackoffMin, backoffMax: BackoffMax, listChangedGap: ListChangedGap}), nil
}

func newSource(env registry.Env, t timing) *Source {
	s := &Source{
		env: env, timing: t,
		wake:    make(chan struct{}, 1),
		now:     make(chan struct{}, 1),
		listing: registry.Listing{Unavailable: []registry.Unavailable{{Reason: api.AvailUnreachable}}, LiveDefinitions: true},
	}
	s.conn = &conn{env: env, maxResp: env.Config.Limits.MaxResponseBytes, listChanged: s.poke}
	return s
}

func (s *Source) List() registry.Listing {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.listing
}

func (s *Source) Up() bool { return s.up.Load() }

func (s *Source) poke() {
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

// Wake re-lists now, the backoff started over: the source's credential came
// back.
func (s *Source) Wake() {
	s.reset.Store(true)
	select {
	case s.now <- struct{}{}:
	default:
	}
}

// Run re-lists until ctx ends, calling changed after every attempt.
func (s *Source) Run(ctx context.Context, changed func()) {
	go s.listen(ctx)
	defer func() {
		cctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), time.Second)
		defer cancel()
		s.conn.close(cctx)
	}()
	failures := 0
	for {
		select {
		case <-s.wake:
		default:
		}
		if s.reset.Swap(false) {
			failures = 0
		}
		started, wait := time.Now(), s.relistEvery
		if err := s.relist(ctx); err != nil {
			if ctx.Err() != nil {
				return
			}
			failures++
			wait = min(s.backoffMin<<min(failures-1, 30), s.backoffMax)
		} else {
			failures = 0
		}
		changed()
		if !s.sleep(ctx, wait, started) {
			return
		}
	}
}

// sleep waits for the next re-list: after wait, on a Wake, or on a poke but
// no sooner than listChangedGap after started. Pokes in the meantime are
// coalesced into that one re-list. It reports false once ctx ends.
func (s *Source) sleep(ctx context.Context, wait time.Duration, started time.Time) bool {
	t := time.NewTimer(wait)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
		return true
	case <-s.now:
		return true
	case <-s.wake:
	}
	gap := time.NewTimer(time.Until(started.Add(s.listChangedGap)))
	defer gap.Stop()
	select {
	case <-ctx.Done():
		return false
	case <-t.C:
	case <-s.now:
	case <-gap.C:
	}
	return true
}

// listen keeps the GET stream open while the server has one. A stream that
// fails is retried with the backoff; one that served restarts it.
func (s *Source) listen(ctx context.Context) {
	delay := s.backoffMin
	for {
		wait := s.backoffMin
		if sess := s.conn.current(); sess != nil {
			switch status, _ := s.conn.stream(ctx, sess); status {
			case 405:
				s.env.Log.Info("mcp server has no GET stream: list changes are seen at the next re-list", "every", s.relistEvery.String())
				return
			case 200:
				delay = s.backoffMin
			case 404:
				if sess.id != "" {
					s.conn.drop(sess)
					s.poke()
				}
				fallthrough
			default:
				wait, delay = delay, min(delay*2, s.backoffMax)
			}
		}
		select {
		case <-ctx.Done():
			return
		case <-time.After(wait):
		}
	}
}

// relist lists the tools and publishes the listing. A failure keeps the
// last good listing, if there is one.
func (s *Source) relist(ctx context.Context) error {
	tools, sess, err := s.listTools(ctx)
	if err != nil {
		s.up.Store(false)
		reason := api.AvailUnreachable
		if errors.Is(err, errProtocol) {
			reason = api.AvailProtocolUnsupported
		}
		var ae *api.Error
		if errors.As(err, &ae) && ae.Details["reason"] == api.AvailTokenRequestFailed {
			reason = api.AvailTokenRequestFailed
		}
		s.mu.Lock()
		if !s.served {
			s.listing = registry.Listing{Unavailable: []registry.Unavailable{{Reason: reason}}, LiveDefinitions: true}
		}
		s.mu.Unlock()
		if ctx.Err() == nil {
			s.env.Log.Warn("mcp source not listed", "reason", reason, "error", result.Cut(err.Error(), maxLogBytes))
		}
		return err
	}
	l := s.build(tools)
	l.Protocol, l.Summary = sess.protocol, summary(sess.init)
	s.mu.Lock()
	s.listing, s.served = l, true
	s.mu.Unlock()
	s.up.Store(true)
	return nil
}

type serverTool struct {
	Name        string          `json:"name"`
	Description string          `json:"description"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func (s *Source) listTools(ctx context.Context) ([]json.RawMessage, *session, error) {
	var tools []json.RawMessage
	cursor := ""
	seen := map[[sha256.Size]byte]bool{}
	whole := ListTimeouts * s.env.Config.Limits.Timeout
	lctx, cancel := context.WithTimeout(ctx, whole)
	defer cancel()
	for pages := 1; ; pages++ {
		var page struct {
			Tools      []json.RawMessage `json:"tools"`
			NextCursor string            `json:"nextCursor"`
		}
		params := map[string]any{}
		if cursor != "" {
			params["cursor"] = cursor
		}
		rctx, cancel := context.WithTimeout(lctx, s.env.Config.Limits.Timeout)
		err := s.conn.call(rctx, "tools/list", params, &page)
		cancel()
		if err != nil && lctx.Err() != nil && ctx.Err() == nil {
			return nil, nil, fmt.Errorf("tools/list took over %v (%d source timeouts) across %d pages", whole, ListTimeouts, pages)
		}
		if err != nil {
			return nil, nil, err
		}
		tools = append(tools, page.Tools...)
		if len(tools) > MaxTools {
			s.env.Log.Warn("mcp server offers more tools than kaddie-tools indexes", "max", MaxTools)
			tools = tools[:MaxTools]
			break
		}
		key := sha256.Sum256([]byte(page.NextCursor))
		if page.NextCursor == "" || seen[key] {
			break
		}
		if pages == MaxListPages {
			return nil, nil, fmt.Errorf("tools/list goes on past %d pages", MaxListPages)
		}
		seen[key] = true
		cursor = page.NextCursor
	}
	sess := s.conn.current()
	if sess == nil {
		return nil, nil, &transportError{errors.New("the session ended while listing")}
	}
	return tools, sess, nil
}

// build applies the installer's overrides to the server's tools. A tool
// that isn't what MCP specifies is unavailable on its own: NameInvalid, as
// "#<position>", when it has no usable name, else SchemaInvalid. A name
// listed again keeps its first tool.
func (s *Source) build(tools []json.RawMessage) registry.Listing {
	overrides := map[string]config.Tool{}
	for _, t := range s.env.Config.Tools {
		overrides[t.Name] = t
	}
	offered := map[string]bool{}
	var repeated []string
	l := registry.Listing{LiveDefinitions: true}
	for i, raw := range tools {
		st, reason, err := decodeTool(raw)
		if offered[st.Name] {
			repeated = append(repeated, st.Name)
			continue
		}
		if err != nil {
			name := st.Name
			if reason == api.AvailNameInvalid {
				name = fmt.Sprintf("#%d", i+1)
			} else {
				offered[name] = true
			}
			s.env.Log.Warn("mcp server listed a tool that is not what MCP specifies", "tool", result.Cut(catalog.DisplayName(s.env.Config.Name, name), maxLogBytes), "reason", reason, "error", result.Cut(err.Error(), maxLogBytes))
			l.Unavailable = append(l.Unavailable, registry.Unavailable{Tool: name, Reason: reason})
			continue
		}
		offered[st.Name] = true
		t := registry.Tool{Name: st.Name, Description: st.Description, InputSchema: st.InputSchema}
		var fixed map[string]json.RawMessage
		if ov, ok := overrides[st.Name]; ok {
			t.Overridden = true
			if ov.Description != "" {
				t.Description = ov.Description
			}
			o, err := schema.ApplyOverlay(st.InputSchema, ov.Inputs)
			if err != nil {
				reason := api.AvailSchemaInvalid
				var le *schema.LoosensError
				if errors.As(err, &le) {
					reason = api.AvailOverlayLoosens
				}
				s.env.Log.Warn("tool overlay refused", "tool", catalog.DisplayName(s.env.Config.Name, st.Name), "reason", reason, "error", result.Cut(err.Error(), maxLogBytes))
				l.Unavailable = append(l.Unavailable, registry.Unavailable{Tool: st.Name, Reason: reason})
				continue
			}
			t.InputSchema, t.Overlaid, fixed = o.Schema, o.Changed, o.Fixed
		}
		t.Handle = s.handler(st.Name, fixed)
		l.Tools = append(l.Tools, t)
	}
	for _, ov := range s.env.Config.Tools {
		if !offered[ov.Name] {
			l.Unavailable = append(l.Unavailable, registry.Unavailable{Tool: ov.Name, Reason: api.AvailToolNotOffered})
		}
	}
	if len(repeated) > 0 {
		s.env.Log.Warn("mcp server listed a tool more than once: the first is kept", "tools", result.Cut(strings.Join(repeated, ", "), maxLogBytes))
	}
	return l
}

// decodeTool reads one tool of a tools/list page. On an error, reason is
// NameInvalid when the tool has no usable name, else SchemaInvalid with
// st.Name set.
func decodeTool(raw json.RawMessage) (st serverTool, reason string, err error) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil {
		return st, api.AvailNameInvalid, errors.New("the tool is not a JSON object")
	}
	if err := json.Unmarshal(fields["name"], &st.Name); err != nil || st.Name == "" {
		return serverTool{}, api.AvailNameInvalid, errors.New("the tool's name is not a non-empty string")
	}
	name := st.Name
	if err := json.Unmarshal(raw, &st); err != nil {
		return serverTool{Name: name}, api.AvailSchemaInvalid, err
	}
	return st, "", nil
}

// summary is what search_tools shows for the source (§9.5): the first line
// of the instructions, else the server's title, else its name.
func summary(r initResult) string {
	line, _, _ := strings.Cut(strings.TrimSpace(r.Instructions), "\n")
	for _, s := range []string{line, r.ServerInfo.Title, r.ServerInfo.Name} {
		if s = strings.TrimSpace(s); s != "" {
			if utf8.RuneCountInString(s) > MaxSummaryRunes {
				s = string([]rune(s)[:MaxSummaryRunes])
			}
			return s
		}
	}
	return ""
}

func (s *Source) handler(name string, fixed map[string]json.RawMessage) catalog.Handler {
	return func(ctx context.Context, c catalog.Call) (catalog.Result, error) {
		args := map[string]json.RawMessage{}
		if len(c.Args) > 0 && string(c.Args) != "null" {
			if err := json.Unmarshal(c.Args, &args); err != nil {
				return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments must be a JSON object")
			}
		}
		for k, v := range fixed {
			args[k] = v
		}
		var res callResult
		if err := s.conn.call(ctx, "tools/call", map[string]any{"name": name, "arguments": args}, &res); err != nil {
			return catalog.Result{}, s.callError(ctx, err)
		}
		return shape(res)
	}
}

func (s *Source) callError(ctx context.Context, err error) error {
	var ae *api.Error
	var re *rpcError
	var te *transportError
	switch {
	// Sender's own SourceUnavailable says more than the deadline that may
	// have passed while it waited for a token.
	case errors.As(err, &ae) && ae.Reason == api.ReasonSourceUnavailable:
		return ae
	case ctx.Err() != nil:
		return ctx.Err()
	case errors.As(err, &ae):
		return ae
	case errors.As(err, &re):
		return api.NewError(api.ReasonToolError, result.Cut(fmt.Sprintf("the MCP server refused the call: %s", re.Message), MaxErrorBytes))
	case errors.As(err, &te):
		s.up.Store(false)
		s.poke()
		return sourceUnavailable(s.env.Config.Name, api.AvailUnreachable)
	case errors.Is(err, errProtocol):
		return sourceUnavailable(s.env.Config.Name, api.AvailProtocolUnsupported)
	}
	return api.NewError(api.ReasonToolError, result.Cut("the MCP server's answer could not be read: "+err.Error(), MaxErrorBytes))
}

func sourceUnavailable(source, reason string) *api.Error {
	e := api.NewError(api.ReasonSourceUnavailable, "tool source "+source+" is unavailable: "+reason)
	e.Details = map[string]any{"reason": reason}
	return e
}

type callResult struct {
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
	StructuredContent json.RawMessage `json:"structuredContent"`
	IsError           bool            `json:"isError"`
}

// droppedKinds are the content types a note names; anything else is "other".
var droppedKinds = []string{"image", "audio", "resource_link", "resource"}

// shape turns a tools/call result into what the model gets (§7.2).
func shape(res callResult) (catalog.Result, error) {
	var texts []string
	dropped := map[string]int{}
	var order []string
	for _, c := range res.Content {
		if c.Type == "text" {
			texts = append(texts, c.Text)
			continue
		}
		kind := "other"
		for _, k := range droppedKinds {
			if c.Type == k {
				kind = k
			}
		}
		if dropped[kind] == 0 {
			order = append(order, kind)
		}
		dropped[kind]++
	}
	content, contentType := strings.Join(texts, "\n"), "text/plain"
	structured := len(res.StructuredContent) > 0 && string(res.StructuredContent) != "null"
	if len(texts) == 0 && structured {
		var compact bytes.Buffer
		if json.Compact(&compact, res.StructuredContent) == nil {
			content, contentType = compact.String(), "application/json"
		}
	}
	if res.IsError {
		if content == "" {
			content = "the tool reported an error and gave no text"
		}
		return catalog.Result{}, api.NewError(api.ReasonToolError, result.Cut(content, MaxErrorBytes))
	}
	if len(order) > 0 {
		var parts []string
		n := 0
		for _, k := range order {
			parts = append(parts, fmt.Sprintf("%d %s", dropped[k], k))
			n += dropped[k]
		}
		note := fmt.Sprintf("[kaddie-tools dropped %d non-text content item(s): %s]", n, strings.Join(parts, ", "))
		if content != "" {
			content += "\n"
		}
		content, contentType = content+note, "text/plain"
	}
	return catalog.Result{ContentType: contentType, Content: content}, nil
}
