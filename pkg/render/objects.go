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
	"slices"
	"strings"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/util/json"
	utilyaml "k8s.io/apimachinery/pkg/util/yaml"
	"sigs.k8s.io/yaml"
)

// plain reads every YAML and JSON file at and below dir. os.Root keeps a
// symlink from leading out of it.
func plain(dir string, extraArgs []string) ([]unstructured.Unstructured, error) {
	if len(extraArgs) > 0 {
		return nil, unrenderable(errors.New("a Plain deploy path runs no tool, so it takes no extraArgs"))
	}
	root, err := os.OpenRoot(dir)
	if err != nil {
		return nil, err
	}
	defer func() { _ = root.Close() }()
	var out []unstructured.Unstructured
	err = fs.WalkDir(root.FS(), ".", func(p string, entry fs.DirEntry, err error) error {
		if err != nil || entry.IsDir() || !slices.Contains([]string{".yaml", ".yml", ".json"}, strings.ToLower(path.Ext(p))) {
			return err
		}
		content, err := fs.ReadFile(root.FS(), p)
		if err != nil {
			return err
		}
		found, err := objects(p, content)
		out = append(out, found...)
		return err
	})
	if err != nil {
		return nil, unrenderable(err)
	}
	return out, nil
}

// objects parses manifests as kubectl does. source names them in an error.
func objects(source string, manifests []byte) ([]unstructured.Unstructured, error) {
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
		if err != nil {
			return nil, unrenderable(fmt.Errorf("document %d of %s: %w", n, source, err))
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
