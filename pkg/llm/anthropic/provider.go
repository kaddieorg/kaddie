// Package anthropic is the llm.Provider adapter for the Anthropic Messages API
// (harness §4.8, plan T5.1). It streams every call, sends no sampling
// parameters, bounds each call by Config.Timeout, takes its endpoint and
// credential only from Config, and leaves provider-side compaction off.
package anthropic

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	sdk "github.com/anthropics/anthropic-sdk-go/v2"
	"github.com/anthropics/anthropic-sdk-go/v2/option"

	"github.com/kaddieorg/kaddie/pkg/llm"
)

const Name = "anthropic"

// Config is the agent's llm: block (harness §4.8.1).
type Config struct {
	// Provider, when set, must be "anthropic".
	Provider string
	// Endpoint is the API base URL and the only LLM endpoint the agent calls.
	// The agent's NetworkPolicy has no egress rules, so this code is the only
	// limit: nothing from the environment overrides it. It is https; plain
	// http is accepted for a loopback host only.
	Endpoint string
	Model    string
	// CredentialsFile holds the API key, as mounted from the credentials
	// Secret. It is read once, by New.
	CredentialsFile string
	// MaxOutputTokens is used for a request that doesn't set its own.
	MaxOutputTokens int
	// Timeout bounds one whole call, retries included.
	Timeout time.Duration
}

type Provider struct {
	cfg    Config
	client sdk.Client
}

var _ llm.Provider = (*Provider)(nil)

func New(cfg Config) (*Provider, error) {
	if cfg.Provider != "" && cfg.Provider != Name {
		return nil, fmt.Errorf("anthropic: provider %q is not %q", cfg.Provider, Name)
	}
	u, err := url.Parse(cfg.Endpoint)
	if err != nil || (u.Scheme != "http" && u.Scheme != "https") || u.Host == "" {
		return nil, fmt.Errorf("anthropic: endpoint %q is not an http(s) URL", cfg.Endpoint)
	}
	if u.Scheme == "http" && !loopback(u.Hostname()) {
		return nil, fmt.Errorf("anthropic: endpoint %q must be https: the API key travels with every call", cfg.Endpoint)
	}
	if cfg.Model == "" {
		return nil, errors.New("anthropic: model is empty")
	}
	if cfg.MaxOutputTokens <= 0 {
		return nil, fmt.Errorf("anthropic: maxOutputTokens %d must be positive", cfg.MaxOutputTokens)
	}
	if cfg.Timeout <= 0 {
		return nil, fmt.Errorf("anthropic: timeout %s must be positive", cfg.Timeout)
	}
	key, err := os.ReadFile(cfg.CredentialsFile)
	if err != nil {
		return nil, fmt.Errorf("anthropic: reading credentials file: %w", err)
	}
	apiKey := strings.TrimSpace(string(key))
	if apiKey == "" {
		return nil, fmt.Errorf("anthropic: credentials file %s is empty", cfg.CredentialsFile)
	}
	client := sdk.NewClient(
		option.WithoutEnvironmentDefaults(),
		option.WithHTTPClient(&http.Client{}),
		option.WithBaseURL(cfg.Endpoint),
		option.WithAPIKey(apiKey),
	)
	return &Provider{cfg: cfg, client: client}, nil
}

func loopback(host string) bool {
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

func (p *Provider) Name() string   { return Name }
func (p *Provider) Model() string  { return p.cfg.Model }
func (p *Provider) Caps() llm.Caps { return llm.Caps{Compaction: llm.CompactionNone} }

// Complete makes one streamed call and returns the accumulated reply. The SDK
// retries a request that failed before streaming began with its default
// policy; a stream that fails midway is not retried. Complete returns an
// *llm.Error for every failure of the call itself.
func (p *Provider) Complete(ctx context.Context, req llm.Request) (llm.Response, error) {
	params, err := p.params(req)
	if err != nil {
		return llm.Response{}, fmt.Errorf("anthropic: building request: %w", err)
	}
	callCtx, cancel := context.WithTimeout(ctx, p.cfg.Timeout)
	defer cancel()

	stream := p.client.Messages.NewStreaming(callCtx, params)
	defer stream.Close()

	var msg sdk.Message
	args := toolArguments{}
	stopped := false
	for stream.Next() {
		ev := stream.Current()
		args.observe(ev)
		stopped = stopped || ev.Type == "message_stop"
		if err := msg.Accumulate(ev); err != nil {
			return llm.Response{}, &llm.Error{Message: "anthropic: malformed stream: " + err.Error(), Err: err}
		}
	}
	if err := stream.Err(); err != nil {
		return llm.Response{}, p.callError(ctx, callCtx, err)
	}
	if !stopped {
		return llm.Response{}, p.callError(ctx, callCtx, errors.New("stream ended before message_stop"))
	}
	return response(msg, args), nil
}

// toolArguments keeps each tool call's argument JSON as streamed. The SDK
// replaces arguments that were cut off (stop_reason max_tokens) with {},
// which would look like a valid call with no arguments; the agent must see
// the malformed text and answer the model with an error instead.
type toolArguments map[int64]*bytes.Buffer

func (a toolArguments) observe(ev sdk.MessageStreamEventUnion) {
	if ev.Type != "content_block_delta" || ev.Delta.Type != "input_json_delta" || ev.Delta.PartialJSON == "" {
		return
	}
	b := a[ev.Index]
	if b == nil {
		b = new(bytes.Buffer)
		a[ev.Index] = b
	}
	b.WriteString(ev.Delta.PartialJSON)
}

func (p *Provider) callError(parent, call context.Context, err error) error {
	if parent.Err() != nil {
		return parent.Err()
	}
	if errors.Is(call.Err(), context.DeadlineExceeded) {
		return &llm.Error{Retryable: true, Message: fmt.Sprintf("anthropic: call exceeded its %s timeout", p.cfg.Timeout), Err: context.DeadlineExceeded}
	}
	var apierr *sdk.Error
	if errors.As(err, &apierr) {
		return fromAPIError(apierr)
	}
	return &llm.Error{Retryable: true, Message: "anthropic: " + err.Error(), Err: err}
}

func fromAPIError(e *sdk.Error) *llm.Error {
	msg := fmt.Sprintf("anthropic: %s", e.Message)
	if t := e.Type(); t != "" {
		msg = fmt.Sprintf("anthropic: %s: %s", t, e.Message)
	}
	if e.StatusCode != 0 {
		msg = fmt.Sprintf("%s (HTTP %d)", msg, e.StatusCode)
	}
	if e.RequestID != "" {
		msg += " request-id " + e.RequestID
	}
	return &llm.Error{Retryable: retryable(e), Status: e.StatusCode, Message: msg, Err: e}
}

// retryable is true for failures that clear up on their own. An error event
// inside an already-open stream arrives with status 200, so its type decides.
func retryable(e *sdk.Error) bool {
	switch e.Type() {
	case sdk.ErrorTypeOverloadedError, sdk.ErrorTypeRateLimitError, sdk.ErrorTypeAPIError, sdk.ErrorTypeTimeoutError:
		return true
	}
	s := e.StatusCode
	return s == http.StatusRequestTimeout || s == http.StatusConflict || s == http.StatusTooManyRequests || s >= 500
}
