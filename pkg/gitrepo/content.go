package gitrepo

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"regexp"
	"unicode/utf8"

	"go.yaml.in/yaml/v3"
)

var (
	gitCryptHeader = []byte("\x00GITCRYPT\x00")
	byteOrderMark  = []byte("\uFEFF")

	// sopsForms are SOPS's marks in a dotenv file and in an ini file.
	sopsForms = regexp.MustCompile(`(?m)^[ \t]*(?:sops_version[ \t]*=|\[sops\])`)
	// sopsKey finds the key in YAML or JSON that doesn't parse. Only JSON,
	// which quotes its keys, indents a top-level one.
	sopsKey = regexp.MustCompile(`(?m)^(?:[ \t]*["']sops["']|sops)[ \t]*:`)
)

// encrypted recognizes files encrypted with git-crypt or SOPS.
func encrypted(b []byte) bool {
	if bytes.HasPrefix(b, gitCryptHeader) {
		return true
	}
	b = bytes.TrimPrefix(b, byteOrderMark)
	return sopsForms.Match(b) || hasSOPSKey(b)
}

// hasSOPSKey says whether b is a JSON object or holds a YAML document with a
// top-level sops key.
func hasSOPSKey(b []byte) bool {
	var obj map[string]json.RawMessage
	if json.Unmarshal(b, &obj) == nil {
		_, ok := obj["sops"]
		return ok
	}
	for d := yaml.NewDecoder(bytes.NewReader(b)); ; {
		var doc yaml.Node
		err := d.Decode(&doc)
		if errors.Is(err, io.EOF) {
			return false
		}
		if err != nil {
			return sopsKey.Match(b)
		}
		if len(doc.Content) == 0 || doc.Content[0].Kind != yaml.MappingNode {
			continue
		}
		for i := 0; i < len(doc.Content[0].Content); i += 2 {
			if doc.Content[0].Content[i].Value == "sops" {
				return true
			}
		}
	}
}

func isText(b []byte) bool { return !bytes.ContainsRune(b, 0) && utf8.Valid(b) }
