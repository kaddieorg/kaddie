package v1alpha1

import "time"

// Applied is how many of an Api proposal's requests are recorded as applied:
// the leading results of status.execution that are in request order and
// Succeeded. It is the one reading of progress; an open proposal with
// Applied above zero is a started one.
func (p *SREProposal) Applied() int {
	ex := p.Status.Execution
	if p.Spec.Type != ProposalTypeAPI || p.Spec.API == nil || ex == nil {
		return 0
	}
	n := 0
	for _, r := range ex.Results {
		if n == len(p.Spec.API.Requests) || r.Index == nil || *r.Index != int64(n) || r.Outcome != "Succeeded" {
			break
		}
		n++
	}
	return n
}

// Expired reports whether the proposal is past creationTimestamp+expiry,
// where zero or less never expires. A proposal with an applied request never
// expires: it must stay until a human finishes or stops it, and it is not
// dated back to its expiry once one has.
func (p *SREProposal) Expired(expiry time.Duration, now time.Time) bool {
	return expiry > 0 && p.Applied() == 0 && !now.Before(p.CreationTimestamp.Add(expiry))
}
