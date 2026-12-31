package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"slices"
	"strings"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	utiljson "k8s.io/apimachinery/pkg/util/json"

	"github.com/kaddieorg/kaddie/pkg/render"
)

// answerGrace is what the sandbox gets on top of the time limit to answer.
const answerGrace = 10 * time.Second

// ErrInterrupted: the sandbox went away during the render. Every limit it
// enforces itself has an answer, so a render that does this again and again
// is taking the container down.
var ErrInterrupted = errors.New("the render sandbox stopped during the render")

// Client asks the render-sandbox container for renders.
type Client struct{ http http.Client }

func NewClient(socket string) *Client {
	return &Client{http.Client{Transport: &http.Transport{
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", socket)
		},
	}}}
}

// Rendered is what came of one deploy path in one tree.
type Rendered struct {
	Objects []unstructured.Unstructured
	// Read are the Request.Files that the render was seen to read.
	Read []string
}

// Render renders one deploy path in one tree, as render.Render does. A tree
// that doesn't have the path gives no objects.
//
// An *render.UnrenderableError or *render.LimitError is about the deploy path
// and would come back. Any other error, ErrInterrupted included, is about the
// sandbox. The answer is not trusted: it is held to the limits again.
func (c *Client) Render(ctx context.Context, req Request) (Rendered, error) {
	if err := req.Limits.Validate(); err != nil {
		return Rendered{}, err
	}
	body, err := json.Marshal(req)
	if err != nil {
		return Rendered{}, err
	}
	answerCtx, cancel := context.WithTimeout(ctx, req.Limits.Timeout+answerGrace)
	defer cancel()
	answer, err := c.post(answerCtx, body, req.Limits.maxResultBytes())
	switch {
	case err == nil:
		return parseAnswer(answer, req)
	case ctx.Err() != nil:
		return Rendered{}, ctx.Err()
	case answerCtx.Err() != nil:
		return Rendered{}, &render.LimitError{Limit: render.LimitTimeout}
	}
	return Rendered{}, err
}

func (c *Client) post(ctx context.Context, body []byte, max int64) ([]byte, error) {
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, "http://render-sandbox/render", bytes.NewReader(body))
	if err != nil {
		return nil, err
	}
	resp, err := c.http.Do(httpReq)
	var network *net.OpError
	if errors.As(err, &network) && network.Op == "dial" {
		return nil, fmt.Errorf("connect to the render sandbox: %w", err)
	}
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInterrupted, err)
	}
	defer func() { _ = resp.Body.Close() }()
	answer, err := io.ReadAll(io.LimitReader(resp.Body, max+1))
	if err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInterrupted, err)
	}
	if int64(len(answer)) > max {
		return nil, &render.LimitError{Limit: render.LimitOutputBytes}
	}
	if resp.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("the render sandbox answered %d: %.1024q", resp.StatusCode, strings.TrimSpace(string(answer)))
	}
	return answer, nil
}

func parseAnswer(answer []byte, req Request) (Rendered, error) {
	var res result
	if err := utiljson.Unmarshal(answer, &res); err != nil {
		return Rendered{}, fmt.Errorf("the render sandbox's answer: %w", err)
	}
	switch {
	case res.Error != "":
		return Rendered{}, fmt.Errorf("the render sandbox couldn't render: %.1024q", res.Error)
	case res.Unrenderable != "":
		return Rendered{}, render.Unrenderable(errors.New(res.Unrenderable))
	case res.Limit != "":
		if !slices.Contains([]render.Limit{render.LimitTimeout, render.LimitMemory, render.LimitOutputBytes, render.LimitObjects}, res.Limit) {
			return Rendered{}, fmt.Errorf("the render sandbox names an unknown limit: %.64q", res.Limit)
		}
		return Rendered{}, &render.LimitError{Limit: res.Limit}
	case res.Objects == nil:
		return Rendered{}, errors.New("the render sandbox's answer is empty")
	case len(res.Objects) > req.Limits.Objects:
		return Rendered{}, &render.LimitError{Limit: render.LimitObjects}
	}
	out := make([]unstructured.Unstructured, 0, len(res.Objects))
	for _, content := range res.Objects {
		o := unstructured.Unstructured{Object: content}
		if o.GetAPIVersion() == "" || o.GetKind() == "" {
			return Rendered{}, errors.New("the render sandbox's answer holds something that is no Kubernetes object")
		}
		out = append(out, o)
	}
	read := make([]string, 0, len(res.Read))
	for _, i := range res.Read {
		if i < 0 || i >= len(req.Files) {
			return Rendered{}, fmt.Errorf("the render sandbox read file %d of the %d it was asked about", i, len(req.Files))
		}
		read = append(read, req.Files[i])
	}
	return Rendered{Objects: out, Read: read}, nil
}
