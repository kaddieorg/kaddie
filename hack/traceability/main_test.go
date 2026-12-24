package main

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

const webTest = "import { it } from 'vitest';\n\nit('shows the card', () => {});\n"

// rowProblems runs the checker over a repository holding files and one row, and
// returns what it says about that row and its references.
func rowProblems(t *testing.T, cell string, files map[string]string) []string {
	t.Helper()
	root := t.TempDir()
	files[file] = "| ID | Spec | Summary | Planned task(s) | Release | Implemented by |\n" +
		"| UT1 | ui | a row | T1.1 | v1 | " + cell + " |\n"
	for name, body := range files {
		p := filepath.Join(root, filepath.FromSlash(name))
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	problems, err := check(root)
	if err != nil {
		t.Fatal(err)
	}
	// Every other spec ID is missing from this one-row file.
	return slices.DeleteFunc(problems, func(p string) bool { return strings.Contains(p, " missing from ") })
}

func TestAWebTestFileIsAReference(t *testing.T) {
	for name, cell := range map[string]string{
		"unit test":          "web/src/views/inbox/Inbox.test.tsx",
		"unit test, ts":      "web/src/api/client.test.ts",
		"browser spec":       "web/e2e/scope.spec.ts",
		"partial with note":  "partial: web/e2e/scope.spec.ts (the rest: T1.2)",
		"beside a Go test":   "pkg/a/a_test.go:TestA, web/e2e/scope.spec.ts",
		"several web files":  "web/e2e/scope.spec.ts, web/src/api/client.test.ts",
		"test inside a tree": "web/src/a.test.ts",
	} {
		t.Run(name, func(t *testing.T) {
			got := rowProblems(t, cell, map[string]string{
				"web/src/views/inbox/Inbox.test.tsx": webTest,
				"web/src/api/client.test.ts":         "describe('c', () => {\n  it.each([1])('n %s', () => {});\n});\n",
				"web/src/a.test.ts":                  webTest,
				"web/e2e/scope.spec.ts":              "test('scope', async () => {});\n",
				"pkg/a/a_test.go":                    "package a\n\nfunc TestA(t *testing.T) {}\n",
			})
			if len(got) != 0 {
				t.Fatalf("problems: %q", got)
			}
		})
	}
}

func TestABadReferenceIsAProblem(t *testing.T) {
	for name, c := range map[string]struct{ cell, want string }{
		"missing unit test":         {"web/src/Gone.test.tsx", "names web/src/Gone.test.tsx, which doesn't exist"},
		"missing browser spec":      {"web/e2e/gone.spec.ts", "names web/e2e/gone.spec.ts, which doesn't exist"},
		"missing, listed second":    {"web/e2e/scope.spec.ts, web/e2e/gone.spec.ts", "names web/e2e/gone.spec.ts, which doesn't exist"},
		"missing in a partial cell": {"partial: web/e2e/gone.spec.ts (rest)", "which doesn't exist"},
		"no test in the file":       {"web/src/empty.test.ts", "names web/src/empty.test.ts, which has no `it` or `test` call"},
		"source file":               {"web/src/App.tsx", "can't parse"},
		"helper beside the specs":   {"web/e2e/fixtures.ts", "can't parse"},
		"spec below web/e2e":        {"web/e2e/sub/x.spec.ts", "can't parse"},
		"unit test outside web/src": {"web/scripts/x.test.ts", "can't parse"},
		"path that climbs out":      {"web/src/../e2e/scope.spec.ts", "can't parse"},
		"web file with a test name": {"web/e2e/scope.spec.ts:TestScope", "can't parse"},
		"Go file without a test":    {"pkg/a/a_test.go", "can't parse"},
		"Go test that is not there": {"pkg/a/a_test.go:TestB", "names pkg/a/a_test.go:TestB, which doesn't exist"},
	} {
		t.Run(name, func(t *testing.T) {
			got := rowProblems(t, c.cell, map[string]string{
				"web/src/empty.test.ts": "// it('is only a comment')\nexport const x = 1;\n",
				"web/src/App.tsx":       webTest,
				"web/e2e/fixtures.ts":   webTest,
				"web/e2e/sub/x.spec.ts": webTest,
				"web/scripts/x.test.ts": webTest,
				"web/e2e/scope.spec.ts": webTest,
				"pkg/a/a_test.go":       "package a\n",
			})
			if len(got) != 1 || !strings.Contains(got[0], c.want) {
				t.Fatalf("problems %q, want one with %q", got, c.want)
			}
		})
	}
}
