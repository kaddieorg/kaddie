// Package sandbox runs renders in the render-sandbox container (GitOps §8.3),
// each in a process of its own with an empty environment and limits, and lets
// the controller ask for one over a Unix socket.
package sandbox

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"time"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/render"
)

// Request asks for one render of a deploy path.
type Request struct {
	// Tree is the absolute path of a checkout of the repository, as the
	// sandbox sees it. Nothing may change it during the render.
	Tree         string              `json:"tree"`
	DeployPath   v1alpha1.DeployPath `json:"deployPath"`
	Capabilities render.Capabilities `json:"capabilities"`
	Limits       Limits              `json:"limits"`
	// Files are paths in the repository. The answer says which were read.
	Files []string `json:"files,omitempty"`
}

// Limits bound one render (GitOps §8.3).
type Limits struct {
	Timeout time.Duration `json:"timeout"`
	// MemoryBytes is the memory limit of the container. The render gets
	// serverMemoryBytes less.
	MemoryBytes int64 `json:"memoryBytes"`
	OutputBytes int64 `json:"outputBytes"`
	Objects     int   `json:"objects"`
}

// serverMemoryBytes is what the server needs beside a render. Were the
// container to run out of memory, the kernel would kill both.
const serverMemoryBytes = 64 << 20

// Validate says why no render could run within the limits, or returns nil.
func (l Limits) Validate() error {
	if l.Timeout <= 0 || l.OutputBytes <= 0 || l.Objects <= 0 {
		return errors.New("the limits must be above zero")
	}
	if l.MemoryBytes <= serverMemoryBytes {
		return fmt.Errorf("the memory limit must be above %d bytes, which the sandbox itself needs", serverMemoryBytes)
	}
	return nil
}

// maxResultBytes leaves room for a message and the JSON around the objects.
func (l Limits) maxResultBytes() int64 { return l.OutputBytes + 8<<10 }

// result is what came of a render. One field is set, or Objects with Read.
type result struct {
	Objects []map[string]any `json:"objects,omitzero"`
	// Read are the indexes in Request.Files of those the render read.
	Read         []int        `json:"read,omitempty"`
	Unrenderable string       `json:"unrenderable,omitempty"`
	Limit        render.Limit `json:"limit,omitempty"`
	// Error is why the render couldn't be tried.
	Error string `json:"error,omitempty"`
}

func (r result) encode() ([]byte, error) {
	var out bytes.Buffer
	enc := json.NewEncoder(&out)
	// Escapes would count against the output limit.
	enc.SetEscapeHTML(false)
	err := enc.Encode(r)
	return out.Bytes(), err
}

func failure(err error) result {
	var unrenderable *render.UnrenderableError
	var limit *render.LimitError
	switch {
	case errors.As(err, &unrenderable):
		return result{Unrenderable: unrenderable.Message}
	case errors.As(err, &limit):
		return result{Limit: limit.Limit}
	}
	return result{Error: err.Error()}
}

func decodeRequest(b []byte) (Request, error) {
	var req Request
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&req); err != nil {
		return Request{}, err
	}
	return req, req.Limits.Validate()
}
