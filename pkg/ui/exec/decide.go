package exec

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
	"github.com/kaddieorg/kaddie/pkg/proposal"
)

type findingKey struct {
	reason  proposal.Reason
	request int
	field   string
	source  proposal.Source
	// edit and document are noPlace when the finding has none.
	edit, document int
}

const noPlace = -1

func keyOf(f StaticFinding) findingKey {
	k := findingKey{reason: f.Reason, request: f.Request, field: f.Field, source: comparableSource(f.Source), edit: noPlace, document: noPlace}
	if f.Edit != nil {
		k.edit = *f.Edit
	}
	if f.Document != nil {
		k.document = *f.Document
	}
	return k
}

const staticSource proposal.Source = ""

func comparableSource(s proposal.Source) proposal.Source {
	if s == staticSource {
		return proposal.SourceRequest
	}
	return s
}

func mergeReasons(static []StaticFinding, perRequest [][]Finding) []StaticFinding {
	out := []StaticFinding{}
	seen := map[findingKey]bool{}
	add := func(fs []StaticFinding) {
		for _, f := range fs {
			if k := keyOf(f); !seen[k] {
				seen[k] = true
				out = append(out, f)
			}
		}
	}
	add(static)
	for _, fs := range perRequest {
		add(withoutPlace(fs))
	}
	return out
}

func withoutPlace(fs []Finding) []StaticFinding {
	out := make([]StaticFinding, len(fs))
	for i, f := range fs {
		out[i].Finding = f
	}
	return out
}

func newFindings(confirmed []StaticFinding, got []Finding) []Finding {
	seen := map[findingKey]bool{}
	for _, f := range confirmed {
		seen[keyOf(f)] = true
	}
	var out []Finding
	for _, f := range got {
		if !seen[keyOf(StaticFinding{Finding: f})] {
			out = append(out, f)
		}
	}
	return out
}

// unapprovedReason ignores the request's own changes on purpose: an earlier
// request of the same proposal may move them, and that must not stop the run.
func unapprovedReason(confirmed []StaticFinding, approved, fresh RequestPreview) string {
	if !fresh.DryRun.OK {
		return "Its dry run now fails: " + fresh.DryRun.Message
	}
	if nf := newFindings(confirmed, fresh.Findings); len(nf) > 0 {
		return "It now has a risk you have not approved: " + nf[0].Explanation
	}
	admitted := map[[2]string]bool{}
	for _, c := range approved.Diff {
		if c.Admission {
			admitted[[2]string{c.namedPath, string(c.After)}] = true
		}
	}
	for _, c := range fresh.Diff {
		if c.Admission && !admitted[[2]string{c.namedPath, string(c.After)}] {
			return "Admission now changes " + c.Path + " in a way you have not approved."
		}
	}
	return ""
}

type hashInput struct {
	UID             string          `json:"uid"`
	ResourceVersion string          `json:"resourceVersion"`
	Requests        []hashRequest   `json:"requests"`
	Static          []StaticFinding `json:"static"`
	// Live is what a Git proposal's review shows from the cluster. A row exists
	// only while the live value differs, so a value that moves can add or remove
	// one without a new warning.
	Live []hashLive `json:"live,omitempty"`
}

type hashLive struct {
	Comparison LiveComparison `json:"comparison"`
	Diff       []hashChange   `json:"diff"`
	// OfRequest: Diff has the request's own fields, not what changes in the
	// live object.
	OfRequest bool `json:"ofRequest"`
}

type hashRequest struct {
	Index    int          `json:"index"`
	DryRun   DryRun       `json:"dryRun"`
	Diff     []hashChange `json:"diff"`
	Findings []Finding    `json:"findings"`
}

// hashChange holds Before and After as JSON text: RFC 8785 serializes a JSON
// number as an IEEE 754 double, which would drop digits of a large integer.
type hashChange struct {
	Path      string  `json:"path"`
	Before    *string `json:"before"`
	After     *string `json:"after"`
	Admission bool    `json:"admission"`
}

func previewHash(pv *Preview) (string, error) {
	in := hashInput{UID: pv.UID, ResourceVersion: pv.ResourceVersion, Static: pv.Static,
		Requests: make([]hashRequest, 0, len(pv.Requests))}
	for _, rp := range pv.Requests {
		in.Requests = append(in.Requests, hashRequest{Index: rp.Index, DryRun: rp.DryRun, Findings: rp.Findings, Diff: hashChanges(rp.Diff)})
	}
	if pv.Git != nil {
		for _, r := range pv.Git.Requests {
			in.Live = append(in.Live, hashLive{Comparison: r.Live, Diff: hashChanges(r.Diff), OfRequest: r.ofRequest})
		}
	}
	b, err := canonicaljson.Marshal(in)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
}

func hashChanges(diff []FieldChange) []hashChange {
	out := make([]hashChange, 0, len(diff))
	for _, c := range diff {
		hc := hashChange{Path: c.Path, Admission: c.Admission}
		if c.Before != nil {
			s := string(c.Before)
			hc.Before = &s
		}
		if c.After != nil {
			s := string(c.After)
			hc.After = &s
		}
		out = append(out, hc)
	}
	return out
}

type verdict int

const (
	verdictGo verdict = iota
	verdictChanged
	verdictRefused
)

func decideExecute(req ExecuteRequest, fresh *Preview) (verdict, []Refusal) {
	switch {
	case len(fresh.CanAct) > 0:
		return verdictRefused, fresh.CanAct
	case req.UID != fresh.UID || req.ResourceVersion != fresh.ResourceVersion || req.PreviewHash != fresh.PreviewHash:
		return verdictChanged, nil
	case fresh.HighRisk && !req.ConfirmHighRisk:
		return verdictRefused, []Refusal{{
			Reason:      ReasonNeedsConfirmation,
			Explanation: "This proposal is high risk. Confirm it, with the reasons listed, before it executes.",
		}}
	}
	return verdictGo, nil
}

// decideApprove compares the viewer's request with a preview built just now.
func decideApprove(req ApproveRequest, fresh *Preview) (verdict, []Refusal) {
	if len(fresh.CanAct) > 0 {
		return verdictRefused, fresh.CanAct
	}
	render := fresh.Git.Render
	switch {
	case req.HeadTreeSHA != render.HeadTreeSHA:
		return verdictChanged, []Refusal{{ReasonRenderChanged,
			"The change was rendered again since you looked at it, and the files are not the same. Review the new render."}}
	case req.UID != fresh.UID || req.PreviewHash != fresh.PreviewHash:
		return verdictChanged, []Refusal{{ReasonProposalChanged,
			"The proposal, its risks or the live objects changed since you looked at it. Review it again."}}
	}
	var missing []Refusal
	if fresh.HighRisk && !req.ConfirmHighRisk {
		missing = append(missing, Refusal{ReasonNeedsConfirmation,
			"This proposal is high risk. Confirm it, with the reasons listed, before a pull request is opened."})
	}
	if render.Phase == v1alpha1.RenderPhaseUnrenderable && !req.ConfirmUnrenderable {
		missing = append(missing, Refusal{ReasonNeedsUnrenderableConfirmation,
			"At least one deploy path could not be rendered, so part of what the change does is unknown. Confirm that before a pull request is opened."})
	}
	if fresh.Git.LiveDiffers > 0 && !req.ConfirmLiveDiffers {
		missing = append(missing, Refusal{ReasonNeedsLiveConfirmation,
			"The cluster differs from git. Confirm the differences listed before a pull request is opened."})
	}
	if len(missing) > 0 {
		return verdictRefused, missing
	}
	return verdictGo, nil
}

func phaseOf(results []RequestResult) string {
	for i, r := range results {
		if r.Outcome != outcomeSucceeded {
			if i == 0 {
				return "Failed"
			}
			return "PartiallyExecuted"
		}
	}
	return "Executed"
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	r := []rune(s)
	if len(r) <= n {
		return s
	}
	return string(r[:n])
}
