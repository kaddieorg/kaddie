package sandbox

import (
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"runtime/debug"
	"slices"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/render"
)

// childArg makes the binary render once and exit.
const childArg = "render-child"

// RunIfChild must be the first call in main. If Serve started this process to
// do one render, it does that and exits. Otherwise it returns.
func RunIfChild() {
	if len(os.Args) != 2 || os.Args[1] != childArg {
		return
	}
	stdout := os.Stdout
	// Whatever a tool prints by itself must not end up in the result.
	os.Stdout = os.Stderr
	if err := runChild(os.Stdin, stdout); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	os.Exit(0)
}

func runChild(stdin io.Reader, stdout io.Writer) error {
	body, err := io.ReadAll(stdin)
	if err != nil {
		return err
	}
	req, err := decodeRequest(body)
	if err != nil {
		return err
	}
	memory := req.Limits.MemoryBytes - serverMemoryBytes
	debug.SetMemoryLimit(memory / 10 * 9)
	if err := limitMemory(memory); err != nil {
		return fmt.Errorf("limit the memory: %w", err)
	}
	out, err := renderOnce(req).encode()
	if err != nil {
		return err
	}
	_, err = stdout.Write(out)
	return err
}

func renderOnce(req Request) result {
	// Cleaned from the root, as pkg/gitproposal compares deploy paths.
	dir := filepath.FromSlash(path.Join(".", path.Clean("/" + req.DeployPath.Path)[1:]))
	exists, err := dirIn(req.Tree, dir)
	if err != nil {
		return failure(err)
	}
	var rendered render.Result
	if exists {
		rendered, err = render.Render(filepath.Join(req.Tree, dir), req.DeployPath, req.Capabilities,
			render.Limits{OutputBytes: req.Limits.OutputBytes, Objects: req.Limits.Objects})
		if err != nil {
			return failure(err)
		}
	}
	out := make([]map[string]any, 0, len(rendered.Objects))
	for _, o := range rendered.Objects {
		out = append(out, o.Object)
	}
	read, err := readOf(req, rendered.Files)
	if err != nil {
		return failure(err)
	}
	return result{Objects: out, Read: read}
}

// readOf returns the indexes of the req.Files that are among read, which holds
// absolute paths with symlinks resolved. It compares names and opens no file,
// so a symlink among req.Files is never read, only its target.
func readOf(req Request, read []string) ([]int, error) {
	if len(req.Files) == 0 || len(read) == 0 {
		return nil, nil
	}
	tree, err := filepath.EvalSymlinks(req.Tree)
	if err != nil {
		return nil, err
	}
	var out []int
	for i, file := range req.Files {
		if slices.Contains(read, filepath.Join(tree, filepath.FromSlash(file))) {
			out = append(out, i)
		}
	}
	return out, nil
}

// dirIn reports whether dir exists in tree. A symlink that leads out of the
// tree makes the deploy path unrenderable.
func dirIn(tree, dir string) (bool, error) {
	root, err := os.OpenRoot(tree)
	if err != nil {
		return false, err
	}
	defer func() { _ = root.Close() }()
	_, err = root.Stat(dir)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, render.Unrenderable(err)
	}
	return true, nil
}

// crash describes a child that exited without a result, from its stderr.
func crash(exit error, stderr string) error {
	last := ""
	for line := range strings.Lines(stderr) {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "panic:") || strings.HasPrefix(line, "fatal error:") {
			last = line
			break
		}
		if line != "" {
			last = line
		}
	}
	return render.Unrenderable(fmt.Errorf("the tool stopped without a result (%w): %s", exit, last))
}
