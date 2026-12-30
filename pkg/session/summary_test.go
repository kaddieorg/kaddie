package session_test

import (
	"encoding/json"
	"errors"
	"fmt"
	"testing"
	"time"

	"github.com/google/go-cmp/cmp"

	"github.com/kaddieorg/kaddie/pkg/session"
)

type sessionBuilder struct {
	t       *testing.T
	id      string
	tail    session.Tail
	now     time.Time
	lines   [][]byte
	records []session.Record
	live    session.Summary
}

func newBuilder(t *testing.T, id string) *sessionBuilder {
	t.Helper()
	return &sessionBuilder{t: t, id: id, now: time.Date(2026, 11, 1, 9, 0, 0, 0, time.UTC), live: session.NewSummary()}
}

func (b *sessionBuilder) at(ts time.Time) *sessionBuilder { b.now = ts; return b }

func (b *sessionBuilder) add(run, actor, typ string, data any) session.Record {
	b.t.Helper()
	b.now = b.now.Add(time.Second)
	recs, lines, tail := mustSeal(b.t, b.id, b.tail, b.now, draft(b.t, run, actor, typ, data))
	b.tail = tail
	b.lines = append(b.lines, lines...)
	b.records = append(b.records, recs...)
	if err := b.live.Apply(recs[0], len(lines[0])); err != nil {
		b.t.Fatalf("Apply seq %d (%s): %v", recs[0].Seq, typ, err)
	}
	return recs[0]
}

func (b *sessionBuilder) humanStart(user, text string) {
	b.add("", "human:"+user, "session_started", session.SessionStarted{Source: session.SourceHuman, RequestedBy: user, Title: session.MessageTitle(text)})
	b.add("", "human:"+user, "message", session.Message{Text: text})
}

func (b *sessionBuilder) queue(run string, attempt int, by session.QueuedBy, reason string) {
	b.add(run, "kaddie-sessions", "run_queued", session.RunQueued{Attempt: attempt, QueuedBy: by, Reason: reason, InputThroughSeq: b.live.LastInputSeq})
}

func leaseHash(run string, attempt int) string { return fmt.Sprintf("sha256:%s/%d", run, attempt) }

func (b *sessionBuilder) claim(run string, attempt int) {
	b.add(run, "kaddie-sessions", "run_claimed", session.RunClaimed{Attempt: attempt, LeaseSeconds: 60, LeaseTokenHash: leaseHash(run, attempt)})
}

func (b *sessionBuilder) end(run string, outcome session.Outcome, reason string, attempt int) {
	b.add(run, "kaddie-agent", "run_ended", session.RunEnded{Outcome: outcome, Reason: reason, Attempt: attempt, Summary: "done"})
}

func (b *sessionBuilder) rebuilt() session.Summary {
	b.t.Helper()
	s, err := session.Rebuild(b.id, b.lines)
	if err != nil {
		b.t.Fatalf("Rebuild: %v", err)
	}
	return s
}

func pod(ns, name string) session.ObjectRef {
	return session.ObjectRef{Kind: "Pod", Namespace: ns, Name: name}
}

func roundTrip(t *testing.T, s session.Summary) session.Summary {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	var out session.Summary
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	return out
}

func TestSummaryRebuildEqualsIncremental(t *testing.T) {
	b := newBuilder(t, "ses_1")
	b.humanStart("ann", "why is checkout crashlooping?")
	b.queue("run_1", 1, session.QueuedByHuman, "Start")

	b.add("", "human:bob", "message", session.Message{Text: "early input"})
	if b.live.FollowUpPending {
		t.Fatal("input before the first claim must not owe a follow-up")
	}

	b.claim("run_1", 1)
	claimSeq := b.live.LastSeq
	if cr := b.live.CurrentRun; cr.State != session.RunStateClaimed || cr.FirstClaimSeq != claimSeq {
		t.Fatalf("current run after claim: %+v", cr)
	}
	if cr := b.live.CurrentRun; cr.LeaseTokenHash != leaseHash("run_1", 1) || cr.HumanInput {
		t.Fatalf("lease hash or human input after claim: %+v", cr)
	}

	b.add("", "human:ann", "message", session.Message{Text: "also check the db"})
	if !b.live.FollowUpPending || b.live.LastInputSeq != b.live.LastSeq {
		t.Fatalf("mid-run message: pending=%v lastInputSeq=%d", b.live.FollowUpPending, b.live.LastInputSeq)
	}
	if !b.live.CurrentRun.HumanInput {
		t.Fatal("a human message after the first claim must set humanInput")
	}

	b.add("run_1", "kaddie-agent", "tool_call", map[string]any{
		"tool": "get_resource", "namespaces": []string{"shop", "db"}, "clusterWide": false,
		"objects": []session.ObjectRef{pod("shop", "web-1")},
	})
	b.add("run_1", "kaddie-agent", "tool_call", map[string]any{
		"tool": "list_pods", "namespaces": []string{"shop", "ops"}, "clusterWide": true,
		"objects": []session.ObjectRef{pod("shop", "web-1"), pod("db", "pg-0")},
	})
	b.add("run_1", "kaddie-agent", "llm_turn", map[string]any{"model": "m"})
	b.add("run_1", "kaddie-agent", "proposal_created", map[string]any{
		"name": "prop-1", "evidence": []session.ObjectRef{pod("db", "pg-0"), {APIGroup: "apps", Kind: "Deployment", Namespace: "shop", Name: "web"}},
	})
	b.add("run_1", "kaddie-agent", "proposal_created", map[string]any{"name": "prop-2"})

	got := b.live
	if want := []string{"db", "ops", "shop"}; !cmp.Equal(got.Namespaces, want) || !got.ClusterWide {
		t.Fatalf("namespaces = %v clusterWide = %v", got.Namespaces, got.ClusterWide)
	}
	if want := []session.ObjectRef{pod("shop", "web-1"), pod("db", "pg-0"), {APIGroup: "apps", Kind: "Deployment", Namespace: "shop", Name: "web"}}; !cmp.Equal(got.Objects, want) {
		t.Fatalf("objects = %v", got.Objects)
	}
	if !cmp.Equal(got.Proposals, []string{"prop-1", "prop-2"}) || got.Counts.Proposals != 2 {
		t.Fatalf("proposals = %v (%d)", got.Proposals, got.Counts.Proposals)
	}
	if !cmp.Equal(got.Participants, []string{"human:ann", "human:bob"}) {
		t.Fatalf("participants = %v", got.Participants)
	}

	b.end("run_1", session.OutcomeCompleted, "Done", 1)
	if b.live.CurrentRun != nil || !b.live.FollowUpPending {
		t.Fatalf("after Completed: current=%v pending=%v (a follow-up is owed)", b.live.CurrentRun, b.live.FollowUpPending)
	}
	if lr := b.live.LastRun; lr == nil || lr.ID != "run_1" || lr.Outcome != session.OutcomeCompleted || lr.Reason != "Done" || lr.Summary != "done" || lr.EndedAt != b.live.LastActivityAt {
		t.Fatalf("lastRun = %+v", lr)
	}

	b.queue("run_2", 1, session.QueuedByHuman, "FollowUp")
	if b.live.FollowUpPending || b.live.Counts.Runs != 2 || b.live.CurrentRun.FirstClaimSeq != 0 {
		t.Fatalf("follow-up run: %+v pending=%v", b.live.CurrentRun, b.live.FollowUpPending)
	}
	b.claim("run_2", 1)
	secondClaim := b.live.CurrentRun.FirstClaimSeq

	run2QueuedAt := b.live.CurrentRun.QueuedAt
	b.queue("run_2", 2, session.QueuedByHuman, "LeaseLost")
	if cr := b.live.CurrentRun; cr.State != session.RunStateQueued || cr.Attempt != 2 || cr.QueuedAt != run2QueuedAt || cr.FirstClaimSeq != secondClaim {
		t.Fatalf("requeue: %+v (queuedAt must stay %s)", cr, run2QueuedAt)
	}
	if b.live.CurrentRun.LeaseTokenHash != "" {
		t.Fatalf("a requeued run keeps the lease hash %q", b.live.CurrentRun.LeaseTokenHash)
	}
	if b.live.Counts.Runs != 2 {
		t.Fatalf("a requeue counted as a new run: %d", b.live.Counts.Runs)
	}
	b.claim("run_2", 2)
	if cr := b.live.CurrentRun; cr.Attempt != 2 || cr.FirstClaimSeq != secondClaim {
		t.Fatalf("second claim: %+v", cr)
	}
	if cr := b.live.CurrentRun; cr.LeaseTokenHash != leaseHash("run_2", 2) || cr.HumanInput {
		t.Fatalf("second claim lease hash or human input: %+v", cr)
	}

	b.add("", "human:ann", "message", session.Message{Text: "one more thing"})
	if !b.live.FollowUpPending {
		t.Fatal("message after a requeue and claim owes a follow-up")
	}
	b.end("run_2", session.OutcomeAborted, "Halted", 2)
	if b.live.FollowUpPending || b.live.CurrentRun != nil {
		t.Fatalf("Aborted must clear the follow-up: pending=%v", b.live.FollowUpPending)
	}

	want := b.rebuilt()
	if diff := cmp.Diff(want, b.live); diff != "" {
		t.Fatalf("rebuilt summary differs from the incremental one (-rebuilt +live):\n%s", diff)
	}
	if diff := cmp.Diff(want, roundTrip(t, want)); diff != "" {
		t.Fatalf("summary changed across JSON (-before +after):\n%s", diff)
	}

	if want.ID != "ses_1" || want.V != 1 || want.Source != session.SourceHuman || want.RequestedBy != "ann" ||
		want.Title != "why is checkout crashlooping?" || want.Integrity != session.IntegrityOk {
		t.Fatalf("provenance fields: %+v", want)
	}
	if want.Counts.Records != want.LastSeq || want.LastSeq != uint64(len(b.lines)) || want.LastHash != b.records[len(b.records)-1].Hash {
		t.Fatalf("lastSeq/lastHash/records: %+v", want)
	}
	var total int64
	for _, l := range b.lines {
		total += int64(len(l))
	}
	if want.Counts.Bytes != total {
		t.Fatalf("bytes = %d, want %d", want.Counts.Bytes, total)
	}
	if want.CreatedAt != b.records[0].TS || want.LastActivityAt != b.records[len(b.records)-1].TS {
		t.Fatalf("createdAt=%s lastActivityAt=%s", want.CreatedAt, want.LastActivityAt)
	}
}

func TestSummaryIsStatefulOnlyThroughRecords(t *testing.T) {
	b := newBuilder(t, "ses_1")
	b.humanStart("ann", "hi")
	b.queue("run_1", 1, session.QueuedByHuman, "Start")
	b.claim("run_1", 1)

	for i := 1; i <= len(b.lines); i++ {
		prefix, err := session.Rebuild("ses_1", b.lines[:i])
		if err != nil {
			t.Fatalf("prefix %d: %v", i, err)
		}
		if prefix.LastSeq != uint64(i) {
			t.Fatalf("prefix %d lastSeq %d", i, prefix.LastSeq)
		}
	}
}

func TestFollowUpDerivation(t *testing.T) {
	type step func(b *sessionBuilder)
	input := func(b *sessionBuilder) { b.add("", "human:ann", "message", session.Message{Text: "more"}) }
	signal := func(b *sessionBuilder) {
		b.add("", "trigger:crash", "signal", map[string]any{"object": pod("a", "p")})
	}
	queue := func(b *sessionBuilder) { b.queue("run_1", 1, session.QueuedByHuman, "Start") }
	claim := func(b *sessionBuilder) { b.claim("run_1", 1) }
	end := func(o session.Outcome) step {
		return func(b *sessionBuilder) { b.end("run_1", o, "Done", 1) }
	}

	cases := []struct {
		name  string
		steps []step
		want  bool
	}{
		{"no run yet", []step{input}, false},
		{"input while queued, never claimed", []step{queue, input}, false},
		{"signal while queued, never claimed", []step{queue, signal}, false},
		{"input before claim, none after", []step{queue, input, claim}, false},
		{"message after claim", []step{queue, claim, input}, true},
		{"signal after claim", []step{queue, claim, signal}, true},
		{"input after claim then Completed", []step{queue, claim, input, end(session.OutcomeCompleted)}, true},
		{"input after claim then Failed", []step{queue, claim, input, end(session.OutcomeFailed)}, true},
		{"input after claim then Aborted", []step{queue, claim, input, end(session.OutcomeAborted)}, false},
		{"input before claim, Completed", []step{queue, input, claim, end(session.OutcomeCompleted)}, false},
		{"input after Aborted run", []step{queue, claim, end(session.OutcomeAborted), input}, false},
		{"input after Completed run", []step{queue, claim, end(session.OutcomeCompleted), input}, false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			b := newBuilder(t, "ses_1")
			b.humanStart("ann", "hi")
			for _, s := range tc.steps {
				s(b)
			}
			if b.live.FollowUpPending != tc.want {
				t.Fatalf("incremental followUpPending = %v, want %v", b.live.FollowUpPending, tc.want)
			}
			if got := b.rebuilt().FollowUpPending; got != tc.want {
				t.Fatalf("rebuilt followUpPending = %v, want %v", got, tc.want)
			}
		})
	}
}

func TestHT38_SummaryObjectsUnionAndTruncation(t *testing.T) {
	b := newBuilder(t, "ses_1")
	b.add("", "trigger:crash", "session_started", session.SessionStarted{Source: session.SourceTrigger, RequestedBy: "trigger:crash", Trigger: "crash", TriggerInstance: "tri_1", Fire: 1, Title: "t"})
	sigObj := session.ObjectRef{APIGroup: "apps", Kind: "Deployment", Namespace: "shop", Name: "web"}
	b.add("", "trigger:crash", "signal", map[string]any{"object": sigObj, "triggerInstance": "tri_1", "fire": 1})
	b.add("", "trigger:crash", "signal", map[string]any{"reason": "no object"})
	b.add("run_1", "kaddie-agent", "tool_call", map[string]any{"objects": []session.ObjectRef{pod("shop", "web-1"), sigObj}})
	b.add("run_1", "kaddie-agent", "proposal_created", map[string]any{"name": "p", "evidence": []session.ObjectRef{pod("shop", "web-2"), pod("shop", "web-1")}})

	want := []session.ObjectRef{sigObj, pod("shop", "web-1"), pod("shop", "web-2")}
	if !cmp.Equal(b.live.Objects, want) || b.live.ObjectsTruncated {
		t.Fatalf("objects = %v truncated = %v", b.live.Objects, b.live.ObjectsTruncated)
	}

	var batch []session.ObjectRef
	for i := 0; i < 250; i++ {
		batch = append(batch, pod("fill", fmt.Sprintf("p%03d", i)))
	}
	b.add("run_1", "kaddie-agent", "tool_call", map[string]any{"objects": batch})

	if len(b.live.Objects) != session.MaxSummaryObjects || !b.live.ObjectsTruncated {
		t.Fatalf("len = %d truncated = %v", len(b.live.Objects), b.live.ObjectsTruncated)
	}
	if b.live.Objects[0] != sigObj || b.live.Objects[199] != pod("fill", "p196") {
		t.Fatalf("truncation must keep the first 200 in order: first=%v last=%v", b.live.Objects[0], b.live.Objects[199])
	}
	if diff := cmp.Diff(b.rebuilt(), b.live); diff != "" {
		t.Fatalf("rebuild differs (-rebuilt +live):\n%s", diff)
	}
}

func TestSummaryObjectsAtCapNotTruncatedByDuplicates(t *testing.T) {
	b := newBuilder(t, "ses_1")
	b.humanStart("ann", "x")
	var batch []session.ObjectRef
	for i := 0; i < session.MaxSummaryObjects; i++ {
		batch = append(batch, pod("fill", fmt.Sprintf("p%03d", i)))
	}
	b.add("run_1", "kaddie-agent", "tool_call", map[string]any{"objects": batch})
	b.add("run_1", "kaddie-agent", "tool_call", map[string]any{"objects": batch[:5]})
	if b.live.ObjectsTruncated || len(b.live.Objects) != session.MaxSummaryObjects {
		t.Fatalf("truncated = %v len = %d", b.live.ObjectsTruncated, len(b.live.Objects))
	}
	b.add("run_1", "kaddie-agent", "tool_call", map[string]any{"objects": []session.ObjectRef{pod("fill", "extra")}})
	if !b.live.ObjectsTruncated {
		t.Fatal("a 201st distinct object must set objectsTruncated")
	}
}

func TestSummaryTriggerRunsByDay(t *testing.T) {
	day := func(d int) time.Time { return time.Date(2026, 11, d, 10, 0, 0, 0, time.UTC) }
	b := newBuilder(t, "ses_t")
	b.at(day(1)).add("", "trigger:crash", "session_started", session.SessionStarted{Source: session.SourceTrigger, RequestedBy: "trigger:crash", Trigger: "crash", Title: "crash"})
	b.add("", "trigger:crash", "signal", map[string]any{})

	run := func(id string, by session.QueuedBy) {
		b.queue(id, 1, by, "Signal")
		b.claim(id, 1)
		b.end(id, session.OutcomeCompleted, "Done", 1)
	}
	run("r1", session.QueuedByTrigger)
	run("r1b", session.QueuedByTrigger)
	run("rh", session.QueuedByHuman)
	b.queue("r1c", 1, session.QueuedByTrigger, "Signal")
	b.queue("r1c", 2, session.QueuedByTrigger, "LeaseLost")
	if got := b.live.Counts.TriggerRunsByDay; !cmp.Equal(got, map[string]int{"2026-11-01": 3}) {
		t.Fatalf("a requeue or human run changed triggerRunsByDay: %v", got)
	}

	b.claim("r1c", 1)
	b.end("r1c", session.OutcomeCompleted, "Done", 1)
	b.at(day(2))
	run("r2", session.QueuedByTrigger)
	b.at(day(3))
	run("r3", session.QueuedByTrigger)
	run("r3b", session.QueuedByTrigger)

	got := b.live.Counts.TriggerRunsByDay
	if len(got) != 2 || got["2026-11-03"] != 2 || got["2026-11-04"] != 0 {
		t.Fatalf("after pruning: %v", got)
	}
	if _, ok := got["2026-11-01"]; ok {
		t.Fatalf("oldest day kept: %v", got)
	}
	if diff := cmp.Diff(b.rebuilt(), b.live); diff != "" {
		t.Fatalf("rebuild differs:\n%s", diff)
	}
}

func TestSummaryTriggerSessionProvenance(t *testing.T) {
	b := newBuilder(t, "ses_t")
	obj := session.ObjectRef{APIGroup: "apps", Kind: "Deployment", Namespace: "shop", Name: "web"}
	title := session.TriggerTitle("crash", &obj)
	b.add("", "trigger:crash", "session_started", session.SessionStarted{
		Source: session.SourceTrigger, RequestedBy: "trigger:crash", Trigger: "crash", TriggerInstance: "tri_9", Fire: 3, Title: title,
	})
	b.add("", "trigger:crash", "signal", map[string]any{"object": obj})
	s := b.rebuilt()
	if s.Source != session.SourceTrigger || s.Trigger != "crash" || s.TriggerInstance != "tri_9" || s.Fire != 3 || s.Title != "crash: Deployment/shop/web" {
		t.Fatalf("%+v", s)
	}
	if len(s.Participants) != 0 {
		t.Fatalf("a signal is not a participant: %v", s.Participants)
	}
	if s.LastInputSeq != 2 || s.FollowUpPending {
		t.Fatalf("lastInputSeq = %d pending = %v", s.LastInputSeq, s.FollowUpPending)
	}
	if diff := cmp.Diff(s, roundTrip(t, s)); diff != "" {
		t.Fatalf("round trip:\n%s", diff)
	}
}

func TestSummaryJSONFieldNames(t *testing.T) {
	b := newBuilder(t, "ses_1")
	b.humanStart("ann", "hi")
	b.queue("run_1", 1, session.QueuedByHuman, "Start")
	raw, err := json.Marshal(b.live)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]json.RawMessage
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"v", "id", "createdAt", "lastActivityAt", "source", "requestedBy", "title", "counts", "participants", "namespaces",
		"clusterWide", "objects", "objectsTruncated", "currentRun", "followUpPending", "proposals", "lastSeq", "lastHash", "lastInputSeq", "integrity"} {
		if _, ok := m[k]; !ok {
			t.Errorf("summary lacks %q: %s", k, raw)
		}
	}
	var counts map[string]json.RawMessage
	if err := json.Unmarshal(m["counts"], &counts); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"runs", "proposals", "records", "bytes", "triggerRunsByDay"} {
		if _, ok := counts[k]; !ok {
			t.Errorf("counts lacks %q", k)
		}
	}
	var cr map[string]json.RawMessage
	if err := json.Unmarshal(m["currentRun"], &cr); err != nil {
		t.Fatal(err)
	}
	for _, k := range []string{"id", "state", "attempt", "queuedBy", "queuedAt", "firstClaimSeq"} {
		if _, ok := cr[k]; !ok {
			t.Errorf("currentRun lacks %q", k)
		}
	}
}

func TestSummaryApplyRefusesBadRecords(t *testing.T) {
	b := newBuilder(t, "ses_1")
	b.humanStart("ann", "hi")
	b.queue("run_1", 1, session.QueuedByHuman, "Start")

	next := func(run, actor, typ string, data any) session.Record {
		recs, _, _ := mustSeal(t, "ses_1", b.tail, b.now, draft(t, run, actor, typ, data))
		return recs[0]
	}

	before := b.live
	before = roundTrip(t, before)
	cases := map[string]session.Record{
		"claim of another run":        next("run_9", "kaddie-sessions", "run_claimed", session.RunClaimed{Attempt: 1, LeaseSeconds: 60}),
		"second run while one active": next("run_2", "kaddie-sessions", "run_queued", session.RunQueued{Attempt: 1, QueuedBy: session.QueuedByHuman, Reason: "Message"}),
		"requeue of unknown run":      next("run_9", "kaddie-sessions", "run_queued", session.RunQueued{Attempt: 2, QueuedBy: session.QueuedByHuman, Reason: "LeaseLost"}),
		"bad reason":                  next("run_1", "kaddie-agent", "run_ended", session.RunEnded{Outcome: session.OutcomeFailed, Reason: "bad reason!", Attempt: 1}),
		"bad outcome":                 next("run_1", "kaddie-agent", "run_ended", session.RunEnded{Outcome: "Expired", Reason: "X", Attempt: 1}),
		"negative wait":               next("run_1", "kaddie-agent", "run_ended", session.RunEnded{Outcome: session.OutcomeCompleted, Reason: session.ReasonWaiting, Attempt: 1, WaitSeconds: -1}),
		"wait over the limit":         next("run_1", "kaddie-agent", "run_ended", session.RunEnded{Outcome: session.OutcomeCompleted, Reason: session.ReasonWaiting, Attempt: 1, WaitSeconds: session.MaxWaitSeconds + 1}),
		"wait after a failure":        next("run_1", "kaddie-agent", "run_ended", session.RunEnded{Outcome: session.OutcomeFailed, Reason: session.ReasonWaiting, Attempt: 1, WaitSeconds: 60}),
		"run_ended without run":       next("", "kaddie-agent", "run_ended", session.RunEnded{Outcome: session.OutcomeFailed, Reason: "X", Attempt: 1}),
		"second session_started":      next("", "human:ann", "session_started", session.SessionStarted{Source: session.SourceHuman, RequestedBy: "ann"}),
		"malformed tool_call":         next("run_1", "kaddie-agent", "tool_call", map[string]any{"namespaces": "a"}),
		"malformed signal object":     next("", "trigger:t", "signal", map[string]any{"object": map[string]any{"kind": "Pod"}}),
		"message with bad data":       next("", "human:ann", "message", map[string]any{"text": 5}),
	}
	for name, r := range cases {
		err := b.live.Apply(r, 100)
		if !errors.Is(err, session.ErrInvalidRecord) {
			t.Errorf("%s: err = %v, want ErrInvalidRecord", name, err)
		}
	}
	if diff := cmp.Diff(before, b.live); diff != "" {
		t.Fatalf("refused records changed the summary:\n%s", diff)
	}

	skipped := next("", "human:ann", "message", session.Message{Text: "x"})
	skipped.Seq++
	if err := b.live.Apply(skipped, 1); !errors.Is(err, session.ErrIntegrity) {
		t.Errorf("seq gap: %v", err)
	}
	wrongSession := next("", "human:ann", "message", session.Message{Text: "x"})
	wrongSession.Session = "ses_2"
	if err := b.live.Apply(wrongSession, 1); !errors.Is(err, session.ErrIntegrity) {
		t.Errorf("session mismatch: %v", err)
	}
	wrongPrev := next("", "human:ann", "message", session.Message{Text: "x"})
	wrongPrev.Prev = "sha256:0"
	if err := b.live.Apply(wrongPrev, 1); !errors.Is(err, session.ErrIntegrity) {
		t.Errorf("prev mismatch: %v", err)
	}
}

func TestRebuildErrors(t *testing.T) {
	if _, err := session.Rebuild("ses_1", nil); !errors.Is(err, session.ErrInvalidRecord) {
		t.Errorf("empty: %v", err)
	}
	b := newBuilder(t, "ses_1")
	b.humanStart("ann", "hi")
	if _, err := session.Rebuild("ses_other", b.lines); !errors.Is(err, session.ErrIntegrity) {
		t.Errorf("wrong session: %v", err)
	}
	if _, err := session.Rebuild("ses_1", b.lines[1:]); !errors.Is(err, session.ErrIntegrity) {
		t.Errorf("missing first record: %v", err)
	}

	_, lines, _ := mustSeal(t, "ses_x", session.Tail{}, t0, draft(t, "", "human:ann", "message", session.Message{Text: "hi"}))
	if _, err := session.Rebuild("ses_x", lines); !errors.Is(err, session.ErrInvalidRecord) {
		t.Errorf("session not starting with session_started: %v", err)
	}
}

func TestSummaryZeroValueStartsFromSessionStarted(t *testing.T) {
	b := newBuilder(t, "ses_1")
	b.humanStart("ann", "hi")
	b.queue("run_1", 1, session.QueuedByTrigger, "Signal")

	var s session.Summary
	for i, l := range b.lines {
		if err := s.Apply(b.records[i], len(l)); err != nil {
			t.Fatalf("seq %d: %v", i+1, err)
		}
	}
	if diff := cmp.Diff(b.rebuilt(), s); diff != "" {
		t.Fatalf("zero-value fold differs:\n%s", diff)
	}
}

func TestHT39_AWaitIsPendingUntilTheNextRunIsQueued(t *testing.T) {
	b := newBuilder(t, "ses_1")
	b.humanStart("ann", "is the rollout done?")
	b.queue("run_1", 1, session.QueuedByHuman, session.ReasonStart)
	b.claim("run_1", 1)
	ended := b.add("run_1", "kaddie-agent", "run_ended", session.RunEnded{
		Outcome: session.OutcomeCompleted, Reason: session.ReasonWaiting, Attempt: 1, Summary: "rolling out", WaitSeconds: 300,
	})

	endedAt, err := time.Parse(time.RFC3339Nano, ended.TS)
	if err != nil {
		t.Fatal(err)
	}
	at, ok := b.live.PendingWake()
	if !ok || !at.Equal(endedAt.Add(5*time.Minute)) || !b.live.Unfinished() {
		t.Fatalf("pending wake = %v %v unfinished = %v, want five minutes after %s", at, ok, b.live.Unfinished(), ended.TS)
	}
	if diff := cmp.Diff(b.live, b.rebuilt()); diff != "" {
		t.Fatalf("rebuild differs from the live fold:\n%s", diff)
	}
	if at2, ok := roundTrip(t, b.live).PendingWake(); !ok || !at2.Equal(at) {
		t.Fatalf("the stored summary's wake = %v %v", at2, ok)
	}

	b.queue("run_2", 1, session.QueuedByTrigger, session.ReasonWake)
	if _, ok := b.live.PendingWake(); ok {
		t.Fatal("the wake is still pending with a run queued")
	}
	b.claim("run_2", 1)
	b.end("run_2", session.OutcomeCompleted, "Done", 1)
	if _, ok := b.live.PendingWake(); ok || b.live.Unfinished() {
		t.Fatal("a run that ended without a wait left one pending")
	}
}
