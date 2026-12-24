package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
)

// Admin serves the admin API of the package doc.
func (s *Server) Admin() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /healthz", func(w http.ResponseWriter, _ *http.Request) { _, _ = io.WriteString(w, "ok") })
	mux.HandleFunc("GET /config", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.Config()) })
	mux.HandleFunc("PUT /config", func(w http.ResponseWriter, r *http.Request) {
		var c Config
		if decode(w, r, &c) {
			s.SetConfig(c)
		}
	})
	mux.HandleFunc("PUT /tools", func(w http.ResponseWriter, r *http.Request) {
		var t []Tool
		if decode(w, r, &t) {
			s.SetTools(t)
		}
	})
	mux.HandleFunc("PUT /routes", func(w http.ResponseWriter, r *http.Request) {
		var rt []Route
		if decode(w, r, &rt) {
			s.SetRoutes(rt)
		}
	})
	mux.HandleFunc("POST /notify", func(http.ResponseWriter, *http.Request) { s.NotifyListChanged() })
	mux.HandleFunc("POST /inject", func(w http.ResponseWriter, r *http.Request) {
		var in Injection
		if decode(w, r, &in) {
			s.Inject(in.Method, in.Params)
		}
	})
	mux.HandleFunc("POST /expire-sessions", func(http.ResponseWriter, *http.Request) { s.ExpireSessions() })
	mux.HandleFunc("PUT /oauth", func(w http.ResponseWriter, r *http.Request) {
		var o OAuth
		if decode(w, r, &o) {
			s.SetOAuth(o)
		}
	})
	mux.HandleFunc("POST /revoke-tokens", func(http.ResponseWriter, *http.Request) { s.RevokeTokens() })
	mux.HandleFunc("GET /requests", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.Requests()) })
	mux.HandleFunc("DELETE /requests", func(http.ResponseWriter, *http.Request) { s.Reset() })
	mux.HandleFunc("GET /responses", func(w http.ResponseWriter, _ *http.Request) { writeJSON(w, s.Responses()) })
	return mux
}

// Injection is the body of POST /inject.
type Injection struct {
	Method string          `json:"method"`
	Params json.RawMessage `json:"params,omitempty"`
}

func decode(w http.ResponseWriter, r *http.Request, v any) bool {
	dec := json.NewDecoder(r.Body)
	dec.DisallowUnknownFields()
	if err := dec.Decode(v); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}

// Client drives a mock's admin API, for tests that run it out of process
// (the kind e2e tests, through a port-forward or a Service).
type Client struct {
	// URL is the admin listener's base URL, such as http://127.0.0.1:18081.
	URL  string
	HTTP *http.Client
}

func (c *Client) do(ctx context.Context, method, path string, in, out any) error {
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, strings.TrimSuffix(c.URL, "/")+path, body)
	if err != nil {
		return err
	}
	hc := c.HTTP
	if hc == nil {
		hc = http.DefaultClient
	}
	resp, err := hc.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	b, err := io.ReadAll(resp.Body)
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("mock admin %s %s: %s: %s", method, path, resp.Status, bytes.TrimSpace(b))
	}
	if out != nil {
		return json.Unmarshal(b, out)
	}
	return nil
}

func (c *Client) Config(ctx context.Context) (Config, error) {
	var cfg Config
	err := c.do(ctx, http.MethodGet, "/config", nil, &cfg)
	return cfg, err
}

func (c *Client) SetConfig(ctx context.Context, cfg Config) error {
	return c.do(ctx, http.MethodPut, "/config", cfg, nil)
}

// SetTools replaces the tools and sends list_changed.
func (c *Client) SetTools(ctx context.Context, tools []Tool) error {
	return c.do(ctx, http.MethodPut, "/tools", tools, nil)
}

func (c *Client) SetRoutes(ctx context.Context, routes []Route) error {
	return c.do(ctx, http.MethodPut, "/routes", routes, nil)
}

func (c *Client) NotifyListChanged(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/notify", nil, nil)
}

// Inject sends a server-to-client request, such as sampling/createMessage.
func (c *Client) Inject(ctx context.Context, method string, params json.RawMessage) error {
	return c.do(ctx, http.MethodPost, "/inject", Injection{Method: method, Params: params}, nil)
}

func (c *Client) ExpireSessions(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/expire-sessions", nil, nil)
}

func (c *Client) SetOAuth(ctx context.Context, o OAuth) error {
	return c.do(ctx, http.MethodPut, "/oauth", o, nil)
}

func (c *Client) RevokeTokens(ctx context.Context) error {
	return c.do(ctx, http.MethodPost, "/revoke-tokens", nil, nil)
}

func (c *Client) Requests(ctx context.Context) ([]Request, error) {
	var out []Request
	err := c.do(ctx, http.MethodGet, "/requests", nil, &out)
	return out, err
}

// Reset clears the recorded requests and responses.
func (c *Client) Reset(ctx context.Context) error {
	return c.do(ctx, http.MethodDelete, "/requests", nil, nil)
}

func (c *Client) Responses(ctx context.Context) ([]json.RawMessage, error) {
	var out []json.RawMessage
	err := c.do(ctx, http.MethodGet, "/responses", nil, &out)
	return out, err
}
