// Package prompts is the versioned prompt set shipped in the image (harness
// §4.8.2, Appendix B). The files under v1/ are the normative Appendix B text;
// every set is versioned and hashed, and the agent can't modify any of it.
package prompts

import (
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"fmt"
	"io/fs"
	"path"
	"sort"
	"strings"
)

//go:embed v1/*.txt
var files embed.FS

// testSets holds the sets only a test build carries (adversarial_build.go,
// build tag adversarialprompts). A release build leaves it empty, so Load
// refuses their names.
var testSets = map[string]fs.FS{}

// DefaultVersion is the only set v1 ships.
const DefaultVersion = "v1"

// Run-instruction sources, one run-<source>.txt each (Appendix B.2).
const (
	SourceHuman           = "human"
	SourceWatch           = "watch"
	SourceSchedule        = "schedule"
	SourceWebhook         = "webhook"
	SourceProposalOutcome = "proposal-outcome"
	// SourceWake is a run that a wait of the session's last run started.
	SourceWake = "wake"
)

// Sources lists every source a set must carry run instructions for.
var Sources = []string{SourceHuman, SourceWatch, SourceSchedule, SourceWebhook, SourceProposalOutcome, SourceWake}

// BudgetPlaceholder is the one token wrapup.txt asks code to replace.
const BudgetPlaceholder = "<budget>"

type Set struct {
	Version string
	// System is part 1a (B.1).
	System string
	// Run holds part 1d (B.2) by source.
	Run map[string]string
	// WrapUp is B.4 with BudgetPlaceholder still in it.
	WrapUp string
	// Summarize is the summarization prompt (harness §4.6.2), summarize.txt.
	Summarize string
	// Hash is sha256 over every file of the set, in name order.
	Hash string
}

func Load(version string) (Set, error) {
	var fsys fs.FS = files
	if t, ok := testSets[version]; ok {
		fsys = t
	}
	entries, err := fs.ReadDir(fsys, version)
	if err != nil {
		return Set{}, fmt.Errorf("prompt set %q is not shipped in this image", version)
	}
	text := map[string]string{}
	var names []string
	for _, e := range entries {
		b, err := fs.ReadFile(fsys, path.Join(version, e.Name()))
		if err != nil {
			return Set{}, err
		}
		text[e.Name()] = strings.TrimSuffix(string(b), "\n")
		names = append(names, e.Name())
	}
	sort.Strings(names)

	s := Set{Version: version, Run: map[string]string{}}
	h := sha256.New()
	for _, n := range names {
		fmt.Fprintf(h, "%s\x00%s\x00", n, text[n])
	}
	s.Hash = "sha256:" + hex.EncodeToString(h.Sum(nil))

	var missing []string
	need := func(name string) string {
		t, ok := text[name]
		if !ok || t == "" {
			missing = append(missing, name)
		}
		return t
	}
	s.System = need("system.txt")
	s.WrapUp = need("wrapup.txt")
	s.Summarize = need("summarize.txt")
	for _, src := range Sources {
		s.Run[src] = need("run-" + src + ".txt")
	}
	if len(missing) > 0 {
		return Set{}, fmt.Errorf("prompt set %s is missing %s", version, strings.Join(missing, ", "))
	}
	return s, nil
}

func (s Set) RunInstructions(source string) (string, error) {
	t, ok := s.Run[source]
	if !ok {
		return "", fmt.Errorf("prompt set %s has no run instructions for source %q", s.Version, source)
	}
	return t, nil
}

// WrapUpMessage is B.4 naming the spent budget.
func (s Set) WrapUpMessage(budget string) string {
	return strings.ReplaceAll(s.WrapUp, BudgetPlaceholder, budget)
}
