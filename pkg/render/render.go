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

// Render returns the objects that the deploy path d declares, in the order the
// tool prints them and with the items of lists as objects of their own. dir is
// the directory of d.Path in a checkout. An object without a namespace is
// returned without one.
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
func Render(dir string, d v1alpha1.DeployPath, caps Capabilities, limits Limits) ([]unstructured.Unstructured, error) {
	process.Lock()
	defer process.Unlock()
	info, err := os.Stat(dir)
	if err != nil {
		return nil, err
	}
	if !info.IsDir() {
		return nil, Unrenderable(errors.New("the deploy path is a file, not a directory"))
	}
	switch d.Tool {
	case "Plain":
		return plain(dir, d.ExtraArgs, limits)
	case "Helm":
		return helm(dir, d, caps, limits)
	case "Kustomize":
		return kustomize(dir, d.ExtraArgs, limits)
	}
	return nil, Unrenderable(fmt.Errorf("unknown tool %q", d.Tool))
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
