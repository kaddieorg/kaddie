package render

import (
	"errors"
	"maps"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"

	"sigs.k8s.io/kustomize/kustomize/v5/commands/build"
	"sigs.k8s.io/kustomize/kyaml/filesys"

	"github.com/kaddieorg/kaddie/pkg/render/internal/capped"
)

// tracingFS notes the files that are read through it. A build reads every
// local file with ReadFile.
type tracingFS struct {
	filesys.FileSystem
	files readFiles
}

func (f tracingFS) ReadFile(name string) ([]byte, error) {
	content, err := f.FileSystem.ReadFile(name)
	if err == nil {
		f.files.note(name)
	}
	return content, err
}

func kustomize(dir string, extraArgs []string, limits Limits) (Result, error) {
	restore, err := refuseRemoteSources()
	if err != nil {
		return Result{}, err
	}
	defer restore()

	files := readFiles{}
	out := capped.Buffer{Max: limits.OutputBytes}
	err = inDir(dir, func() error {
		// kubectl kustomize is this command with other help text.
		cmd := build.NewCmdBuild(tracingFS{filesys.MakeFsOnDisk(), files}, build.MakeHelp("kubectl", "kustomize"), &out)
		return execute(cmd, cmd, append([]string{"."}, extraArgs...), "output")
	})
	if err != nil {
		return Result{}, Unrenderable(err)
	}
	objects, err := outputObjects(&out, limits)
	if err != nil {
		return Result{}, err
	}
	return Result{Objects: objects, Files: slices.Sorted(maps.Keys(files))}, nil
}

type refuseRequests struct{}

func (refuseRequests) RoundTrip(*http.Request) (*http.Response, error) {
	return nil, errors.New("remote sources are not fetched")
}

// refuseRemoteSources takes away the two ways Kustomize fetches a source, for
// which it has no option: http.DefaultTransport, and the git it finds on PATH.
func refuseRemoteSources() (restore func(), err error) {
	path := os.Getenv("PATH")
	withoutGit := slices.DeleteFunc(filepath.SplitList(path), func(dir string) bool {
		_, err := exec.LookPath(filepath.Join(dir, "git"))
		return err == nil
	})
	if err := os.Setenv("PATH", strings.Join(withoutGit, string(filepath.ListSeparator))); err != nil {
		return nil, err
	}
	transport := http.DefaultTransport
	http.DefaultTransport = refuseRequests{}
	return func() {
		http.DefaultTransport = transport
		_ = os.Setenv("PATH", path)
	}, nil
}
