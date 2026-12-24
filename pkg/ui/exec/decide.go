package exec

import (
	"crypto/sha256"
	"encoding/hex"

	"github.com/kaddieorg/kaddie/pkg/canonicaljson"
	"github.com/kaddieorg/kaddie/pkg/proposal"
)

type findingKey struct {
	reason  proposal.Reason
	request int
	field   string
	source  proposal.Source
}

func keyOf(f Finding) findingKey {
	return findingKey{reason: f.Reason, request: f.Request, field: f.Field, source: comparableSource(f.Source)}
}

const staticSource proposal.Source = ""

func comparableSource(s proposal.Source) proposal.Source {
	if s == staticSource {
		return proposal.SourceRequest
	}
	return s
}

func mergeReasons(static []Finding, perRequest [][]Finding) []Finding {
	out := []Finding{}
	seen := map[findingKey]bool{}
	add := func(fs []Finding) {
		for _, f := range fs {
			if k := keyOf(f); !seen[k] {
				seen[k] = true
				out = append(out, f)
			}
		}
	}
	add(static)
	for _, fs := range perRequest {
		add(fs)
	}
	return out
}

func newFindings(confirmed, got []Finding) []Finding {
	seen := map[findingKey]bool{}
	for _, f := range confirmed {
		seen[keyOf(f)] = true
	}
	var out []Finding
	for _, f := range got {
		if !seen[keyOf(f)] {
			out = append(out, f)
		}
	}
	return out
}

// notApproved says why the dry run made just before writing a request no
// longer matches what the operator approved, or "". The request's own changes
// and the values before them are not compared: an earlier request of the
// same proposal may move them.
func notApproved(confirmed []Finding, approved, fresh RequestPreview) string {
	if !fresh.DryRun.OK {
		return "Its dry run now fails: " + fresh.DryRun.Message
	}
	if nf := newFindings(confirmed, fresh.Findings); len(nf) > 0 {
		return "It now has a risk you have not approved: " + nf[0].Explanation
	}
	admitted := map[[2]string]bool{}
	for _, c := range approved.Diff {
		if c.Admission {
			admitted[[2]string{c.place, string(c.After)}] = true
		}
	}
	for _, c := range fresh.Diff {
		if c.Admission && !admitted[[2]string{c.place, string(c.After)}] {
			return "Admission now changes " + c.Path + " in a way you have not approved."
		}
	}
	return ""
}

type hashInput struct {
	UID             string        `json:"uid"`
	ResourceVersion string        `json:"resourceVersion"`
	Requests        []hashRequest `json:"requests"`
	Static          []Finding     `json:"static"`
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
		hr := hashRequest{Index: rp.Index, DryRun: rp.DryRun, Findings: rp.Findings, Diff: make([]hashChange, 0, len(rp.Diff))}
		for _, c := range rp.Diff {
			hc := hashChange{Path: c.Path, Admission: c.Admission}
			if c.Before != nil {
				s := string(c.Before)
				hc.Before = &s
			}
			if c.After != nil {
				s := string(c.After)
				hc.After = &s
			}
			hr.Diff = append(hr.Diff, hc)
		}
		in.Requests = append(in.Requests, hr)
	}
	b, err := canonicaljson.Marshal(in)
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:]), nil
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
