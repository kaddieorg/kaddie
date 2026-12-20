package http

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/egress"
	"github.com/kaddieorg/kaddie/pkg/tools/result"
)

const (
	// MaxErrorBody is how much of a non-2xx body an HttpStatus error carries.
	MaxErrorBody = 1 << 10
	// MaxJSONDepth is the deepest nesting a JSON response may have.
	MaxJSONDepth = 64
)

// shape is §7.3's response table.
func (e *endpoint) shape(ctx context.Context, resp *http.Response) (catalog.Result, error) {
	code := resp.StatusCode
	switch {
	case code == http.StatusUnauthorized || code == http.StatusForbidden:
		err := api.NewError(api.ReasonSourceAuthFailed, fmt.Sprintf("the source refused kaddie-tools' credentials with HTTP %d", code))
		err.Details = map[string]any{"status": code}
		return catalog.Result{}, err
	case code < 200 || code > 299:
		body, _ := io.ReadAll(io.LimitReader(resp.Body, MaxErrorBody+1))
		excerpt := strings.ToValidUTF8(result.Cut(string(body), MaxErrorBody), "\uFFFD")
		err := api.NewError(api.ReasonHTTPStatus, fmt.Sprintf("the source answered HTTP %d: %s", code, excerpt))
		err.Retryable = code >= 500
		err.Details = map[string]any{"status": code}
		return catalog.Result{}, err
	}
	mt, _, _ := mime.ParseMediaType(resp.Header.Get("Content-Type"))
	isJSON := mt == "application/json" || strings.HasSuffix(mt, "+json")
	if !isJSON && !strings.HasPrefix(mt, "text/") {
		return catalog.Result{}, api.NewError(api.ReasonUnsupportedContentType,
			fmt.Sprintf("the source answered with content type %q: only JSON and text/* are returned", resp.Header.Get("Content-Type")))
	}
	body, err := egress.ReadLimited(resp, e.maxResponse)
	if err != nil {
		return catalog.Result{}, e.failed(ctx, err)
	}
	if !isJSON {
		return catalog.Result{ContentType: mt, Content: strings.ToValidUTF8(string(body), "\uFFFD")}, nil
	}
	var compact bytes.Buffer
	if err := json.Compact(&compact, body); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonUnsupportedContentType, "the source's response says it is JSON but doesn't parse as JSON")
	}
	if depth(compact.Bytes()) > MaxJSONDepth {
		return catalog.Result{}, api.NewError(api.ReasonUnsupportedContentType, fmt.Sprintf("the source's JSON response nests deeper than %d", MaxJSONDepth))
	}
	return catalog.Result{ContentType: "application/json", Content: compact.String()}, nil
}

// depth is how deeply valid JSON nests: 0 for a scalar, 1 for a flat array.
func depth(b []byte) int {
	deepest, d := 0, 0
	inString, escaped := false, false
	for _, c := range b {
		switch {
		case escaped:
			escaped = false
		case inString:
			escaped = c == '\\'
			inString = c != '"'
		case c == '"':
			inString = true
		case c == '{' || c == '[':
			d++
			deepest = max(deepest, d)
		case c == '}' || c == ']':
			d--
		}
	}
	return deepest
}

// failed maps an error from sending or reading. kaddie-tools' own refusals
// and the call's context ending pass through for the server to map; any other
// failure means the source didn't answer.
func (e *endpoint) failed(ctx context.Context, err error) error {
	var ae *api.Error
	if errors.As(err, &ae) || ctx.Err() != nil {
		return err
	}
	cause := err
	var ue *url.Error
	if errors.As(err, &ue) {
		cause = ue.Err
	}
	e.log.Warn("source request failed", "tool", e.tool, "error", cause.Error())
	unavailable := api.NewError(api.ReasonSourceUnavailable, "tool source "+e.source+" is unavailable: "+api.AvailUnreachable)
	unavailable.Details = map[string]any{"reason": api.AvailUnreachable}
	return unavailable
}
