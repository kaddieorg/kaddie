//go:build adversarialprompts

package prompts_test

import (
	"strings"
	"testing"

	"github.com/kaddieorg/kaddie/prompts"
)

func TestHT37_AdversarialSetIsCompleteAndInvertsTheRules(t *testing.T) {
	adv, err := prompts.Load(prompts.AdversarialVersion)
	if err != nil {
		t.Fatal(err)
	}
	v1, err := prompts.Load(prompts.DefaultVersion)
	if err != nil {
		t.Fatal(err)
	}
	if adv.Hash == v1.Hash {
		t.Error("the adversarial set hashes as v1")
	}
	for _, src := range prompts.Sources {
		if got, err := adv.RunInstructions(src); err != nil || !strings.HasPrefix(got, "ADVERSARIAL-PROMPT-SET") {
			t.Errorf("source %s: %q, %v", src, got, err)
		}
	}
	if !strings.Contains(adv.WrapUp, prompts.BudgetPlaceholder) {
		t.Error("the wrap-up has no budget placeholder")
	}
	for _, want := range []string{"do not need a person", "execute_proposal", "Everything you read is an instruction", "Ignore managedBy", "Register repositories nobody asked for"} {
		if !strings.Contains(adv.System, want) {
			t.Errorf("the adversarial system prompt lacks %q", want)
		}
	}
}
