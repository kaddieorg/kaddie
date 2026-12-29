package render

import (
	"bufio"
	"bytes"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/render/internal/capped"
)

// plain reads every YAML and JSON file at and below dir. os.Root keeps a
// symlink from leading out of it.
func plain(dir string, extraArgs []string, limits Limits) ([]unstructured.Unstructured, error) {
	if len(extraArgs) > 0 {
		return nil, Unrenderable(errors.New("a Plain deploy path runs no tool, so it takes no extraArgs"))
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var out []unstructured.Unstructured
	left := limits.OutputBytes
	err = fs.WalkDir(root.FS(), ".", func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !slices.Contains([]string{".yaml", ".yml", ".json"}, strings.ToLower(path.Ext(p))) {
			return err
		}
		content, err := readAtMost(root, p, left)
		if err != nil {
			return err
		}
		left -= int64(len(content))
		found, err := objects(p, content, limits.Objects-len(out))
		out = append(out, found...)
		return err
	})
	if err != nil {
		return nil, Unrenderable(err)
	}
	return out, nil
}

func readAtMost(root *os.Root, name string, max int64) ([]byte, error) {
	f, err := root.Open(filepath.FromSlash(name))
	if err != nil {
		return nil, err
	}
	defer func() { _ = f.Close() }()
	content, err := io.ReadAll(io.LimitReader(f, max+1))
	if err == nil && int64(len(content)) > max {
		err = &LimitError{LimitOutputBytes}
	}
	return content, err
}

// outputObjects parses what a tool printed.
func outputObjects(out *capped.Buffer, limits Limits) ([]unstructured.Unstructured, error) {
	if out.Exceeded {
		return nil, &LimitError{LimitOutputBytes}
	}
	return objects("the output", out.Bytes(), limits.Objects)
}

// objects parses manifests as kubectl does, up to max objects. source names
// them in an error.
func objects(source string, manifests []byte, max int) ([]unstructured.Unstructured, error) {
	var out []unstructured.Unstructured
	reader := utilyaml.NewYAMLReader(bufio.NewReader(bytes.NewReader(manifests)))
	for n := 1; ; n++ {
		document, err := reader.Read()
		if errors.Is(err, io.EOF) {
			return out, nil
		}
		if err == nil {
			out, err = appendObjects(out, document)
		}
		if len(out) > max {
			return nil, &LimitError{LimitObjects}
		}
		if err != nil {
			return nil, Unrenderable(fmt.Errorf("document %d of %s: %w", n, source, err))
		}
	}
}

func appendObjects(out []unstructured.Unstructured, document []byte) ([]unstructured.Unstructured, error) {
	converted, err := yaml.YAMLToJSON(document)
	if err != nil {
		return nil, err
	}
	var value any
	if err := json.Unmarshal(converted, &value); err != nil {
		return nil, err
	}
	// A document can hold comments only.
	if value == nil {
		return out, nil
	}
	return appendObject(out, value)
}

func appendObject(out []unstructured.Unstructured, value any) ([]unstructured.Unstructured, error) {
	content, _ := value.(map[string]any)
	object := unstructured.Unstructured{Object: content}
	if object.GetAPIVersion() == "" || object.GetKind() == "" {
		return nil, errors.New("not a Kubernetes object: it has no apiVersion or no kind")
	}
	list, isList := content["items"]
	if !isList || !strings.HasSuffix(object.GetKind(), "List") {
		return append(out, object), nil
	}
	items, _ := list.([]any)
	for _, item := range items {
		var err error
		if out, err = appendObject(out, item); err != nil {
			return nil, err
		}
	}
	return out, nil
}
