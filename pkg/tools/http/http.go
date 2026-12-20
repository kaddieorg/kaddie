// Package http is the http source type (kaddie-tools tab §7.3, D25): one
// read-only tool per endpoint the installer declares, sent as a GET through
// the source's egress client.
//
// The installer writes each tool's description, inputs and request; the
// tools come from the config, so the listing never changes and nothing is
// probed. A call builds the URL from the request's templates (request.go),
// sends it with the source's credentials, and shapes the response
// (response.go). Arguments arrive validated against the tool's schema.
package http

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"net/http"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/config"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/registry"
)

// Accept is the Accept header of every request (§7.3).
const Accept = "application/json, text/plain;q=0.5"

type source struct{ listing registry.Listing }

func (s *source) List() registry.Listing { return s.listing }

// Run returns at once: the tools come from the config.
func (s *source) Run(context.Context, func()) {}

// Up is always true: an http source has no health probe, so a source that
// stops answering fails each call rather than leaving the catalog.
func (s *source) Up() bool { return true }

// New is the http registry.Factory.
func New(env registry.Env) (registry.Source, error) {
	src := &source{}
	for _, t := range env.Config.Tools {
		ep, err := newEndpoint(env, t)
		if err != nil {
			return nil, fmt.Errorf("tool %s: %w", t.Name, err)
		}
		in, err := inputSchema(t)
		if err != nil {
			return nil, fmt.Errorf("tool %s: %w", t.Name, err)
		}
		src.listing.Tools = append(src.listing.Tools, registry.Tool{
			Name: t.Name, Description: t.Description, InputSchema: in, Handle: ep.handle,
		})
	}
	return src, nil
}

// inputSchema is the tool's schema: its inputs, closed (§9.4).
func inputSchema(t config.Tool) (json.RawMessage, error) {
	props := t.Inputs
	if props == nil {
		props = map[string]json.RawMessage{}
	}
	return json.Marshal(struct {
		Type                 string                     `json:"type"`
		Properties           map[string]json.RawMessage `json:"properties"`
		Required             []string                   `json:"required,omitempty"`
		AdditionalProperties bool                       `json:"additionalProperties"`
	}{"object", props, t.Required, false})
}

// endpoint is one tool: its request template and what sends it.
type endpoint struct {
	source      string
	tool        string
	target      target
	client      *egress.Client
	creds       *registry.Credentials
	maxResponse int
	log         *slog.Logger
}

func newEndpoint(env registry.Env, t config.Tool) (*endpoint, error) {
	tg, err := newTarget(env.Config.URL, t)
	if err != nil {
		return nil, err
	}
	return &endpoint{
		source: env.Config.Name, tool: catalog.DisplayName(env.Config.Name, t.Name), target: tg,
		client: env.HTTP, creds: env.Creds, maxResponse: env.Config.Limits.MaxResponseBytes, log: env.Log,
	}, nil
}

func (e *endpoint) handle(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var args map[string]json.RawMessage
	if len(bytes.TrimSpace(c.Args)) == 0 {
		c.Args = json.RawMessage(`{}`)
	}
	if err := json.Unmarshal(c.Args, &args); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "the arguments are not a JSON object")
	}
	u, err := e.target.url(args)
	if err != nil {
		return catalog.Result{}, err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return catalog.Result{}, err
	}
	req.Header.Set("Accept", Accept)
	if err := e.creds.Apply(req.Header); err != nil {
		return catalog.Result{}, err
	}
	resp, err := e.client.Do(req)
	if err != nil {
		return catalog.Result{}, e.failed(ctx, err)
	}
	defer resp.Body.Close()
	return e.shape(ctx, resp)
}
