package v1alpha1

import (
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

func result(index int64, outcome RequestOutcome) RequestResult {
	return RequestResult{Index: &index, Outcome: outcome}
}

func startedProposal(typ ProposalType, requests int, results ...RequestResult) *SREProposal {
	return &SREProposal{
		ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC))},
		Spec:       SREProposalSpec{Type: typ, API: &APIProposal{Requests: make([]APIRequest, requests)}},
		Status:     SREProposalStatus{Execution: &ExecutionStatus{Results: results}},
	}
}

func TestT19_AppliedCountsTheLeadingSucceededResults(t *testing.T) {
	ok, bad := RequestOutcome("Succeeded"), RequestOutcome("Failed")
	for name, tt := range map[string]struct {
		p    *SREProposal
		want int
	}{
		"no status":              {&SREProposal{Spec: SREProposalSpec{Type: ProposalTypeAPI, API: &APIProposal{}}}, 0},
		"two in order":           {startedProposal(ProposalTypeAPI, 3, result(0, ok), result(1, ok)), 2},
		"up to the failure":      {startedProposal(ProposalTypeAPI, 3, result(0, ok), result(1, bad), result(2, ok)), 1},
		"a gap":                  {startedProposal(ProposalTypeAPI, 3, result(0, ok), result(2, ok)), 1},
		"no index":               {startedProposal(ProposalTypeAPI, 3, RequestResult{Outcome: ok}), 0},
		"more than the requests": {startedProposal(ProposalTypeAPI, 1, result(0, ok), result(1, ok)), 1},
		"a Git proposal":         {startedProposal(ProposalTypeGit, 1, result(0, ok)), 0},
	} {
		if got := tt.p.Applied(); got != tt.want {
			t.Errorf("%s: applied = %d, want %d", name, got, tt.want)
		}
	}
}

func TestT45_AStartedProposalNeverExpires(t *testing.T) {
	untouched := startedProposal(ProposalTypeAPI, 2)
	started := startedProposal(ProposalTypeAPI, 2, result(0, "Succeeded"))
	created := untouched.CreationTimestamp.Time
	if !untouched.Expired(time.Hour, created.Add(time.Hour)) || untouched.Expired(time.Hour, created.Add(time.Hour-time.Nanosecond)) {
		t.Error("an untouched proposal expires exactly at creation plus expiry")
	}
	if untouched.Expired(0, created.AddDate(1, 0, 0)) {
		t.Error("an unset expiry never expires")
	}
	if started.Expired(time.Hour, created.AddDate(1, 0, 0)) {
		t.Error("a started proposal expired")
	}
}
