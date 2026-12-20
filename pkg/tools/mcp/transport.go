package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
	"github.com/kaddieorg/kaddie/pkg/tools/result"
	"github.com/kaddieorg/kaddie/pkg/version"
)

// refusedMethods are the server-to-client requests §7.2 names, the only
// values of the refused-requests metric's method label besides "other".
var refusedMethods = []string{"sampling/createMessage", "elicitation/create", "roots/list"}

var (
	// errSessionGone: the server answered 404 to the session's id.
	errSessionGone = errors.New("the MCP server dropped the session")
	// errProtocol: the server offers no protocol revision kaddie-tools
	// accepts, or only the old HTTP+SSE transport.
	errProtocol = errors.New("protocol unsupported")
	errTooLarge = errors.New("response too large")
)

// transportError is a request that got no HTTP answer: the server is down.
type transportError struct{ err error }

func (e *transportError) Error() string { return "the MCP server did not answer: " + e.err.Error() }
func (e *transportError) Unwrap() error { return e.err }

// rpcError is a JSON-RPC error the server answered.
type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (e *rpcError) Error() string { return fmt.Sprintf("JSON-RPC error %d: %s", e.Code, e.Message) }

type message struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

// session is one initialized MCP session. id is empty for a server that
// issues none.
type session struct {
	id       string
	protocol string
	init     initResult
}

type initResult struct {
	ProtocolVersion string `json:"protocolVersion"`
	ServerInfo      struct {
		Name  string `json:"name"`
		Title string `json:"title"`
	} `json:"serverInfo"`
	Instructions string `json:"instructions"`
}

// conn is the JSON-RPC 2.0 client over Streamable HTTP, on the source's
// egress client.
type conn struct {
	env     registry.Env
	maxResp int
	nextID  atomic.Int64
	// listChanged is called for each notifications/tools/list_changed.
	listChanged func()

	initMu sync.Mutex
	mu     sync.Mutex
	sess   *session

	refusedMu sync.Mutex
	// refusedLogged is when each method's refusal was last logged.
	refusedLogged map[string]time.Time
}

// refusalLogEvery is how often the refusal of one method's requests is
// logged; every one is counted.
const refusalLogEvery = time.Minute

// current is the session in force, or nil.
func (c *conn) current() *session {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.sess
}

// drop forgets s, unless a newer session already replaced it.
func (c *conn) drop(s *session) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.sess == s {
		c.sess = nil
	}
}

// session returns the session in force, initializing one if there is none.
func (c *conn) session(ctx context.Context) (*session, error) {
	c.initMu.Lock()
	defer c.initMu.Unlock()
	if s := c.current(); s != nil {
		return s, nil
	}
	s, err := c.initialize(ctx)
	if err != nil {
		return nil, err
	}
	c.mu.Lock()
	c.sess = s
	c.mu.Unlock()
	return s, nil
}

func (c *conn) initialize(ctx context.Context) (*session, error) {
	params := map[string]any{
		"protocolVersion": ProtocolOffered,
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]string{"name": "kaddie-tools", "version": version.Version},
	}
	raw, header, err := c.request(ctx, nil, "initialize", params)
	var hs *api.Error
	if errors.As(err, &hs) && hs.Reason == api.ReasonHTTPStatus && hs.Details["status"] == http.StatusMethodNotAllowed {
		return nil, fmt.Errorf("%w: the server refuses POST, as one that only offers the old HTTP+SSE transport does", errProtocol)
	}
	if err != nil {
		return nil, err
	}
	var res initResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return nil, fmt.Errorf("the initialize result is not what MCP specifies: %w", err)
	}
	if !slices.Contains(ProtocolsAccepted, res.ProtocolVersion) {
		return nil, fmt.Errorf("%w: the server answered protocol revision %q", errProtocol, res.ProtocolVersion)
	}
	s := &session{id: header.Get("Mcp-Session-Id"), protocol: res.ProtocolVersion, init: res}
	if err := c.notify(ctx, s, "notifications/initialized"); err != nil {
		return nil, err
	}
	return s, nil
}

// call runs method and decodes its result into out, re-initializing once
// if the server dropped the session.
func (c *conn) call(ctx context.Context, method string, params, out any) error {
	for attempt := 0; ; attempt++ {
		s, err := c.session(ctx)
		if err != nil {
			return err
		}
		raw, _, err := c.request(ctx, s, method, params)
		if errors.Is(err, errSessionGone) && attempt == 0 {
			c.drop(s)
			continue
		}
		if err != nil {
			return err
		}
		if err := json.Unmarshal(raw, out); err != nil {
			return fmt.Errorf("the %s result is not what MCP specifies: %w", method, err)
		}
		return nil
	}
}

func (c *conn) newRequest(ctx context.Context, method string, s *session, body []byte) (*http.Request, error) {
	var r io.Reader
	if body != nil {
		r = bytes.NewReader(body)
	}
	req, err := http.NewRequestWithContext(ctx, method, c.env.Config.URL.String(), r)
	if err != nil {
		return nil, err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Accept", "application/json, text/event-stream")
	} else {
		req.Header.Set("Accept", "text/event-stream")
	}
	if s != nil {
		if s.id != "" {
			req.Header.Set("Mcp-Session-Id", s.id)
		}
		req.Header.Set("MCP-Protocol-Version", s.protocol)
	}
	if err := c.env.Creds.Apply(req.Header); err != nil {
		return nil, err
	}
	return req, nil
}

// send POSTs one message and checks the status every answer shares.
func (c *conn) send(ctx context.Context, s *session, msg message) (*http.Response, error) {
	body, err := json.Marshal(msg)
	if err != nil {
		return nil, err
	}
	req, err := c.newRequest(ctx, http.MethodPost, s, body)
	if err != nil {
		return nil, err
	}
	resp, err := c.env.HTTP.Do(req)
	if err != nil {
		return nil, answerError(ctx, err)
	}
	if err := statusError(resp, s); err != nil {
		_ = resp.Body.Close()
		return nil, err
	}
	return resp, nil
}

// answerError maps a failed Do: egress refusals are *api.Error, a context
// that ended is the caller's, anything else means the server is down.
func answerError(ctx context.Context, err error) error {
	var ae *api.Error
	if errors.As(err, &ae) || ctx.Err() != nil {
		return err
	}
	return &transportError{err}
}

func statusError(resp *http.Response, s *session) error {
	switch code := resp.StatusCode; {
	case code/100 == 2:
		return nil
	case code == http.StatusNotFound && s != nil && s.id != "":
		return errSessionGone
	case code == http.StatusUnauthorized, code == http.StatusForbidden:
		return api.NewError(api.ReasonSourceAuthFailed, fmt.Sprintf("the MCP server refused kaddie-tools' credential (HTTP %d)", code))
	default:
		e := api.NewError(api.ReasonHTTPStatus, fmt.Sprintf("the MCP server answered HTTP %d", code))
		e.Retryable = code >= 500
		e.Details = map[string]any{"status": code}
		return e
	}
}

// request sends a JSON-RPC request and returns its result and the answer's
// headers. Server requests and notifications that arrive on the way are
// handled.
func (c *conn) request(ctx context.Context, s *session, method string, params any) (json.RawMessage, http.Header, error) {
	p, err := json.Marshal(params)
	if err != nil {
		return nil, nil, err
	}
	id := strconv.FormatInt(c.nextID.Add(1), 10)
	resp, err := c.send(ctx, s, message{JSONRPC: "2.0", ID: json.RawMessage(id), Method: method, Params: p})
	if err != nil {
		return nil, nil, err
	}
	defer resp.Body.Close()
	body := &capped{r: resp.Body, left: c.maxResp}
	var reply *message
	switch mediaType(resp) {
	case "application/json":
		b, err := io.ReadAll(body)
		if err != nil {
			return nil, nil, c.readError(ctx, err)
		}
		reply, err = c.dispatchAll(ctx, s, b, id)
		if err != nil {
			return nil, nil, err
		}
	case "text/event-stream":
		events := &sseReader{r: bufio.NewReader(body), max: c.maxResp}
		for reply == nil {
			data, err := events.next()
			if err != nil {
				return nil, nil, c.readError(ctx, err)
			}
			if reply, err = c.dispatchAll(ctx, s, data, id); err != nil {
				return nil, nil, err
			}
		}
	default:
		return nil, nil, api.NewError(api.ReasonUnsupportedContentType, fmt.Sprintf("the MCP server answered %s to %s, not JSON or an event stream", resp.Header.Get("Content-Type"), method))
	}
	if reply == nil {
		return nil, nil, fmt.Errorf("the MCP server's answer to %s holds no response", method)
	}
	if reply.Error != nil {
		return nil, nil, reply.Error
	}
	return reply.Result, resp.Header, nil
}

func (c *conn) readError(ctx context.Context, err error) error {
	switch {
	case errors.Is(err, errTooLarge):
		return api.NewError(api.ReasonResponseTooLarge, fmt.Sprintf("the MCP server's answer is over the %d byte limit (maxResponseBytes)", c.maxResp))
	case errors.Is(err, io.EOF):
		return &transportError{errors.New("the answer ended before its response")}
	}
	return answerError(ctx, err)
}

func mediaType(resp *http.Response) string {
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	return mt
}

// dispatchAll handles one JSON-RPC message, or a batch, and returns the
// response to id among them.
func (c *conn) dispatchAll(ctx context.Context, s *session, b []byte, id string) (*message, error) {
	b = bytes.TrimSpace(b)
	var msgs []message
	if len(b) > 0 && b[0] == '[' {
		if err := json.Unmarshal(b, &msgs); err != nil {
			return nil, fmt.Errorf("the MCP server sent a batch that is not JSON-RPC: %w", err)
		}
	} else {
		var m message
		if err := json.Unmarshal(b, &m); err != nil {
			return nil, fmt.Errorf("the MCP server sent a message that is not JSON-RPC: %w", err)
		}
		msgs = []message{m}
	}
	var reply *message
	for i := range msgs {
		m := &msgs[i]
		if m.Method == "" && string(bytes.TrimSpace(m.ID)) == id {
			reply = m
			continue
		}
		c.dispatch(ctx, s, m)
	}
	return reply, nil
}

// dispatch handles a message from the server that answers nothing of ours:
// a request is refused with -32601 and counted, list_changed is passed on,
// and any other notification is ignored.
func (c *conn) dispatch(ctx context.Context, s *session, m *message) {
	switch {
	case m.Method != "" && m.ID != nil:
		label := "other"
		if slices.Contains(refusedMethods, m.Method) {
			label = m.Method
		}
		c.env.Metrics.MCPServerRequestsRefused.WithLabelValues(c.env.Config.Name, label).Inc()
		if c.logRefusal(label) {
			c.env.Log.Warn("mcp server request refused", "method", label, "loggedEvery", refusalLogEvery.String())
		}
		reply := message{JSONRPC: "2.0", ID: m.ID, Error: &rpcError{Code: -32601, Message: "kaddie-tools serves no requests from servers"}}
		sctx, cancel := context.WithTimeout(ctx, c.env.Config.Limits.Timeout)
		defer cancel()
		if resp, err := c.send(sctx, s, reply); err == nil {
			_ = resp.Body.Close()
		}
	case m.Method == "notifications/tools/list_changed":
		c.listChanged()
	}
}

// logRefusal reports whether a refusal of method is logged now: at most
// once per refusalLogEvery.
func (c *conn) logRefusal(method string) bool {
	c.refusedMu.Lock()
	defer c.refusedMu.Unlock()
	if last, ok := c.refusedLogged[method]; ok && time.Since(last) < refusalLogEvery {
		return false
	}
	if c.refusedLogged == nil {
		c.refusedLogged = map[string]time.Time{}
	}
	c.refusedLogged[method] = time.Now()
	return true
}

// notify sends a notification.
func (c *conn) notify(ctx context.Context, s *session, method string) error {
	resp, err := c.send(ctx, s, message{JSONRPC: "2.0", Method: method})
	if err != nil {
		return err
	}
	return resp.Body.Close()
}

// stream holds the GET stream open, handling what arrives on it, until it
// ends. It returns the HTTP status (0 when there was no answer).
func (c *conn) stream(ctx context.Context, s *session) (int, error) {
	req, err := c.newRequest(ctx, http.MethodGet, s, nil)
	if err != nil {
		return 0, err
	}
	resp, err := c.env.HTTP.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK || mediaType(resp) != "text/event-stream" {
		return resp.StatusCode, nil
	}
	events := &sseReader{r: bufio.NewReader(resp.Body), max: c.maxResp}
	for {
		data, err := events.next()
		if err != nil {
			return resp.StatusCode, err
		}
		if _, err := c.dispatchAll(ctx, s, data, ""); err != nil {
			c.env.Log.Warn("mcp stream message ignored", "error", result.Cut(err.Error(), maxLogBytes))
		}
	}
}

// close ends the session on the server, as MCP asks of a client that is done.
func (c *conn) close(ctx context.Context) {
	s := c.current()
	if s == nil || s.id == "" {
		return
	}
	req, err := c.newRequest(ctx, http.MethodDelete, s, nil)
	if err != nil {
		return
	}
	if resp, err := c.env.HTTP.Do(req); err == nil {
		_ = resp.Body.Close()
	}
}

// capped fails with errTooLarge once more than left bytes are read.
type capped struct {
	r    io.Reader
	left int
}

func (c *capped) Read(p []byte) (int, error) {
	if c.left < 0 {
		return 0, errTooLarge
	}
	if len(p) > c.left+1 {
		p = p[:c.left+1]
	}
	n, err := c.r.Read(p)
	c.left -= n
	if c.left < 0 {
		return n, errTooLarge
	}
	return n, err
}

// sseReader reads the data of server-sent events, each at most max bytes.
type sseReader struct {
	r   *bufio.Reader
	max int
}

func (s *sseReader) line() (string, error) {
	var b []byte
	for {
		chunk, err := s.r.ReadSlice('\n')
		b = append(b, chunk...)
		if len(b) > s.max {
			return "", errTooLarge
		}
		switch {
		case errors.Is(err, bufio.ErrBufferFull):
			continue
		case errors.Is(err, io.EOF) && len(b) > 0:
			return strings.TrimRight(string(b), "\r\n"), nil
		case err != nil:
			return "", err
		}
		return strings.TrimRight(string(b), "\r\n"), nil
	}
}

// next returns the data of the next event whose data isn't empty or blank:
// such an event, a keepalive or a priming event, carries no message.
func (s *sseReader) next() ([]byte, error) {
	var data []byte
	has := false
	for {
		l, err := s.line()
		if err != nil {
			if errors.Is(err, io.EOF) && len(bytes.TrimSpace(data)) > 0 {
				return data, nil
			}
			return nil, err
		}
		if l == "" {
			if len(bytes.TrimSpace(data)) > 0 {
				return data, nil
			}
			data, has = nil, false
			continue
		}
		field, value, _ := strings.Cut(l, ":")
		if field != "data" {
			continue
		}
		if has {
			data = append(data, '\n')
		}
		data = append(data, strings.TrimPrefix(value, " ")...)
		has = true
		if len(data) > s.max {
			return nil, errTooLarge
		}
	}
}
