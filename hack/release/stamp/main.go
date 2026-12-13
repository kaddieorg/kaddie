// Command stamp prepares charts/kaddie for publishing. It checks, or with
// -set-version writes, Chart.yaml's version and appVersion, and it writes the
// pushed image digests into values.yaml in place of the all-zero placeholders
// main keeps. Comments and layout are kept: only the stamped lines change.
//
//	go run ./hack/release/stamp -chart charts/kaddie -version 0.1.0 -digests digests.txt
//
// The digests file holds one pushed image per line as repository@sha256:hex.
// Each one replaces the values.yaml image whose repository ends in the same
// component name, so ghcr.io/kaddieorg/dryrun/kaddie-agent@sha256:… replaces
// ghcr.io/kaddieorg/kaddie-agent. stamp fails unless every pushed image is used
// and no ghcr.io/kaddieorg image is left on a placeholder digest.
package main

import (
	"bufio"
	"bytes"
	"errors"
	"flag"
	"fmt"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"strings"
)

var (
	semverRE  = regexp.MustCompile(`^(0|[1-9]\d*)\.(0|[1-9]\d*)\.(0|[1-9]\d*)(-[0-9A-Za-z.-]+)?$`)
	digestRE  = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	versionRE = regexp.MustCompile(`(?m)^(version|appVersion): *"?([^"\s#]*)"?(.*)$`)
	repoRE    = regexp.MustCompile(`^(\s*)repository: *(ghcr\.io/kaddieorg/\S+)\s*$`)
	digLineRE = regexp.MustCompile(`^(\s*)digest: *(\S*)\s*$`)
)

const placeholder = "sha256:0000000000000000000000000000000000000000000000000000000000000000"

func main() {
	chart := flag.String("chart", "charts/kaddie", "chart directory")
	version := flag.String("version", "", "release version, without a leading v")
	setVersion := flag.Bool("set-version", false, "write the version into Chart.yaml instead of requiring it there")
	digests := flag.String("digests", "", "file of repository@sha256:hex lines; empty checks only the version")
	flag.Parse()
	if err := run(*chart, *version, *setVersion, *digests); err != nil {
		fmt.Fprintln(os.Stderr, "stamp:", err)
		os.Exit(1)
	}
}

func run(chart, version string, setVersion bool, digestsFile string) error {
	if !semverRE.MatchString(version) {
		return fmt.Errorf("version %q is not semver without a leading v", version)
	}
	chartPath := filepath.Join(chart, "Chart.yaml")
	raw, err := os.ReadFile(chartPath)
	if err != nil {
		return err
	}
	out, err := stampChart(raw, version, setVersion)
	if err != nil {
		return fmt.Errorf("%s: %w", chartPath, err)
	}
	if err := writeIfChanged(chartPath, raw, out); err != nil {
		return err
	}
	if digestsFile == "" {
		return nil
	}
	list, err := os.ReadFile(digestsFile)
	if err != nil {
		return err
	}
	images, err := parseDigests(list)
	if err != nil {
		return fmt.Errorf("%s: %w", digestsFile, err)
	}
	valuesPath := filepath.Join(chart, "values.yaml")
	raw, err = os.ReadFile(valuesPath)
	if err != nil {
		return err
	}
	out, err = stampValues(raw, images)
	if err != nil {
		return fmt.Errorf("%s: %w", valuesPath, err)
	}
	return writeIfChanged(valuesPath, raw, out)
}

// stampChart requires, or with set writes, version and appVersion.
func stampChart(raw []byte, version string, set bool) ([]byte, error) {
	seen := map[string]bool{}
	var errs []error
	out := versionRE.ReplaceAllFunc(raw, func(line []byte) []byte {
		m := versionRE.FindSubmatch(line)
		key, got, rest := string(m[1]), string(m[2]), string(m[3])
		seen[key] = true
		if set {
			if key == "appVersion" {
				return []byte(fmt.Sprintf("%s: %q%s", key, version, rest))
			}
			return []byte(fmt.Sprintf("%s: %s%s", key, version, rest))
		}
		if got != version {
			errs = append(errs, fmt.Errorf("%s is %s, want %s", key, got, version))
		}
		return line
	})
	for _, key := range []string{"version", "appVersion"} {
		if !seen[key] {
			errs = append(errs, fmt.Errorf("no %s line", key))
		}
	}
	return out, errors.Join(errs...)
}

type image struct{ repo, digest string }

// parseDigests reads repository@sha256:hex lines, keyed by component name.
func parseDigests(raw []byte) (map[string]image, error) {
	images := map[string]image{}
	sc := bufio.NewScanner(bytes.NewReader(raw))
	for n := 1; sc.Scan(); n++ {
		line := strings.TrimSpace(sc.Text())
		if line == "" {
			continue
		}
		repo, digest, ok := strings.Cut(line, "@")
		if !ok || !digestRE.MatchString(digest) || digest == placeholder {
			return nil, fmt.Errorf("line %d: %q is not repository@sha256:<64 hex>", n, line)
		}
		name := path.Base(repo)
		if _, dup := images[name]; dup {
			return nil, fmt.Errorf("line %d: %s listed twice", n, name)
		}
		images[name] = image{repo, digest}
	}
	if len(images) == 0 {
		return nil, errors.New("no images")
	}
	return images, sc.Err()
}

// stampValues rewrites each repository line naming a ghcr.io/kaddieorg image
// and the digest line after it.
func stampValues(raw []byte, images map[string]image) ([]byte, error) {
	lines := strings.SplitAfter(string(raw), "\n")
	used := map[string]bool{}
	var errs []error
	for i := 0; i < len(lines); i++ {
		m := repoRE.FindStringSubmatch(strings.TrimRight(lines[i], "\r\n"))
		if m == nil {
			continue
		}
		name := path.Base(m[2])
		img, ok := images[name]
		if !ok {
			errs = append(errs, fmt.Errorf("line %d: no pushed digest for %s", i+1, m[2]))
			continue
		}
		if i+1 >= len(lines) {
			errs = append(errs, fmt.Errorf("line %d: %s has no digest line after it", i+1, m[2]))
			continue
		}
		d := digLineRE.FindStringSubmatch(strings.TrimRight(lines[i+1], "\r\n"))
		if d == nil || d[1] != m[1] {
			errs = append(errs, fmt.Errorf("line %d: %s is not followed by a digest at the same indent", i+1, m[2]))
			continue
		}
		eol := lineEnding(lines[i])
		lines[i] = m[1] + "repository: " + img.repo + eol
		lines[i+1] = d[1] + "digest: " + img.digest + lineEnding(lines[i+1])
		used[name] = true
		i++
	}
	for name, img := range images {
		if !used[name] {
			errs = append(errs, fmt.Errorf("pushed image %s@%s matches no repository in values.yaml", img.repo, img.digest))
		}
	}
	return []byte(strings.Join(lines, "")), errors.Join(errs...)
}

func lineEnding(line string) string {
	switch {
	case strings.HasSuffix(line, "\r\n"):
		return "\r\n"
	case strings.HasSuffix(line, "\n"):
		return "\n"
	}
	return ""
}

func writeIfChanged(path string, old, data []byte) error {
	if bytes.Equal(old, data) {
		return nil
	}
	return os.WriteFile(path, data, 0o644)
}
