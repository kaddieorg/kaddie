// Package mcp is a mock MCP server (Streamable HTTP) and mock HTTP API for
// kaddie-tools' tests (kaddie-tools tab §7.2, §7.3, §17). It is never
// shipped.
//
// One Server answers two things on its main handler:
//   - MCP JSON-RPC at Config.Path (default /mcp): initialize, ping,
//     tools/list (paged by Config.PageSize) and tools/call, each tool
//     answering its scripted Result, optionally after a Delay. POST answers
//     are JSON, or SSE when Config.SSE is set or a server-to-client message
//     is queued; GET opens the SSE stream that carries list_changed and
//     injected requests (405 with Config.NoStream). Sessions use
//     Mcp-Session-Id unless Config.Stateless: a request with an unknown id
//     gets 404, as after a server restart.
//   - A plain GET API on every other path, from Config.Routes: a fixed
//     status, content type, body or redirect, or an echo of the request as
//     the server received it (for path-encoding tests).
//   - With Config.OAuth, an OAuth 2 client-credentials token endpoint, whose
//     tokens every other request must carry.
//
// Both require Config.Auth's credential, if any: a bearer token, basic
// credentials, header values, and the common name of an mTLS client
// certificate (the listener's TLS config must ask for one: see
// cmd/mock-mcp's -client-ca). Every request the main handler receives is
// recorded, headers included.
//
// # Admin API
//
// The Admin handler, on its own listener, drives the Server at run time.
// Client is its Go client. Endpoints (JSON bodies):
//
//	GET  /healthz            ok
//	GET  /config             the Config in force
//	PUT  /config             replace the Config (sessions are kept)
//	PUT  /tools              replace Config.Tools and send list_changed
//	PUT  /routes             replace Config.Routes
//	POST /notify             send notifications/tools/list_changed
//	POST /inject             send a server-to-client request: {"method": "sampling/createMessage", "params": {...}}
//	POST /expire-sessions    forget every session (the next request with an old id gets 404)
//	PUT  /oauth              replace Config.OAuth: lifetime, failure switch, client
//	POST /revoke-tokens      every token issued so far gets 401
//	GET  /requests           every request recorded since the last reset ([]Request)
//	DELETE /requests         reset the recording and the responses
//	GET  /responses          the client's answers to injected requests ([]json.RawMessage)
//
// A list_changed or injected request goes to every open GET stream at once;
// with none open, it is queued and sent ahead of the answer to the next POST,
// which is then SSE.
package mcp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"
)

// DefaultProtocol is the revision the mock answers when the client asks for
// one it doesn't know and Config.Protocol is empty.
const DefaultProtocol = "2025-06-18"

// Protocols are the revisions the mock agrees to when the client asks.
var Protocols = []string{"2025-03-26", "2025-06-18", "2025-11-25"}

// MaxRecordedBody caps the body a Request records.
const MaxRecordedBody = 64 << 10

// Config is everything the mock serves. It is JSON, for -config, the
// MOCKMCP_CONFIG environment variable and PUT /config.
type Config struct {
	// Path is the MCP endpoint; default /mcp.
	Path string `json:"path,omitempty"`
	// Protocol, when set, is the revision initialize answers whatever the
	// client asked, including one the client doesn't accept.
	Protocol     string     `json:"protocol,omitempty"`
	Instructions string     `json:"instructions,omitempty"`
	ServerInfo   ServerInfo `json:"serverInfo"`
	Tools        []Tool     `json:"tools,omitempty"`
	// PageSize splits tools/list into pages; 0 is one page.
	PageSize int `json:"pageSize,omitempty"`
	// Stateless issues no Mcp-Session-Id.
	Stateless bool `json:"stateless,omitempty"`
	// SSE answers every POST request as an SSE stream.
	SSE bool `json:"sse,omitempty"`
	// NoStream answers GET on the MCP endpoint 405.
	NoStream bool    `json:"noStream,omitempty"`
	Auth     Auth    `json:"auth"`
	Routes   []Route `json:"routes,omitempty"`
	OAuth    *OAuth  `json:"oauth,omitempty"`
}

type ServerInfo struct {
	Name    string `json:"name"`
	Title   string `json:"title,omitempty"`
	Version string `json:"version"`
}

// Auth is the credential every request to the main handler must carry. Each
// field set is required; a request missing one gets 401.
type Auth struct {
	Bearer string     `json:"bearer,omitempty"`
	Basic  *BasicAuth `json:"basic,omitempty"`
	// Headers must each be present with exactly this value.
	Headers map[string]string `json:"headers,omitempty"`
	// ClientCN is the common name the mTLS client certificate must carry.
	ClientCN string `json:"clientCN,omitempty"`
}

type BasicAuth struct {
	Username string `json:"username"`
	Password string `json:"password"`
}

// Tool is one scripted MCP tool.
type Tool struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema,omitempty"`
	Result      Result          `json:"result"`
	// Delay holds the answer back, for timeout and cancellation tests.
	Delay Duration `json:"delay,omitempty"`
}

// Result is what a tools/call of the tool answers.
type Result struct {
	// Text items, in order.
	Text []string `json:"text,omitempty"`
	// Content items appended as they are: image, audio, resource_link,
	// resource.
	Content []json.RawMessage `json:"content,omitempty"`
	// StructuredContent is sent as is.
	StructuredContent json.RawMessage `json:"structuredContent,omitempty"`
	IsError           bool            `json:"isError,omitempty"`
	// Repeat sends each Text item repeated this many times, for large
	// responses.
	Repeat int `json:"repeat,omitempty"`
	// EchoArguments adds a text item holding the call's arguments.
	EchoArguments bool `json:"echoArguments,omitempty"`
	// Error answers with this JSON-RPC error instead of a result.
	Error *RPCError `json:"error,omitempty"`
}

// Route is one path of the plain HTTP API.
type Route struct {
	// Path matches the escaped request path exactly, or as a prefix when it
	// ends in *.
	Path        string            `json:"path"`
	Status      int               `json:"status,omitempty"`
	ContentType string            `json:"contentType,omitempty"`
	Body        string            `json:"body,omitempty"`
	Headers     map[string]string `json:"headers,omitempty"`
	// Location redirects there, with Status (default 302).
	Location string `json:"location,omitempty"`
	// Repeat sends Body this many times.
	Repeat int `json:"repeat,omitempty"`
	// Echo answers application/json describing the request: method, path,
	// rawPath, query and headers other than the credential ones, which only
	// the request log keeps.
	Echo  bool     `json:"echo,omitempty"`
	Delay Duration `json:"delay,omitempty"`
}

// Echo is the body of an echoing Route.
type Echo struct {
	Method  string      `json:"method"`
	Path    string      `json:"path"`
	RawPath string      `json:"rawPath"`
	Query   string      `json:"query"`
	Header  http.Header `json:"header"`
}

// Duration is a time.Duration written as "2s" in JSON.
type Duration time.Duration

func (d Duration) MarshalJSON() ([]byte, error) { return json.Marshal(time.Duration(d).String()) }

func (d *Duration) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return err
	}
	v, err := time.ParseDuration(s)
	*d = Duration(v)
	return err
}

type RPCError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

// Request is one request the main handler received.
type Request struct {
	Time   time.Time   `json:"time"`
	Method string      `json:"method"`
	Path   string      `json:"path"`
	Query  string      `json:"query,omitempty"`
	Header http.Header `json:"header"`
	// RPCMethod is the JSON-RPC method of a POST to the MCP endpoint, or
	// "response" for the client's answer to a server request.
	RPCMethod string `json:"rpcMethod,omitempty"`
	// Body is the request body, cut at MaxRecordedBody.
	Body string `json:"body,omitempty"`
	// ClientCN is the mTLS client certificate's common name, if any.
	ClientCN string `json:"clientCN,omitempty"`
	// Status is the HTTP status answered.
	Status int `json:"status"`
	// Cancelled says the client went away before a delayed answer.
	Cancelled bool `json:"cancelled,omitempty"`
}

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type Server struct {
	mu        sync.Mutex
	cfg       Config
	sessions  map[string]string
	streams   map[chan []byte]struct{}
	pending   [][]byte
	requests  []*Request
	responses []json.RawMessage
	injected  int
	// tokens are the OAuth tokens issued and when each expires; issued counts
	// them.
	tokens map[string]time.Time
	issued int
}

func New(cfg Config) *Server {
	return &Server{cfg: cfg, sessions: map[string]string{}, streams: map[chan []byte]struct{}{}, tokens: map[string]time.Time{}}
}

func (s *Server) path() string {
	if s.cfg.Path == "" {
		return "/mcp"
	}
	return s.cfg.Path
}

// Config is the Config in force.
func (s *Server) Config() Config {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.cfg
}

// SetConfig replaces the Config; sessions and open streams are kept.
func (s *Server) SetConfig(c Config) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg = c
}

// SetTools replaces the tool list and sends list_changed.
func (s *Server) SetTools(tools []Tool) {
	s.mu.Lock()
	s.cfg.Tools = tools
	s.mu.Unlock()
	s.NotifyListChanged()
}

// SetRoutes replaces the HTTP API's routes.
func (s *Server) SetRoutes(routes []Route) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.cfg.Routes = routes
}

// NotifyListChanged sends notifications/tools/list_changed.
func (s *Server) NotifyListChanged() {
	s.send(mustJSON(message{JSONRPC: "2.0", Method: "notifications/tools/list_changed"}))
}

// Inject sends a server-to-client request with method and params.
func (s *Server) Inject(method string, params json.RawMessage) {
	s.mu.Lock()
	s.injected++
	id := mustJSON(fmt.Sprintf("srv-%d", s.injected))
	s.mu.Unlock()
	s.send(mustJSON(message{JSONRPC: "2.0", ID: id, Method: method, Params: params}))
}

func (s *Server) send(msg []byte) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.streams) == 0 {
		s.pending = append(s.pending, msg)
		return
	}
	for ch := range s.streams {
		select {
		case ch <- msg:
		default:
		}
	}
}

// ExpireSessions forgets every session.
func (s *Server) ExpireSessions() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.sessions = map[string]string{}
}

// Requests is every request recorded since the last Reset.
func (s *Server) Requests() []Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]Request, len(s.requests))
	for i, r := range s.requests {
		out[i] = *r
	}
	return out
}

// Responses are the client's answers to injected requests.
func (s *Server) Responses() []json.RawMessage {
	s.mu.Lock()
	defer s.mu.Unlock()
	return slices.Clone(s.responses)
}

// Reset clears the recording and the responses.
func (s *Server) Reset() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.requests, s.responses = nil, nil
}

// statusWriter records the status answered.
type statusWriter struct {
	http.ResponseWriter
	status int
}

func (w *statusWriter) WriteHeader(code int) {
	if w.status == 0 {
		w.status = code
	}
	w.ResponseWriter.WriteHeader(code)
}

func (w *statusWriter) Write(b []byte) (int, error) {
	if w.status == 0 {
		w.status = http.StatusOK
	}
	return w.ResponseWriter.Write(b)
}

func (w *statusWriter) Flush() {
	if f, ok := w.ResponseWriter.(http.Flusher); ok {
		f.Flush()
	}
}

// Handler serves MCP and the HTTP API.
func (s *Server) Handler() http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		body, _ := io.ReadAll(io.LimitReader(r.Body, 8<<20))
		rec := &Request{Time: time.Now(), Method: r.Method, Path: r.URL.EscapedPath(), Query: r.URL.RawQuery, Header: r.Header.Clone()}
		if len(body) > MaxRecordedBody {
			rec.Body = string(body[:MaxRecordedBody])
		} else {
			rec.Body = string(body)
		}
		if r.TLS != nil && len(r.TLS.PeerCertificates) > 0 {
			rec.ClientCN = r.TLS.PeerCertificates[0].Subject.CommonName
		}
		s.mu.Lock()
		s.requests = append(s.requests, rec)
		cfg := s.cfg
		mcpPath := s.path()
		s.mu.Unlock()
		sw := &statusWriter{ResponseWriter: w}
		defer func() {
			s.mu.Lock()
			rec.Status = sw.status
			s.mu.Unlock()
		}()

		if o := cfg.OAuth; o != nil && r.URL.Path == o.path() {
			// The token endpoint takes its own credential, but the same
			// client certificate.
			if !authorized(Auth{ClientCN: cfg.Auth.ClientCN}, r, rec.ClientCN) {
				http.Error(sw, "unauthorized", http.StatusUnauthorized)
				return
			}
			s.issueToken(sw, r, *o, body)
			return
		}
		if !authorized(cfg.Auth, r, rec.ClientCN) || cfg.OAuth != nil && !s.validToken(r) {
			sw.Header().Set("WWW-Authenticate", `Bearer realm="mock"`)
			http.Error(sw, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.URL.Path != mcpPath {
			s.route(sw, r, cfg.Routes, rec)
			return
		}
		switch r.Method {
		case http.MethodPost:
			s.post(sw, r, body, rec)
		case http.MethodGet:
			s.stream(sw, r)
		case http.MethodDelete:
			s.mu.Lock()
			delete(s.sessions, r.Header.Get("Mcp-Session-Id"))
			s.mu.Unlock()
			sw.WriteHeader(http.StatusOK)
		default:
			http.Error(sw, "method not allowed", http.StatusMethodNotAllowed)
		}
	})
}

func authorized(a Auth, r *http.Request, cn string) bool {
	h := r.Header.Get("Authorization")
	if a.Bearer != "" && h != "Bearer "+a.Bearer {
		return false
	}
	if a.Basic != nil {
		u, p, ok := r.BasicAuth()
		if !ok || u != a.Basic.Username || p != a.Basic.Password {
			return false
		}
	}
	for k, v := range a.Headers {
		if r.Header.Get(k) != v {
			return false
		}
	}
	return a.ClientCN == "" || cn == a.ClientCN
}

func (s *Server) route(w http.ResponseWriter, r *http.Request, routes []Route, rec *Request) {
	path := r.URL.EscapedPath()
	for _, rt := range routes {
		prefix, isPrefix := strings.CutSuffix(rt.Path, "*")
		if path != rt.Path && (!isPrefix || !strings.HasPrefix(path, prefix)) {
			continue
		}
		if !s.wait(r.Context(), time.Duration(rt.Delay), rec) {
			return
		}
		for k, v := range rt.Headers {
			w.Header().Set(k, v)
		}
		status := rt.Status
		switch {
		case rt.Location != "":
			w.Header().Set("Location", rt.Location)
			if status == 0 {
				status = http.StatusFound
			}
		case rt.Echo:
			w.Header().Set("Content-Type", "application/json")
			rt.Body = string(mustJSON(Echo{Method: r.Method, Path: r.URL.Path, RawPath: path, Query: r.URL.RawQuery, Header: echoedHeader(r.Header)}))
		case rt.ContentType != "":
			w.Header().Set("Content-Type", rt.ContentType)
		}
		if status == 0 {
			status = http.StatusOK
		}
		w.WriteHeader(status)
		_, _ = io.WriteString(w, strings.Repeat(rt.Body, max(rt.Repeat, 1)))
		return
	}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(http.StatusNotFound)
	_, _ = io.WriteString(w, `{"error":"no route"}`)
}

// credentialHeaders are left out of an echo: a source that echoes a
// credential fails admission (spec §6.1), so the echo models one that passes.
var credentialHeaders = []string{"Authorization", "Proxy-Authorization", "X-Api-Key", "Cookie"}

func echoedHeader(h http.Header) http.Header {
	out := h.Clone()
	for _, k := range credentialHeaders {
		out.Del(k)
	}
	return out
}

// wait sleeps d, or until the client goes away, which it records.
func (s *Server) wait(ctx context.Context, d time.Duration, rec *Request) bool {
	if d <= 0 {
		return true
	}
	select {
	case <-time.After(d):
		return true
	case <-ctx.Done():
		s.mu.Lock()
		rec.Cancelled = true
		s.mu.Unlock()
		return false
	}
}

func (s *Server) post(w http.ResponseWriter, r *http.Request, body []byte, rec *Request) {
	var msg message
	if err := json.Unmarshal(body, &msg); err != nil || msg.JSONRPC != "2.0" {
		http.Error(w, "not a JSON-RPC 2.0 message", http.StatusBadRequest)
		return
	}
	s.mu.Lock()
	rec.RPCMethod = msg.Method
	if msg.Method == "" {
		rec.RPCMethod = "response"
		s.responses = append(s.responses, slices.Clone(json.RawMessage(body)))
	}
	cfg := s.cfg
	s.mu.Unlock()
	if msg.Method == "initialize" {
		s.initialize(w, msg, cfg)
		return
	}
	if !cfg.Stateless {
		id := r.Header.Get("Mcp-Session-Id")
		s.mu.Lock()
		proto, ok := s.sessions[id]
		s.mu.Unlock()
		switch {
		case id == "":
			http.Error(w, "Mcp-Session-Id is required", http.StatusBadRequest)
			return
		case !ok:
			http.Error(w, "unknown session", http.StatusNotFound)
			return
		case r.Header.Get("MCP-Protocol-Version") != "" && r.Header.Get("MCP-Protocol-Version") != proto:
			http.Error(w, "MCP-Protocol-Version does not match the session", http.StatusBadRequest)
			return
		}
	}
	if msg.ID == nil {
		w.WriteHeader(http.StatusAccepted)
		return
	}
	var result any
	var rpcErr *RPCError
	switch msg.Method {
	case "ping":
		result = struct{}{}
	case "tools/list":
		result = toolsList(cfg, msg.Params)
	case "tools/call":
		var ok bool
		if result, rpcErr, ok = s.call(r.Context(), cfg, msg.Params, rec); !ok {
			return
		}
	default:
		rpcErr = &RPCError{Code: -32601, Message: "method not found"}
	}
	reply := message{JSONRPC: "2.0", ID: msg.ID, Error: rpcErr}
	if rpcErr == nil {
		reply.Result = mustJSON(result)
	}
	s.answer(w, cfg, mustJSON(reply))
}

// answer writes reply as JSON, or as SSE behind any queued messages.
func (s *Server) answer(w http.ResponseWriter, cfg Config, reply []byte) {
	s.mu.Lock()
	queued := s.pending
	s.pending = nil
	s.mu.Unlock()
	if !cfg.SSE && len(queued) == 0 {
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(reply)
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	for _, m := range append(queued, reply) {
		writeEvent(w, m)
	}
}

func writeEvent(w http.ResponseWriter, msg []byte) {
	_, _ = fmt.Fprintf(w, "event: message\ndata: %s\n\n", msg)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
}

func (s *Server) initialize(w http.ResponseWriter, msg message, cfg Config) {
	var params struct {
		ProtocolVersion string `json:"protocolVersion"`
	}
	_ = json.Unmarshal(msg.Params, &params)
	proto := cfg.Protocol
	if proto == "" {
		proto = DefaultProtocol
		if slices.Contains(Protocols, params.ProtocolVersion) {
			proto = params.ProtocolVersion
		}
	}
	if !cfg.Stateless {
		id := newID()
		s.mu.Lock()
		s.sessions[id] = proto
		s.mu.Unlock()
		w.Header().Set("Mcp-Session-Id", id)
	}
	result := map[string]any{
		"protocolVersion": proto,
		"capabilities":    map[string]any{"tools": map[string]any{"listChanged": true}},
		"serverInfo":      cfg.ServerInfo,
	}
	if cfg.Instructions != "" {
		result["instructions"] = cfg.Instructions
	}
	s.answer(w, cfg, mustJSON(message{JSONRPC: "2.0", ID: msg.ID, Result: mustJSON(result)}))
}

type toolDef struct {
	Name        string          `json:"name"`
	Title       string          `json:"title,omitempty"`
	Description string          `json:"description,omitempty"`
	InputSchema json.RawMessage `json:"inputSchema"`
}

func toolsList(cfg Config, params json.RawMessage) map[string]any {
	var p struct {
		Cursor string `json:"cursor"`
	}
	_ = json.Unmarshal(params, &p)
	start, _ := strconv.Atoi(p.Cursor)
	start = min(max(start, 0), len(cfg.Tools))
	end := len(cfg.Tools)
	if cfg.PageSize > 0 {
		end = min(start+cfg.PageSize, end)
	}
	tools := make([]toolDef, 0, end-start)
	for _, t := range cfg.Tools[start:end] {
		schema := t.InputSchema
		if schema == nil {
			schema = json.RawMessage(`{"type":"object"}`)
		}
		tools = append(tools, toolDef{Name: t.Name, Title: t.Title, Description: t.Description, InputSchema: schema})
	}
	out := map[string]any{"tools": tools}
	if end < len(cfg.Tools) {
		out["nextCursor"] = strconv.Itoa(end)
	}
	return out
}

func (s *Server) call(ctx context.Context, cfg Config, params json.RawMessage, rec *Request) (any, *RPCError, bool) {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	_ = json.Unmarshal(params, &p)
	i := slices.IndexFunc(cfg.Tools, func(t Tool) bool { return t.Name == p.Name })
	if i < 0 {
		return nil, &RPCError{Code: -32602, Message: "unknown tool " + p.Name}, true
	}
	t := cfg.Tools[i]
	if !s.wait(ctx, time.Duration(t.Delay), rec) {
		return nil, nil, false
	}
	if t.Result.Error != nil {
		return nil, t.Result.Error, true
	}
	content := []json.RawMessage{}
	for _, text := range t.Result.Text {
		content = append(content, mustJSON(map[string]string{"type": "text", "text": strings.Repeat(text, max(t.Result.Repeat, 1))}))
	}
	if t.Result.EchoArguments {
		args := p.Arguments
		if args == nil {
			args = json.RawMessage(`{}`)
		}
		content = append(content, mustJSON(map[string]string{"type": "text", "text": string(args)}))
	}
	content = append(content, t.Result.Content...)
	out := map[string]any{"content": content}
	if t.Result.StructuredContent != nil {
		out["structuredContent"] = t.Result.StructuredContent
	}
	if t.Result.IsError {
		out["isError"] = true
	}
	return out, nil, true
}

func (s *Server) stream(w http.ResponseWriter, r *http.Request) {
	s.mu.Lock()
	cfg := s.cfg
	_, known := s.sessions[r.Header.Get("Mcp-Session-Id")]
	s.mu.Unlock()
	switch {
	case cfg.NoStream:
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	case !cfg.Stateless && !known:
		http.Error(w, "unknown session", http.StatusNotFound)
		return
	}
	ch := make(chan []byte, 16)
	s.mu.Lock()
	s.streams[ch] = struct{}{}
	queued := s.pending
	s.pending = nil
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.streams, ch)
		s.mu.Unlock()
	}()
	w.Header().Set("Content-Type", "text/event-stream")
	w.WriteHeader(http.StatusOK)
	if f, ok := w.(http.Flusher); ok {
		f.Flush()
	}
	for _, m := range queued {
		writeEvent(w, m)
	}
	for {
		select {
		case m := <-ch:
			writeEvent(w, m)
		case <-r.Context().Done():
			return
		}
	}
}

// Streams is how many GET streams are open.
func (s *Server) Streams() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.streams)
}

func newID() string {
	b := make([]byte, 16)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err)
	}
	return b
}
