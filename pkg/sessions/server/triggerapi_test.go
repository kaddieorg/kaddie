package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/url"
	"slices"
	"testing"
	"time"

	authzv1 "k8s.io/api/authorization/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/sessions/triggers"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

type fakeInstances struct{ docs []trigger.Instance }

func (f fakeInstances) rowOf(in trigger.Instance) triggers.Row {
	return triggers.Row{ID: in.ID, Trigger: in.Trigger, Mode: in.Mode, Firing: in.CurrentlyFiring, LastFired: in.LastFired, Namespace: in.Subject.Namespace()}
}

func (f fakeInstances) Rows(_ context.Context, q triggers.Query) ([]triggers.Row, error) {
	var rows []triggers.Row
	for _, in := range f.docs {
		if q.Trigger == "" || q.Trigger == in.Trigger {
			rows = append(rows, f.rowOf(in))
		}
	}
	slices.SortFunc(rows, triggers.CompareRows)
	return rows, nil
}

func (f fakeInstances) Lookup(_ context.Context, id string) (triggers.Row, bool, error) {
	for _, in := range f.docs {
		if in.ID == id {
			return f.rowOf(in), true, nil
		}
	}
	return triggers.Row{}, false, nil
}

func (f fakeInstances) Document(_ context.Context, r triggers.Row) (trigger.Instance, bool, error) {
	for _, in := range f.docs {
		if in.ID == r.ID {
			return in, true, nil
		}
	}
	return trigger.Instance{}, false, nil
}

func podInstance(id, name, ns string, firing bool, at time.Time) trigger.Instance {
	return trigger.Instance{
		ID: id, Trigger: name, Mode: v1alpha1.TriggerModeActive, Source: trigger.SourceWatch, CurrentlyFiring: firing, CountFired: 1, LastFired: &at,
		Subject: trigger.Subject{Object: &trigger.ObjectSubject{APIVersion: "v1", Resource: "pods", Namespace: ns, Name: "p"}},
	}
}

func TestTriggerInstanceRoutesNeedBothReviewsAndTheSubjectsVisibility(t *testing.T) {
	e := newEnv(t)
	allowed := map[string]map[string]bool{"alice": {"crashloop": true}, "bob": {}, "admin": {"crashloop": true, "digest": true}, "carol": {"crashloop": true, "digest": true}}
	e.access.Decide = func(spec authzv1.SubjectAccessReviewSpec) (bool, error) {
		a := spec.ResourceAttributes
		switch {
		case a.Resource == authn.ResourceSessions:
			return spec.User != "carol", nil
		case a.Resource == authn.ResourceTriggers:
			return allowed[spec.User][a.Name], nil
		case a.Resource == "pods" && a.Subresource == "log":
			return spec.User == "admin" || spec.User == "carol" || (spec.User == "alice" && a.Namespace == "a"), nil
		}
		return false, nil
	}
	in := e.newInstance()
	t0 := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	digest := trigger.Instance{ID: "tri_digest", Trigger: "digest", Mode: v1alpha1.TriggerModeShadow, Source: trigger.SourceSchedule, CountFired: 3, LastFired: &t0}
	in.Srv.Triggers = fakeInstances{docs: []trigger.Instance{
		podInstance("tri_a1", "crashloop", "a", true, t0),
		podInstance("tri_a2", "crashloop", "a", false, t0.Add(time.Hour)),
		podInstance("tri_b1", "crashloop", "b", true, t0),
		digest,
	}}

	type page struct {
		Instances     []trigger.Instance `json:"instances"`
		NextPageToken string             `json:"nextPageToken"`
	}
	list := func(user string, q url.Values) (resp, page) {
		r := in.as(user, "GET", "/v1/trigger-instances?"+q.Encode())
		var p page
		if r.Status == http.StatusOK {
			r.json(t, &p)
		}
		return r, p
	}
	ids := func(p page) []string {
		var out []string
		for _, i := range p.Instances {
			out = append(out, i.ID)
		}
		return out
	}

	if r, p := list("alice", nil); r.Status != http.StatusOK || !slices.Equal(ids(p), []string{"tri_a1", "tri_a2"}) || p.NextPageToken != "" {
		t.Fatalf("alice sees only crashloop in namespace a, firing first: %d %s", r.Status, r.Body)
	}
	if _, p := list("admin", nil); !slices.Equal(ids(p), []string{"tri_a1", "tri_b1", "tri_a2", "tri_digest"}) {
		t.Fatalf("admin sees everything, firing first then newest: %v", ids(p))
	}
	if _, p := list("bob", nil); len(p.Instances) != 0 {
		t.Fatalf("bob has no get on any sretrigger: %v", ids(p))
	}

	r, first := list("admin", url.Values{"pageSize": {"2"}})
	if len(first.Instances) != 2 || first.NextPageToken == "" {
		t.Fatalf("first page: %s", r.Body)
	}
	_, second := list("admin", url.Values{"pageSize": {"2"}, "pageToken": {first.NextPageToken}})
	if !slices.Equal(append(ids(first), ids(second)...), []string{"tri_a1", "tri_b1", "tri_a2", "tri_digest"}) || second.NextPageToken != "" {
		t.Fatalf("pages: %v then %v (token %q)", ids(first), ids(second), second.NextPageToken)
	}
	var raw map[string]json.RawMessage
	r = in.as("admin", "GET", "/v1/trigger-instances?pageSize=10")
	r.json(t, &raw)
	if _, ok := raw["instances"]; !ok {
		t.Fatalf("envelope: %s", r.Body)
	}
	if _, ok := raw["nextPageToken"]; ok {
		t.Fatalf("nextPageToken is omitted on the last page: %s", r.Body)
	}
	if r, _ := list("admin", url.Values{"bogus": {"1"}}); r.Status != http.StatusBadRequest {
		t.Fatalf("unknown parameter: %d", r.Status)
	}
	if r, _ := list("admin", url.Values{"pageSize": {"1"}, "pageToken": {first.NextPageToken}, "trigger": {"digest"}}); r.Status != http.StatusBadRequest {
		t.Fatalf("a token made for other filters: %d", r.Status)
	}

	var got trigger.Instance
	r = in.as("alice", "GET", "/v1/trigger-instances/tri_a1")
	r.json(t, &got)
	if r.Status != http.StatusOK || got.ID != "tri_a1" || got.Subject.Object == nil {
		t.Fatalf("GetTriggerInstance returns the bare instance: %d %s", r.Status, r.Body)
	}
	if r = in.as("alice", "GET", "/v1/trigger-instances/tri_b1"); r.Status != http.StatusForbidden || r.code(t) != "VisibilityDenied" {
		t.Fatalf("namespace b: %d %s", r.Status, r.Body)
	}
	if r = in.as("alice", "GET", "/v1/trigger-instances/tri_digest"); r.Status != http.StatusForbidden || r.code(t) != "Forbidden" {
		t.Fatalf("no get on sretriggers/digest: %d %s", r.Status, r.Body)
	}
	if r = in.as("admin", "GET", "/v1/trigger-instances/tri_digest"); r.Status != http.StatusOK {
		t.Fatalf("a schedule instance needs the cluster-wide check, which admin has: %d %s", r.Status, r.Body)
	}
	if r = in.as("admin", "GET", "/v1/trigger-instances/tri_nope"); r.Status != http.StatusNotFound {
		t.Fatalf("unknown ID: %d", r.Status)
	}

	// carol may get every sretrigger and see every namespace, but has no get
	// on sresessions.
	if r, _ := list("carol", nil); r.Status != http.StatusForbidden || r.code(t) != "Forbidden" {
		t.Fatalf("listing without get on sresessions: %d %s", r.Status, r.Body)
	}
	if r = in.as("carol", "GET", "/v1/trigger-instances/tri_a1"); r.Status != http.StatusForbidden || r.code(t) != "Forbidden" {
		t.Fatalf("reading without get on sresessions: %d %s", r.Status, r.Body)
	}
}
