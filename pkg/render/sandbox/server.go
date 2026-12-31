package sandbox

import (
	"bytes"
	"context"
	"errors"
	"io"
	"io/fs"
	"net"
	"net/http"
	"os"
	"os/exec"
	"regexp"
	"time"

	"github.com/kaddieorg/kaddie/pkg/render"
	"github.com/kaddieorg/kaddie/pkg/render/internal/capped"
)

const (
	maxStderrBytes = 64 << 10
	// pipeWait is how long a program that a finished render left behind may
	// hold on to its output.
	pipeWait = time.Second
)

// Serve answers renders on the Unix socket until ctx is done, one at a time.
// It replaces a socket file that an earlier run left. The binary must call
// RunIfChild.
func Serve(ctx context.Context, socket string) error {
	exe, err := os.Executable()
	if err != nil {
		return err
	}
	if err := os.Remove(socket); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}
	listener, err := (&net.ListenConfig{}).Listen(ctx, "unix", socket)
	if err != nil {
		return err
	}
	mux := http.NewServeMux()
	mux.Handle("POST /render", &server{exe: exe, turn: make(chan struct{}, 1)})
	srv := &http.Server{
		Handler:           mux,
		BaseContext:       func(net.Listener) context.Context { return ctx },
		ReadHeaderTimeout: 10 * time.Second,
	}
	done := make(chan error, 1)
	go func() { done <- srv.Serve(listener) }()
	select {
	case err := <-done:
		return err
	case <-ctx.Done():
	}
	// ctx has stopped the render, so this doesn't take long.
	return srv.Shutdown(context.WithoutCancel(ctx))
}

type server struct {
	exe string
	// turn holds one token: the memory limit is for the container.
	turn chan struct{}
}

func (s *server) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	body, err := io.ReadAll(r.Body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	req, err := decodeRequest(body)
	if err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	select {
	case s.turn <- struct{}{}:
		defer func() { <-s.turn }()
	case <-r.Context().Done():
		return
	}
	out, err := s.render(r.Context(), body, req.Limits)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	_, _ = w.Write(out)
}

// render runs one child and returns the result it printed, or one that says
// how it ended.
func (s *server) render(parent context.Context, request []byte, limits Limits) ([]byte, error) {
	ctx, cancel := context.WithTimeout(parent, limits.Timeout)
	defer cancel()
	stdout := capped.Buffer{Max: limits.maxResultBytes()}
	stderr := capped.Buffer{Max: maxStderrBytes}
	cmd := exec.CommandContext(ctx, s.exe, childArg)
	// Not nil, which would pass on the environment of the container.
	cmd.Env = []string{}
	cmd.Stdin = bytes.NewReader(request)
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	cmd.WaitDelay = pipeWait
	err := runGroup(cmd)

	var exit *exec.ExitError
	switch {
	case stdout.Exceeded:
		return result{Limit: render.LimitOutputBytes}.encode()
	case err == nil, errors.Is(err, exec.ErrWaitDelay):
		return stdout.Bytes(), nil
	case parent.Err() != nil:
		return nil, parent.Err()
	case ctx.Err() != nil:
		return result{Limit: render.LimitTimeout}.encode()
	case !errors.As(err, &exit):
		return nil, err
	case killed(exit), outOfMemory.Match(stderr.Bytes()):
		return result{Limit: render.LimitMemory}.encode()
	}
	return failure(crash(exit, string(stderr.Bytes()))).encode()
}

// outOfMemory matches what the Go runtime prints when it gets no more memory.
// Its garbage collector can crash then: a bare SIGSEGV is the runtime's own,
// where one in other Go code is a panic.
var outOfMemory = regexp.MustCompile(`(?m)^(fatal error: .*(out of memory|cannot allocate memory)|SIGSEGV: segmentation violation)`)
