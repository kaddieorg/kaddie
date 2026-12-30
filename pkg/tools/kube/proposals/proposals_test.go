package proposals_test

import (
	"context"
	"encoding/json"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/tools/kube/proposals"
	"github.com/kaddieorg/kaddie/pkg/tools/server"
)

type tagger struct{ err error }

func (r tagger) RedactObject(_ context.Context, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error) {
	if r.err != nil {
		return nil, r.err
	}
	if gvk.Kind != "SREProposal" || gvk.Group != "kaddie.org" {
		panic("wrong kind " + gvk.String())
	}
	b, _ := json.Marshal(obj)
	var out map[string]any
	_ = json.Unmarshal([]byte(strings.ReplaceAll(string(b), "hunter2", "<redacted:x:00000000>")), &out)
	return out, nil
}

func apiProposal(name, session, run, justification string, at time.Time) *v1alpha1.SREProposal {
	return &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{Name: name, Namespace: "kaddie-system", UID: "uid-" + "x", CreationTimestamp: metav1.NewTime(at)},
		Spec: v1alpha1.SREProposalSpec{
			Type: v1alpha1.ProposalTypeAPI, SessionID: session, RunID: run, Justification: justification,
			API: &v1alpha1.APIProposal{Requests: []v1alpha1.APIRequest{{RequestFields: v1alpha1.RequestFields{
				Verb: "delete", APIVersion: "v1", Resource: "pods", Namespace: "a", Name: "x"}}}},
		},
	}
}

func readProposal(name, group, resource string) *v1alpha1.SREProposal {
	p := apiProposal(name, "ses_r", "run_r", "need read", time.Unix(0, 0))
	p.Spec.API.Requests[0].RequestFields = v1alpha1.RequestFields{
		Verb: "patch", APIVersion: "rbac.authorization.k8s.io/v1", Resource: "clusterroles", Name: "kaddie-agent-read",
		PatchType: v1alpha1.PatchTypeJSONPatch,
		Body:      `[{"op":"add","path":"/rules/-","value":{"apiGroups":["` + group + `"],"resources":["` + resource + `"],"verbs":["get","list","watch"]}}]`,
	}
	return p
}

func store(t *testing.T, red proposals.Redactor, objs ...client.Object) *proposals.Store {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	field := func(get func(*v1alpha1.SREProposal) string) client.IndexerFunc {
		return func(o client.Object) []string {
			if v := get(o.(*v1alpha1.SREProposal)); v != "" {
				return []string{v}
			}
			return nil
		}
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).
		WithIndex(&v1alpha1.SREProposal{}, proposals.IndexSession, field(func(p *v1alpha1.SREProposal) string { return p.Spec.SessionID })).
		WithIndex(&v1alpha1.SREProposal{}, proposals.IndexRun, field(func(p *v1alpha1.SREProposal) string { return p.Spec.RunID })).
		Build()
	return &proposals.Store{Reader: c, Namespace: "kaddie-system", Redactor: red}
}

func TestList_BySessionAndRunInCreationOrderRedacted(t *testing.T) {
	t0 := time.Unix(1000, 0)
	s := store(t, tagger{},
		apiProposal("p2", "ses_a", "run_2", "second hunter2", t0.Add(time.Minute)),
		apiProposal("p1", "ses_a", "run_1", "first", t0),
		apiProposal("p3", "ses_b", "run_3", "other session", t0),
	)
	got, err := s.List(context.Background(), server.BySession, "ses_a")
	if err != nil {
		t.Fatal(err)
	}
	if len(got.Items) != 2 || got.Items[0].Name != "p1" || got.Items[1].Name != "p2" {
		t.Fatalf("items = %+v", got.Items)
	}
	if strings.Contains(string(got.Items[1].Spec), "hunter2") || !strings.Contains(string(got.Items[1].Spec), "<redacted:x:00000000>") {
		t.Errorf("spec was not redacted: %s", got.Items[1].Spec)
	}
	if !got.Items[0].CreationTimestamp.Equal(t0) || got.Items[0].Status != nil {
		t.Errorf("view = %+v", got.Items[0])
	}
	byRun, err := s.List(context.Background(), server.ByRun, "run_3")
	if err != nil || len(byRun.Items) != 1 || byRun.Items[0].Name != "p3" {
		t.Errorf("by run: %+v, %v", byRun, err)
	}
	none, err := s.List(context.Background(), server.ByRun, "run_none")
	if err != nil || none.Items == nil || len(none.Items) != 0 {
		t.Errorf("no proposals: %+v, %v (want an empty list, not null)", none, err)
	}
}

func TestList_StatusIsIncludedWhenSet(t *testing.T) {
	p := apiProposal("p1", "ses_a", "run_1", "j", time.Unix(0, 0))
	p.Status.Execution = &v1alpha1.ExecutionStatus{Phase: v1alpha1.ExecutionPhase("Executed")}
	s := store(t, tagger{}, p)
	got, err := s.List(context.Background(), server.BySession, "ses_a")
	if err != nil || !strings.Contains(string(got.Items[0].Status), "Executed") {
		t.Errorf("status = %s, %v", got.Items[0].Status, err)
	}
}

func TestList_RedactionFailureDropsEverything(t *testing.T) {
	s := store(t, tagger{err: errors.New("RedactionFailed")}, apiProposal("p1", "ses_a", "run_1", "j", time.Unix(0, 0)))
	got, err := s.List(context.Background(), server.BySession, "ses_a")
	if err == nil || len(got.Items) != 0 {
		t.Errorf("got %+v, %v", got, err)
	}
}

func TestOpenReadProposalsSkipsActedOnOnes(t *testing.T) {
	open := readProposal("open", "g1", "r1")
	executed := readProposal("executed", "g2", "r2")
	executed.Status.Execution = &v1alpha1.ExecutionStatus{Phase: v1alpha1.ExecutionPhase("Executed")}
	dismissed := readProposal("dismissed", "g3", "r3")
	dismissed.Status.Execution = &v1alpha1.ExecutionStatus{Phase: v1alpha1.ExecutionPhase("Dismissed")}
	dup := readProposal("dup", "g1", "r1")
	other := apiProposal("other", "s", "r", "j", time.Unix(0, 0))
	two := readProposal("two", "g1", "r1")
	two.Spec.API.Requests = append(two.Spec.API.Requests, readProposal("", "g4", "r4").Spec.API.Requests...)
	s := store(t, tagger{}, open, executed, dismissed, dup, other, two)
	got := s.OpenReadProposals()
	if want := []proposal.ReadType{{Group: "g1", Resource: "r1"}, {Group: "g4", Resource: "r4"}}; !slices.Equal(got, want) {
		t.Errorf("open read proposals = %+v", got)
	}
}

func TestList_ViewCarriesUIDCreationTimestampAndTheSpecsEvidence(t *testing.T) {
	at := time.Unix(5000, 0)
	p := apiProposal("p1", "ses_a", "run_1", "j", at)
	p.UID = "9f1c-uid"
	p.Spec.Evidence = []v1alpha1.EvidenceRef{{APIGroup: "apps", Kind: "Deployment", Namespace: "a", Name: "api"}}
	for _, by := range []struct {
		by server.ProposalBy
		id string
	}{{server.BySession, "ses_a"}, {server.ByRun, "run_1"}} {
		got, err := store(t, tagger{}, p).List(context.Background(), by.by, by.id)
		if err != nil || len(got.Items) != 1 {
			t.Fatalf("%s: %+v, %v", by.by, got, err)
		}
		v := got.Items[0]
		var spec struct {
			Evidence []v1alpha1.EvidenceRef `json:"evidence"`
			RunID    string                 `json:"runId"`
		}
		if err := json.Unmarshal(v.Spec, &spec); err != nil {
			t.Fatal(err)
		}
		if v.UID != "9f1c-uid" || !v.CreationTimestamp.Equal(at) || len(spec.Evidence) != 1 || spec.Evidence[0].Name != "api" || spec.RunID != "run_1" {
			t.Errorf("%s: view = %+v, spec = %s", by.by, v, v.Spec)
		}
	}
}
