// Package render renders a deploy path to the Kubernetes objects it declares
// (GitOps §8.1), with the Helm and Kustomize command trees linked in: no
// shell, and no helm or kubectl binary.
//
// Without extraArgs that turn one on, nothing here reaches the network or the
// cluster, or runs a plugin. What extraArgs turn on is limited only by the
// container it runs in (GitOps §5.3).
package render

import (
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"unicode"

	"github.com/spf13/cobra"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

// Capabilities describe the cluster to Helm templates, in place of what Helm
// was built with.
type Capabilities struct {
	// KubeVersion is the gitVersion the API server reports.
	KubeVersion string `json:"kubeVersion"`
	// APIVersions are the served group versions and kinds, such as "apps/v1"
	// and "apps/v1/Deployment".
	APIVersions []string `json:"apiVersions"`
}

// UnrenderableError says why the tool can't render a deploy path.
type UnrenderableError struct {
	// Message is the tool's error on one line, cut to maxMessageBytes. It can
	// quote the file the error is about.
	Message string
}

func (e *UnrenderableError) Error() string { return e.Message }

const maxMessageBytes = 1024

// Unrenderable returns an UnrenderableError with err's message, or err itself
// if that is a LimitError.
func Unrenderable(err error) error {
	var limit *LimitError
	if errors.As(err, &limit) {
		return limit
	}
	const cut = " [...] "
	msg := strings.Map(func(r rune) rune {
		if !unicode.IsPrint(r) {
			return ' '
		}
		return r
	}, err.Error())
	msg = strings.Join(strings.Fields(msg), " ")
	// The cause is usually at the end of a long error.
	if half := (maxMessageBytes - len(cut)) / 2; len(msg) > maxMessageBytes {
		msg = strings.ToValidUTF8(msg[:half], "") + cut + strings.ToValidUTF8(msg[len(msg)-half:], "")
	}
	return &UnrenderableError{Message: msg}
}

// process is held during a render, which uses the state of the process.
var process sync.Mutex

// Result is what came of a render that succeeded.
type Result struct {
	// Objects are in the order the tool prints them, with the items of lists as
	// objects of their own. An object without a namespace has none here either.
	Objects []unstructured.Unstructured
	// Files are the files the tool was seen to read: absolute, with symlinks
	// resolved. They can be incomplete, and are never one it didn't read. A
	// Helm render lists only the files that its flags name, not its chart.
	Files []string
}

// ReadsOutside reports whether the tool of d may read files outside its path.
func ReadsOutside(d v1alpha1.DeployPath) bool {
	return d.Tool == "Kustomize" || d.Tool == "Helm" && len(d.ExtraArgs) > 0
}

// readFiles are the entries of Result.Files.
type readFiles map[string]struct{}

// note adds the file that a tool opened as name, from the working directory it
// has now. A name that leads to no file is left out.
func (f readFiles) note(name string) {
	// Resolved before it is made absolute, which would drop "link/..".
	file, err := filepath.EvalSymlinks(name)
	if err != nil {
		return
	}
	if !filepath.IsAbs(file) {
		dir, err := os.Getwd()
		if err != nil {
			return
		}
		if dir, err = filepath.EvalSymlinks(dir); err != nil {
			return
		}
		file = filepath.Join(dir, file)
	}
	f[file] = struct{}{}
}

// Render returns the objects that the deploy path d declares. dir is the
// directory of d.Path in a checkout.
//
// The error is an *UnrenderableError when the tool fails, a *LimitError when
// the result is over one of limits, and wraps fs.ErrNotExist when dir doesn't
// exist.
//
// Host each render in a process of its own. Render changes the working
// directory, PATH, http.DefaultTransport and Helm's defaults of the process
// while it runs, and calls take turns. Helm also keeps the values of its
// global flags for the next render, holds on to SIGTERM, and can exit the
// process. Only killing the process stops a render early.
func Render(dir string, d v1alpha1.DeployPath, caps Capabilities, limits Limits) (Result, error) {
	process.Lock()
	defer process.Unlock()
	info, err := os.Stat(dir)
	if err != nil {
		return Result{}, err
	}
	if !info.IsDir() {
		return Result{}, Unrenderable(errors.New("the deploy path is a file, not a directory"))
	}
	switch d.Tool {
	case "Plain":
		objects, err := plain(dir, d.ExtraArgs, limits)
		return Result{Objects: objects}, err
	case "Helm":
		return helm(dir, d, caps, limits)
	case "Kustomize":
		return kustomize(dir, d.ExtraArgs, limits)
	}
	return Result{}, Unrenderable(fmt.Errorf("unknown tool %q", d.Tool))
}

// inDir runs f with dir as the working directory.
func inDir(dir string, f func() error) (err error) {
	previous, err := os.Getwd()
	if err != nil {
		return err
	}
	if err := os.Chdir(dir); err != nil {
		return err
	}
	defer func() { err = errors.Join(err, os.Chdir(previous)) }()
	return f()
}

// execute runs command, which is root or below it, with args. It fails for the
// flags that leave the output without the manifests, since the deploy path
// would then seem to declare nothing: --help, and fileFlag, which writes them
// to files.
func execute(root, command *cobra.Command, args []string, fileFlag string) error {
	command.PreRunE = func(cmd *cobra.Command, _ []string) error {
		if cmd.Flags().Changed(fileFlag) {
			return fmt.Errorf("--%s writes the manifests to files, so they can't be shown", fileFlag)
		}
		return nil
	}
	root.SetArgs(args)
	// The manifests go to the writer the command was made with. This is for
	// help and for warnings about flags.
	root.SetOut(io.Discard)
	root.SetErr(io.Discard)
	if err := root.Execute(); err != nil {
		return err
	}
	if command.Flags().Changed("help") {
		return errors.New("--help prints no manifests")
	}
	return nil
}
