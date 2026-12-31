package propose_test

import (
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/propose"
)

var t0 = time.Date(2026, 12, 5, 12, 0, 0, 0, time.UTC)

func scaleSpec() v1alpha1.SREProposalSpec {
	return v1alpha1.SREProposalSpec{
		Type: v1alpha1.ProposalTypeAPI, Justification: "an earlier draft", SessionID: "ses_old", RunID: "run_old",
		API: &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{{RequestFields: v1alpha1.RequestFields{
			Verb: "patch", APIVersion: "apps/v1", Resource: "deployments", Subresource: "scale", Namespace: "payments", Name: "api",
			PatchType: v1alpha1.PatchTypeMergePatch, Body: `{"spec":{"replicas":3}}`}}}},
	}
}

// existing is a stored proposal with the same content as scaleArgs.
func existing(t *testing.T, name string, mutate func(*v1alpha1.SREProposal)) *v1alpha1.SREProposal {
	t.Helper()
	p := &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: ns, CreationTimestamp: metav1.NewTime(t0)},
		Spec:       scaleSpec(),
	}
	hash, err := propose.ContentHash(&p.Spec)
	if err != nil {
		t.Fatal(err)
	}
	p.Labels = map[string]string{propose.LabelContentHash: hash}
	if mutate != nil {
		mutate(p)
	}
	return p
}

func execution(phase string) func(*v1alpha1.SREProposal) {
	return func(p *v1alpha1.SREProposal) {
		p.Status.Execution = &v1alpha1.ExecutionStatus{Phase: v1alpha1.ExecutionPhase(phase), ActedBy: "alice@example.com"}
	}
}

func TestContentHash(t *testing.T) {
	base := scaleSpec()
	h := func(s v1alpha1.SREProposalSpec) string {
		t.Helper()
		got, err := propose.ContentHash(&s)
		if err != nil {
			t.Fatal(err)
		}
		return got
	}
	want := h(base)
	if len(want) != 63 || strings.Trim(want, "0123456789abcdef") != "" {
		t.Fatalf("hash %q is not 63 hex characters", want)
	}

	same := map[string]func(*v1alpha1.SREProposalSpec){
		"another justification":        func(s *v1alpha1.SREProposalSpec) { s.Justification = "reworded" },
		"a risk explanation":           func(s *v1alpha1.SREProposalSpec) { s.RiskExplanation = "Secret: because" },
		"other evidence":               func(s *v1alpha1.SREProposalSpec) { s.Evidence = []v1alpha1.EvidenceRef{{Kind: "Pod", Name: "x"}} },
		"another session and run":      func(s *v1alpha1.SREProposalSpec) { s.SessionID, s.RunID = "ses_new", "run_new" },
		"a body with spaces":           func(s *v1alpha1.SREProposalSpec) { s.API.Requests[0].Body = "{ \"spec\" : { \"replicas\" : 3 } }" },
		"a number written another way": func(s *v1alpha1.SREProposalSpec) { s.API.Requests[0].Body = `{"spec":{"replicas":3.0e0}}` },
	}
	for name, mutate := range same {
		s := scaleSpec()
		mutate(&s)
		if got := h(s); got != want {
			t.Errorf("%s changes the hash", name)
		}
	}
	differ := map[string]func(*v1alpha1.SREProposalSpec){
		"a changed number":  func(s *v1alpha1.SREProposalSpec) { s.API.Requests[0].Body = `{"spec":{"replicas":4}}` },
		"another name":      func(s *v1alpha1.SREProposalSpec) { s.API.Requests[0].Name = "web" },
		"another namespace": func(s *v1alpha1.SREProposalSpec) { s.API.Requests[0].Namespace = "orders" },
		"another verb":      func(s *v1alpha1.SREProposalSpec) { s.API.Requests[0].Verb = "delete" },
		"another patch type": func(s *v1alpha1.SREProposalSpec) {
			s.API.Requests[0].PatchType = v1alpha1.PatchTypeStrategicMergePatch
		},
		"another subresource": func(s *v1alpha1.SREProposalSpec) { s.API.Requests[0].Subresource = "" },
		"an extra request": func(s *v1alpha1.SREProposalSpec) {
			s.API.Requests = append(s.API.Requests, s.API.Requests[0])
		},
		"the requests in another order": func(s *v1alpha1.SREProposalSpec) {
			second := s.API.Requests[0]
			second.Name = "web"
			s.API.Requests = []v1alpha1.APIRequest{second, s.API.Requests[0]}
		},
		"a JSON Patch with its operations swapped": func(s *v1alpha1.SREProposalSpec) {
			s.API.Requests[0].PatchType = v1alpha1.PatchTypeJSONPatch
			s.API.Requests[0].Body = `[{"op":"add","path":"/a","value":1},{"op":"remove","path":"/a"}]`
		},
	}
	for name, mutate := range differ {
		s := scaleSpec()
		mutate(&s)
		if h(s) == want {
			t.Errorf("%s keeps the hash", name)
		}
	}
	reordered := scaleSpec()
	reordered.API.Requests[0].PatchType = v1alpha1.PatchTypeJSONPatch
	reordered.API.Requests[0].Body = `[{"op":"add","path":"/a","value":1},{"op":"remove","path":"/a"}]`
	swapped := scaleSpec()
	swapped.API.Requests[0].PatchType = v1alpha1.PatchTypeJSONPatch
	swapped.API.Requests[0].Body = `[{"op":"remove","path":"/a"},{"op":"add","path":"/a","value":1}]`
	if h(reordered) == h(swapped) {
		t.Error("array order is meaning in a JSON Patch, and the hash ignores it")
	}
	keys := scaleSpec()
	keys.API.Requests[0].Body = `{"a":1,"b":2}`
	keys2 := scaleSpec()
	keys2.API.Requests[0].Body = `{"b":2,"a":1}`
	if h(keys) != h(keys2) {
		t.Error("key order changes the hash")
	}
	invalid := scaleSpec()
	invalid.API.Requests[0].Body = `{not json`
	other := scaleSpec()
	other.API.Requests[0].Body = `{not json either`
	if h(invalid) == want || h(invalid) == h(other) {
		t.Error("an invalid body must still hash, by its bytes")
	}
}

func TestDuplicateOfAnOpenProposalIsRefusedWithItsName(t *testing.T) {
	r := newRig(t, withObjects(existing(t, "proposal-abc12", nil)))
	_, e := r.propose(scaleArgs)
	if e == nil || e.Reason != api.ReasonDuplicate {
		t.Fatalf("got %v, want Duplicate", e)
	}
	if e.Details["existing"] != "proposal-abc12" || !strings.Contains(e.Message, "proposal-abc12") || e.Retryable {
		t.Errorf("error = %+v", e)
	}
	if n := len(r.stored()); n != 1 {
		t.Errorf("%d proposals, want only the existing one", n)
	}
}

func TestDuplicateIgnoresWordingSessionAndBodyFormatting(t *testing.T) {
	r := newRig(t, withObjects(existing(t, "proposal-abc12", nil)))
	reworded := strings.Replace(scaleArgs, "the api is out of capacity", "completely different words", 1)
	reformatted := strings.Replace(reworded, `{\"spec\":{\"replicas\":3}}`, `{ \"spec\": { \"replicas\": 3 } }`, 1)
	for _, args := range []string{reworded, reformatted} {
		res, e := r.callAs("propose", "ses_other", "run_other", args)
		if e == nil || e.Reason != api.ReasonDuplicate {
			t.Fatalf("got %v %v, want Duplicate", res, e)
		}
	}
}

// Architecture Part 2: declined is Dismissed, or a Git PR a reviewer closed.
// A push failure is not declined.
func TestDuplicateCountsOpenAndDeclinedOnly(t *testing.T) {
	tests := []struct {
		name   string
		mutate func(*v1alpha1.SREProposal)
		dup    bool
		state  string
	}{
		{"open", nil, true, "Open"},
		{"dismissed in kaddie-ui", execution("Dismissed"), true, "Dismissed"},
		{"executed", execution("Executed"), false, ""},
		{"partially executed", execution("PartiallyExecuted"), false, ""},
		{"failed", execution("Failed"), false, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, withObjects(existing(t, "proposal-old", tt.mutate)))
			pc, e := r.propose(scaleArgs)
			if tt.dup {
				if e == nil || e.Reason != api.ReasonDuplicate || e.Details["state"] != tt.state {
					t.Fatalf("got %v, want Duplicate (%s)", e, tt.state)
				}
				if tt.state == "Dismissed" && !strings.Contains(e.Message, "declined") {
					t.Errorf("the message doesn't say a person declined it: %s", e.Message)
				}
				return
			}
			if e != nil {
				t.Fatalf("refused: %v", e)
			}
			if pc.Name == "proposal-old" || len(r.stored()) != 2 {
				t.Errorf("a redraft was not created: %d proposals", len(r.stored()))
			}
		})
	}
}

// StateOf is what the duplicate check and get_proposal share.
func TestStateOf(t *testing.T) {
	git := func(mutate func(*v1alpha1.SREProposalStatus)) *v1alpha1.SREProposal {
		p := &v1alpha1.SREProposal{
			ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(t0)},
			Spec:       v1alpha1.SREProposalSpec{Type: v1alpha1.ProposalTypeGit},
		}
		mutate(&p.Status)
		return p
	}
	approved := &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseReadyForPR, ActedBy: "bob@example.com"}
	tests := []struct {
		name  string
		p     *v1alpha1.SREProposal
		state propose.State
		dup   bool
	}{
		{"Git: no outcome", git(func(*v1alpha1.SREProposalStatus) {}), propose.StateOpen, true},
		{"Git: approved, waiting for its PR", git(func(s *v1alpha1.SREProposalStatus) { s.Approval = approved }), propose.StateOpen, true},
		{"Git: PR open", git(func(s *v1alpha1.SREProposalStatus) {
			s.Approval, s.PR = approved, &v1alpha1.PRStatus{State: v1alpha1.PRStateOpen}
		}), propose.StateOpen, true},
		{"Git: dismissed by an operator", git(func(s *v1alpha1.SREProposalStatus) {
			s.Approval = &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseDismissed}
		}), propose.StateDismissed, true},
		{"Git: PR closed by a reviewer", git(func(s *v1alpha1.SREProposalStatus) {
			s.Approval, s.PR = approved, &v1alpha1.PRStatus{State: v1alpha1.PRStateClosed}
		}), propose.StateReviewerClosed, true},
		{"Git: PR closed by a reviewer, as kaddie-git-adapter records it", git(func(s *v1alpha1.SREProposalStatus) {
			s.Approval, s.PR = approved, &v1alpha1.PRStatus{State: v1alpha1.PRStateClosed, ClosedReason: "ClosedByReviewer"}
		}), propose.StateReviewerClosed, true},
		{"Git: PR closed by kaddie-git-adapter", git(func(s *v1alpha1.SREProposalStatus) {
			s.Approval, s.PR = approved, &v1alpha1.PRStatus{State: v1alpha1.PRStateClosed, ClosedReason: "Halted"}
		}), propose.StateClosed, false},
		{"Git: PR merged", git(func(s *v1alpha1.SREProposalStatus) {
			s.Approval, s.PR = approved, &v1alpha1.PRStatus{State: v1alpha1.PRStateMerged}
		}), propose.StateMerged, false},
		{"Git: kaddie-git-adapter couldn't push", git(func(s *v1alpha1.SREProposalStatus) {
			s.Approval, s.PushFailure = approved, &v1alpha1.PushFailure{Reason: "EditsDontApply"}
		}), propose.StatePushFailed, false},
		{"Api: no outcome", existing(t, "p", nil), propose.StateOpen, true},
		{"Api: an empty execution block", existing(t, "p", execution("")), propose.StateOpen, true},
		{"Api: an unknown phase is not open", existing(t, "p", execution("Whatever")), propose.StateFailed, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got := propose.StateOf(tt.p, 0, t0.Add(1000*time.Hour))
			if got != tt.state {
				t.Errorf("state = %s, want %s", got, tt.state)
			}
			if blocks := got == propose.StateOpen || got == propose.StateDismissed || got == propose.StateReviewerClosed; blocks != tt.dup {
				t.Errorf("blocks a redraft = %v, want %v", blocks, tt.dup)
			}
		})
	}
	expired := git(func(*v1alpha1.SREProposalStatus) {})
	if got := propose.StateOf(expired, time.Hour, t0.Add(time.Hour)); got != propose.StateExpired {
		t.Errorf("an open proposal at its expiry = %s, want Expired", got)
	}
	closed := git(func(s *v1alpha1.SREProposalStatus) {
		s.Approval = &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseDismissed}
	})
	if got := propose.StateOf(closed, time.Hour, t0.Add(2*time.Hour)); got != propose.StateDismissed {
		t.Errorf("a dismissed proposal past its expiry = %s, want Dismissed", got)
	}
}

func TestExpiredOpenProposalDoesNotBlockButADeclinedOneDoes(t *testing.T) {
	hour := time.Hour
	now := t0.Add(2 * hour)
	t.Run("expired open", func(t *testing.T) {
		r := newRig(t, withExpiry(hour, now), withObjects(existing(t, "proposal-old", nil)))
		r.mustPropose(scaleArgs)
	})
	t.Run("open and still within its expiry", func(t *testing.T) {
		r := newRig(t, withExpiry(3*hour, now), withObjects(existing(t, "proposal-old", nil)))
		if _, e := r.propose(scaleArgs); e == nil || e.Reason != api.ReasonDuplicate {
			t.Fatalf("got %v", e)
		}
	})
	t.Run("declined, past its expiry", func(t *testing.T) {
		r := newRig(t, withExpiry(hour, now), withObjects(existing(t, "proposal-old", execution("Dismissed"))))
		if _, e := r.propose(scaleArgs); e == nil || e.Reason != api.ReasonDuplicate {
			t.Fatalf("got %v", e)
		}
	})
}

func TestDuplicateRecomputesTheHashFromTheSpec(t *testing.T) {
	t.Run("a label copied onto a different proposal is not a duplicate", func(t *testing.T) {
		other := existing(t, "proposal-other", func(p *v1alpha1.SREProposal) {
			p.Spec.API.Requests[0].Name = "web"
		})
		hash, _ := propose.ContentHash(&[]v1alpha1.SREProposalSpec{scaleSpec()}[0])
		other.Labels[propose.LabelContentHash] = hash
		r := newRig(t, withObjects(other))
		r.mustPropose(scaleArgs)
	})
	t.Run("a different proposal's hash is not looked up", func(t *testing.T) {
		r := newRig(t, withObjects(existing(t, "proposal-old", func(p *v1alpha1.SREProposal) { p.Labels[propose.LabelContentHash] = "deadbeef" })))
		r.mustPropose(scaleArgs)
	})
}

func TestDuplicateNamesTheOldestOfSeveral(t *testing.T) {
	older := existing(t, "proposal-zzz", func(p *v1alpha1.SREProposal) { p.CreationTimestamp = metav1.NewTime(t0.Add(-time.Hour)) })
	r := newRig(t, withObjects(existing(t, "proposal-aaa", nil), older))
	_, e := r.propose(scaleArgs)
	if e == nil || e.Details["existing"] != "proposal-zzz" {
		t.Fatalf("got %v", e)
	}
}

func TestACreatedProposalBlocksItsRepeat(t *testing.T) {
	r := newRig(t)
	pc := r.mustPropose(scaleArgs)
	_, e := r.propose(scaleArgs)
	if e == nil || e.Reason != api.ReasonDuplicate || e.Details["existing"] != pc.Name {
		t.Fatalf("got %v, want Duplicate of %s", e, pc.Name)
	}
}

func TestDuplicateComesAfterTheRiskCheck(t *testing.T) {
	flagged := existing(t, "proposal-old", func(p *v1alpha1.SREProposal) {
		p.Spec.API.Requests[0] = v1alpha1.APIRequest{RequestFields: v1alpha1.RequestFields{
			Verb: "create", APIVersion: "v1", Resource: "secrets", Namespace: "payments", Body: `{"metadata":{"name":"db"}}`}}
	})
	// The existing object's labelled hash is of its own spec; refresh it.
	hash, _ := propose.ContentHash(&flagged.Spec)
	flagged.Labels[propose.LabelContentHash] = hash
	r := newRig(t, withObjects(flagged))
	args := `{"requests":[{"verb":"create","apiVersion":"v1","resource":"secrets","namespace":"payments","body":"{\"metadata\":{\"name\":\"db\"}}"}],"justification":"j"%s}`
	if _, e := r.propose(strings.Replace(args, "%s", "", 1)); e == nil || e.Reason != api.ReasonRiskExplanationRequired {
		t.Fatalf("got %v, want RiskExplanationRequired first (tools §12.4 order)", e)
	}
	if _, e := r.propose(strings.Replace(args, "%s", `,"riskExplanation":"Secret: needed."`, 1)); e == nil || e.Reason != api.ReasonDuplicate {
		t.Fatalf("got %v, want Duplicate once explained", e)
	}
}
