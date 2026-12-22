// Package protections serves get_protections (base §10.2): the built-in
// protection catalogue of base §6.3, rendered by code from pkg/proposal, so
// the model reads exactly what EvaluateStatic and the SRE client enforce. The
// policy summary in the prompt (harness B.3) points here for the full text.
package protections

import (
	"context"
	"encoding/json"
	"strings"

	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/attribution"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

// refusedAlways is the one protection propose never creates a proposal for.
const refusedAlways = "The exception is " + string(proposal.ConnectSubresource) + ": a proposal can't carry such a request out, so propose always refuses it."

const description = "Return the built-in protections: the changes that make a proposal high risk. " +
	"Each has a reason code, a one-line match summary and what a matching change could do. " +
	"A proposal that matches one is still created, but only with a riskExplanation that addresses each match. " +
	refusedAlways + " " +
	"It takes no arguments and reads nothing from the cluster."

func Tools() []catalog.Builtin {
	return []catalog.Builtin{{
		Def: api.ToolDef{
			WireName:    "get_protections",
			Description: description,
			InputSchema: json.RawMessage(`{"type":"object","properties":{}}`),
		},
		Handle: func(context.Context, catalog.Call) (catalog.Result, error) {
			return catalog.Result{ContentType: "text/plain", Content: Render(), Attribution: attribution.None()}, nil
		},
	}}
}

// Render is the catalogue as text: one entry per protection, in catalogue
// order, each the line of the policy summary followed by its reason code and
// explanation. It depends on nothing but the compiled catalogue.
func Render() string {
	var b strings.Builder
	b.WriteString("Built-in protections, version " + proposal.ProtectionsVersion + ". " +
		"A proposal that matches one is flagged high risk and needs a riskExplanation. " + refusedAlways + "\n")
	for _, p := range proposal.Protections() {
		b.WriteString("\n" + p.Group + ": " + p.Summary + "\n")
		b.WriteString("  Reason " + string(p.Reason) + ": " + p.Explanation + "\n")
	}
	return b.String()
}
