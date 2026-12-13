package server_test

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"

	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal/journaltest"
	"github.com/kaddieorg/kaddie/pkg/sessions/server"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

type readPage struct {
	Records   []session.Record `json:"records"`
	NextSeq   uint64           `json:"nextSeq"`
	More      bool             `json:"more"`
	Integrity string           `json:"integrity"`
}

func (in *instance) read(c *claimed, fromSeq uint64) (resp, readPage) {
	in.t.Helper()
	r := in.do(req{method: "GET", path: fmt.Sprintf("/v1/agent/runs/%s/records?fromSeq=%d", c.RunID, fromSeq), token: agentToken, lease: c.LeaseToken})
	var p readPage
	if r.Status == http.StatusOK {
		r.json(in.t, &p)
	}
	return r, p
}

func (in *instance) end(c *claimed, outcome string) resp {
	in.t.Helper()
	reason := "Done"
	if outcome == "Aborted" {
		reason = "Halted"
	}
	return in.do(req{method: "POST", path: "/v1/agent/runs/" + c.RunID + "/end", token: agentToken, lease: c.LeaseToken,
		body: map[string]any{"outcome": outcome, "reason": reason, "summary": "finished"}})
}

func (in *instance) heartbeat(c *claimed) resp {
	return in.do(req{method: "POST", path: "/v1/agent/runs/" + c.RunID + "/heartbeat", token: agentToken, lease: c.LeaseToken})
}

func TestClaimRun_ReturnsTheRunAndNoContentWhenNothingIsEligible(t *testing.T) {
	in := newEnv(t).newInstance()

	r, c := in.claim("poll-1", 0)
	if r.Status != http.StatusNoContent || c != nil {
		t.Fatalf("empty queue: %d %s", r.Status, r.Body)
	}
	started := time.Now()
	if r, _ := in.claim("poll-2", 1); r.Status != http.StatusNoContent || time.Since(started) < 900*time.Millisecond {
		t.Fatalf("a 1 s wait must end empty after the wait: %d after %v", r.Status, time.Since(started))
	}

	c = in.startAndClaim("hello")
	if c.RunID == "" || c.SessionID == "" || c.LeaseToken == "" || c.Attempt != 1 || c.LeaseSeconds != 60 || c.SessionSource != "Human" || c.QueuedBy != "Human" {
		t.Fatalf("claim = %+v", c)
	}
}

func TestClaimRun_LongPollReturnsWithinASecondOfARunBecomingEligible(t *testing.T) {
	in := newEnv(t).newInstance()
	got := make(chan time.Duration, 1)
	go func() {
		start := time.Now()
		if r, c := in.claim("poll", 30); c == nil {
			t.Errorf("claim: %d %s", r.Status, r.Body)
		}
		got <- time.Since(start)
	}()
	time.Sleep(300 * time.Millisecond)
	enqueued := time.Now()
	if _, err := in.S.StartSession(context.Background(), startInput("hello")); err != nil {
		t.Fatal(err)
	}
	select {
	case <-got:
		if d := time.Since(enqueued); d > time.Second {
			t.Fatalf("claim returned %v after the run became eligible", d)
		}
	case <-time.After(5 * time.Second):
		t.Fatal("claim did not return")
	}
}

func TestClaimRun_RetriedAgentThreadIDReturnsTheSameClaimAndTwoAgentsNeverShareARun(t *testing.T) {
	in := newEnv(t).newInstance()
	for _, text := range []string{"a", "b"} {
		if _, err := in.S.StartSession(context.Background(), startInput(text)); err != nil {
			t.Fatal(err)
		}
	}
	_, first := in.claim("thread-1", 1)
	_, again := in.claim("thread-1", 1)
	_, other := in.claim("thread-2", 1)
	if first == nil || again == nil || other == nil {
		t.Fatal("claims missing")
	}
	if *first != *again {
		t.Fatalf("a retried agentThreadId must return the same claim:\n%+v\n%+v", first, again)
	}
	if first.RunID == other.RunID {
		t.Fatal("two agents were handed the same run")
	}
}

func TestClaimRun_RejectsBadRequests(t *testing.T) {
	in := newEnv(t).newInstance()
	for name, body := range map[string]any{
		"no thread":        map[string]any{"waitSeconds": 0},
		"negative wait":    map[string]any{"agentThreadId": "t", "waitSeconds": -1},
		"wait over 30":     map[string]any{"agentThreadId": "t", "waitSeconds": 31},
		"unknown field":    map[string]any{"agentThreadId": "t", "extra": 1},
		"not an object":    []int{1},
		"thread too large": map[string]any{"agentThreadId": strings.Repeat("x", 200)},
	} {
		r := in.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: body})
		if r.Status != http.StatusBadRequest || r.code(t) != "InvalidArgument" {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	r := in.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, raw: []byte(`{"agentThreadId":"t"} {}`)})
	if r.Status != http.StatusBadRequest {
		t.Errorf("trailing data: %d %s", r.Status, r.Body)
	}
}

func TestHalted_RefusesClaimOnlyAndTheLeaseFencedOperationsStillWork(t *testing.T) {
	in := newEnv(t).newInstance()
	c := in.startAndClaim("hello")
	if _, err := in.S.StartSession(context.Background(), startInput("another")); err != nil {
		t.Fatal(err)
	}
	in.Mode.halted.Store(true)

	if r, _ := in.claim("t-new", 0); r.Status != http.StatusConflict || r.code(t) != "Halted" {
		t.Fatalf("claim in Halted: %d %s", r.Status, r.Body)
	}
	if r := in.heartbeat(c); r.Status != http.StatusOK {
		t.Fatalf("heartbeat in Halted: %d %s", r.Status, r.Body)
	}
	if r := in.appendRecords(c, 1, note("aborting")); r.Status != http.StatusOK {
		t.Fatalf("append in Halted: %d %s", r.Status, r.Body)
	}
	if r, _ := in.read(c, 0); r.Status != http.StatusOK {
		t.Fatalf("read in Halted: %d %s", r.Status, r.Body)
	}
	if r := in.end(c, "Aborted"); r.Status != http.StatusOK {
		t.Fatalf("end in Halted: %d %s", r.Status, r.Body)
	}
}

func TestHeartbeat_MovesToRunningAndReturnsTheExpiry(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	c := in.startAndClaim("hello")
	r := in.heartbeat(c)
	var hb struct {
		LeaseExpiresAt string `json:"leaseExpiresAt"`
	}
	r.json(t, &hb)
	exp, err := time.Parse(time.RFC3339Nano, hb.LeaseExpiresAt)
	if r.Status != http.StatusOK || err != nil || !exp.Equal(e.clock.Now().Add(60*time.Second)) {
		t.Fatalf("heartbeat: %d %s (%v)", r.Status, r.Body, err)
	}
	if !strings.HasSuffix(hb.LeaseExpiresAt, "Z") {
		t.Fatalf("leaseExpiresAt %q is not UTC", hb.LeaseExpiresAt)
	}
}

func TestLeaseFence_WrongOrMissingTokenAndUnknownRun(t *testing.T) {
	in := newEnv(t).newInstance()
	c := in.startAndClaim("hello")
	bad := &claimed{RunID: c.RunID, LeaseToken: "not-the-token"}
	unknown := &claimed{RunID: "run_nope", LeaseToken: c.LeaseToken}

	for name, f := range map[string]func(*claimed) resp{
		"heartbeat": in.heartbeat,
		"append":    func(c *claimed) resp { return in.appendRecords(c, 1, note("x")) },
		"read":      func(c *claimed) resp { r, _ := in.read(c, 0); return r },
		"end":       func(c *claimed) resp { return in.end(c, "Completed") },
	} {
		for who, cc := range map[string]*claimed{"wrong token": bad, "unknown run": unknown} {
			if r := f(cc); r.Status != http.StatusConflict || r.code(t) != "StaleLease" {
				t.Errorf("%s with %s: %d %s", name, who, r.Status, r.Body)
			}
		}
	}
	r := in.do(req{method: "POST", path: "/v1/agent/runs/" + c.RunID + "/heartbeat", token: agentToken})
	if r.Status != http.StatusBadRequest || r.code(t) != "InvalidArgument" {
		t.Errorf("missing token: %d %s", r.Status, r.Body)
	}
}

func TestHT33_ExpiredLeaseIsStaleOnEveryOperationAndNothingSentAfterwardsIsStored(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	c := in.startAndClaim("hello")
	if r := in.appendRecords(c, 1, note("before")); r.Status != http.StatusOK {
		t.Fatalf("append: %d %s", r.Status, r.Body)
	}
	before := len(e.transcript(c.SessionID))

	e.clock.Advance(61 * time.Second)
	in.S.Sweep(context.Background())

	for name, r := range map[string]resp{
		"heartbeat": in.heartbeat(c),
		"append":    in.appendRecords(c, 2, note("after the partition")),
		"end":       in.end(c, "Completed"),
	} {
		if r.Status != http.StatusConflict || r.code(t) != "StaleLease" {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	if r, _ := in.read(c, 0); r.Status != http.StatusConflict || r.code(t) != "StaleLease" {
		t.Errorf("read: %d %s", r.Status, r.Body)
	}
	for _, rec := range e.transcript(c.SessionID)[before:] {
		if strings.Contains(string(rec.Data), "after the partition") {
			t.Fatalf("a record sent after the lease expired was stored: %s", rec.Type)
		}
	}
}

func TestHT33_ReadRunPagesA64MiBSessionCompletelyAndInOrder(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 64 MiB")
	}
	e := newEnv(t)
	in := e.newInstance(func(o *instanceOpts) { o.appendTimeout = 10 * time.Second })
	in.Store.SetCapabilities(sessionstore.Capabilities{MaxLineBytes: 512 << 10, MaxSessionBytes: 64 << 20})

	other := in.startAndClaim("someone else's session")
	if r := in.appendRecords(other, 1, note("other-session-marker")); r.Status != http.StatusOK {
		t.Fatalf("append other: %d %s", r.Status, r.Body)
	}
	c := in.startAndClaim("hello")

	text := strings.Repeat("x", 300<<10)
	var stored uint64 = 4
	for batch := uint64(1); ; batch++ {
		r := in.appendRecords(c, batch, note(text), note(text), note(text), note(text), note(text))
		if r.Status == http.StatusRequestEntityTooLarge {
			if r.code(t) != "SessionTooLarge" {
				t.Fatalf("code %s", r.Body)
			}
			break
		}
		if r.Status != http.StatusOK {
			t.Fatalf("append %d: %d %s", batch, r.Status, r.Body)
		}
		var res struct{ FirstSeq, LastSeq uint64 }
		r.json(t, &res)
		if res.FirstSeq != stored+1 {
			t.Fatalf("batch %d starts at seq %d, want %d", batch, res.FirstSeq, stored+1)
		}
		stored = res.LastSeq
	}
	if stored < 190 {
		t.Fatalf("only %d records stored before the limit", stored)
	}

	var (
		got      []session.Record
		fromSeq  uint64
		pages    int
		maxBytes int
	)
	for {
		r, p := in.read(c, fromSeq)
		if r.Status != http.StatusOK {
			t.Fatalf("read from %d: %d %s", fromSeq, r.Status, r.Body)
		}
		pages++
		if len(p.Records) == 0 {
			t.Fatalf("page %d is empty", pages)
		}
		size := 0
		for _, rec := range p.Records {
			b, _ := json.Marshal(rec)
			size += len(b)
		}
		maxBytes = max(maxBytes, size)
		got = append(got, p.Records...)
		if p.NextSeq != p.Records[len(p.Records)-1].Seq {
			t.Fatalf("nextSeq %d after record %d", p.NextSeq, p.Records[len(p.Records)-1].Seq)
		}
		if p.Integrity != "Ok" {
			t.Fatalf("integrity %q", p.Integrity)
		}
		fromSeq = p.NextSeq
		if !p.More {
			break
		}
	}
	if uint64(len(got)) != stored {
		t.Fatalf("read %d records of %d", len(got), stored)
	}
	for i, rec := range got {
		if rec.Seq != uint64(i+1) || rec.Session != c.SessionID {
			t.Fatalf("record %d is seq %d of session %s", i, rec.Seq, rec.Session)
		}
		if strings.Contains(string(rec.Data), "other-session-marker") {
			t.Fatal("ReadRun returned a record of another session")
		}
	}
	if pages < 60 {
		t.Fatalf("a 64 MiB session came in %d pages", pages)
	}
	t.Logf("%d records, %d pages, largest page %d bytes", len(got), pages, maxBytes)
}

func TestReadRun_FromSeqIsExclusive(t *testing.T) {
	in := newEnv(t).newInstance()
	c := in.startAndClaim("hello")
	in.appendRecords(c, 1, note("a"), note("b"))

	_, all := in.read(c, 0)
	if len(all.Records) < 5 || all.Records[0].Seq != 1 || all.More {
		t.Fatalf("fromSeq=0: %d records, first %d", len(all.Records), all.Records[0].Seq)
	}
	last := all.Records[len(all.Records)-1].Seq
	_, tail := in.read(c, last-1)
	if len(tail.Records) != 1 || tail.Records[0].Seq != last {
		t.Fatalf("fromSeq=%d returned %d records", last-1, len(tail.Records))
	}
	_, none := in.read(c, last)
	if len(none.Records) != 0 || none.NextSeq != last || none.More {
		t.Fatalf("past the end: %+v", none)
	}
	r := in.do(req{method: "GET", path: "/v1/agent/runs/" + c.RunID + "/records?fromSeq=-3", token: agentToken, lease: c.LeaseToken})
	if r.Status != http.StatusBadRequest {
		t.Fatalf("negative fromSeq: %d", r.Status)
	}
	var raw struct {
		Records []json.RawMessage `json:"records"`
	}
	r = in.do(req{method: "GET", path: "/v1/agent/runs/" + c.RunID + "/records", token: agentToken, lease: c.LeaseToken})
	r.json(t, &raw)
	if !bytes.Contains(raw.Records[0], []byte(`"type":"session_started"`)) {
		t.Fatalf("records are not the stored lines: %s", raw.Records[0])
	}
}

func TestHS8_AppendRetriedWithTheSameBatchSeqIsStoredOnce(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	c := in.startAndClaim("hello")
	base := len(e.transcript(c.SessionID))

	first := in.appendRecords(c, 1, note("one"), note("two"))
	retry := in.appendRecords(c, 1, note("one"), note("two"))
	if first.Status != http.StatusOK || retry.Status != http.StatusOK || !bytes.Equal(first.Body, retry.Body) {
		t.Fatalf("first %d %s, retry %d %s", first.Status, first.Body, retry.Status, retry.Body)
	}
	if n := len(e.transcript(c.SessionID)) - base; n != 2 {
		t.Fatalf("%d records stored for a batch sent twice, want 2", n)
	}
	if r := in.appendRecords(c, 2, note("three")); r.Status != http.StatusOK {
		t.Fatalf("batch 2: %d %s", r.Status, r.Body)
	}
	if r := in.appendRecords(c, 4, note("skipped")); r.Status != http.StatusBadRequest || r.code(t) != "InvalidArgument" {
		t.Fatalf("batchSeq 4 after 2: %d %s", r.Status, r.Body)
	}
	if r := in.appendRecords(c, 0, note("zero")); r.Status != http.StatusBadRequest {
		t.Fatalf("batchSeq 0: %d %s", r.Status, r.Body)
	}
}

func TestAppend_RejectsBadRecordsAndOversizeBodies(t *testing.T) {
	in := newEnv(t).newInstance()
	c := in.startAndClaim("hello")
	path := "/v1/agent/runs/" + c.RunID + "/records"
	post := func(raw string) resp {
		return in.do(req{method: "POST", path: path, token: agentToken, lease: c.LeaseToken, raw: []byte(raw)})
	}

	for name, body := range map[string]string{
		"reserved type":   `{"batchSeq":1,"records":[{"type":"message","data":{}}]}`,
		"bad type":        `{"batchSeq":1,"records":[{"type":"Bad Type","data":{}}]}`,
		"data not object": `{"batchSeq":1,"records":[{"type":"llm_turn","data":[1]}]}`,
		"missing data":    `{"batchSeq":1,"records":[{"type":"llm_turn"}]}`,
	} {
		if r := post(body); r.Status != http.StatusUnprocessableEntity || r.code(t) != "InvalidRecord" {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	for name, body := range map[string]string{
		"no records":    `{"batchSeq":1,"records":[]}`,
		"unknown field": `{"batchSeq":1,"records":[{"type":"llm_turn","data":{}}],"x":1}`,
		"not json":      `nope`,
	} {
		if r := post(body); r.Status != http.StatusBadRequest {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	big := `{"batchSeq":1,"records":[{"type":"llm_turn","data":{"text":"` + strings.Repeat("x", 2<<20) + `"}}]}`
	if r := post(big); r.Status != http.StatusRequestEntityTooLarge || r.code(t) != "TooLarge" {
		t.Errorf("2 MiB+ body: %d %s", r.Status, r.Body[:min(len(r.Body), 200)])
	}
	if r := post(`{"batchSeq":1,"records":[{"type":"llm_turn","data":{"ok":true}}]}`); r.Status != http.StatusOK {
		t.Errorf("a refused request must not use up batchSeq 1: %d %s", r.Status, r.Body)
	}
}

func TestEndRun_RepeatedWithTheSameOutcomeSucceedsAndDifferentOneIsStale(t *testing.T) {
	in := newEnv(t).newInstance()
	c := in.startAndClaim("hello")
	if r := in.end(c, "Completed"); r.Status != http.StatusOK {
		t.Fatalf("end: %d %s", r.Status, r.Body)
	}
	if r := in.end(c, "Completed"); r.Status != http.StatusOK {
		t.Fatalf("repeated end: %d %s", r.Status, r.Body)
	}
	if r := in.end(c, "Failed"); r.Status != http.StatusConflict {
		t.Fatalf("end with another outcome: %d %s", r.Status, r.Body)
	}
	if r := in.end(&claimed{RunID: c.RunID, LeaseToken: c.LeaseToken}, "Bogus"); r.Status != http.StatusBadRequest && r.Status != http.StatusConflict {
		t.Fatalf("bogus outcome: %d %s", r.Status, r.Body)
	}
}

func TestAPI_AuthenticationAndCallerClass(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	c := in.startAndClaim("hello")
	path := "/v1/agent/runs/" + c.RunID + "/heartbeat"

	if r := in.do(req{method: "POST", path: path, lease: c.LeaseToken}); r.Status != http.StatusUnauthorized || r.code(t) != "Unauthenticated" {
		t.Errorf("no credential: %d %s", r.Status, r.Body)
	}
	if r := in.do(req{method: "POST", path: path, token: "unknown", lease: c.LeaseToken}); r.Status != http.StatusUnauthorized {
		t.Errorf("unknown token: %d %s", r.Status, r.Body)
	}
	if r := in.do(req{method: "POST", path: path, token: uiToken, lease: c.LeaseToken}); r.Status != http.StatusForbidden || r.code(t) != "Forbidden" {
		t.Errorf("kaddie-ui on an agent route: %d %s", r.Status, r.Body)
	}
	e.review.Err = fmt.Errorf("apiserver down")
	if r := in.do(req{method: "POST", path: path, token: "fresh-token", lease: c.LeaseToken}); r.Status != http.StatusServiceUnavailable || r.code(t) != "AuthorizerUnavailable" {
		t.Errorf("TokenReview failing: %d %s", r.Status, r.Body)
	}
}

func TestErrorEnvelope_ShapeAndRetryableFlag(t *testing.T) {
	in := newEnv(t).newInstance(func(o *instanceOpts) { o.phase = server.PhaseStandby })
	r := in.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: map[string]any{"agentThreadId": "t"}})
	var body struct {
		Error struct {
			Code      string `json:"code"`
			Message   string `json:"message"`
			Retryable bool   `json:"retryable"`
		} `json:"error"`
	}
	r.json(t, &body)
	if r.Status != 503 || body.Error.Code != "NotLeader" || !body.Error.Retryable || body.Error.Message == "" || r.Header.Get("Retry-After") != "1" {
		t.Fatalf("%d %s retry-after %q", r.Status, r.Body, r.Header.Get("Retry-After"))
	}
	if ct := r.Header.Get("Content-Type"); ct != "application/json" {
		t.Fatalf("content type %q", ct)
	}
}

func TestLifecycleGate_PhasesAnswerPerSessionStoreSection3And13(t *testing.T) {
	in := newEnv(t).newInstance()
	c := in.startAndClaim("hello")
	claimBody := map[string]any{"agentThreadId": "t-gate"}

	for _, tc := range []struct {
		phase server.Phase
		code  string
	}{{server.PhaseStandby, "NotLeader"}, {server.PhaseRebuilding, "NotReady"}, {server.PhaseStopped, "NotLeader"}} {
		in.Life.Set(tc.phase)
		for name, r := range map[string]resp{
			"claim":     in.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: claimBody}),
			"heartbeat": in.heartbeat(c),
			"read":      func() resp { r, _ := in.read(c, 0); return r }(),
		} {
			if r.Status != http.StatusServiceUnavailable || r.code(t) != tc.code {
				t.Errorf("%v %s: %d %s", tc.phase, name, r.Status, r.Body)
			}
		}
	}
}

func TestLifecycleGate_DrainingEndsPendingClaimsRefusesWritesAndKeepsReads(t *testing.T) {
	in := newEnv(t).newInstance()
	c := in.startAndClaim("hello")

	pending := make(chan resp, 1)
	go func() {
		pending <- in.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: map[string]any{"agentThreadId": "poll", "waitSeconds": 30}})
	}()
	time.Sleep(300 * time.Millisecond)
	in.Life.Set(server.PhaseDraining)
	select {
	case r := <-pending:
		if r.Status != http.StatusNoContent {
			t.Fatalf("a pending claim must end empty: %d %s", r.Status, r.Body)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("pending claim did not return")
	}

	for name, r := range map[string]resp{
		"new claim": in.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: map[string]any{"agentThreadId": "late"}}),
		"append":    in.appendRecords(c, 1, note("x")),
		"heartbeat": in.heartbeat(c),
		"end":       in.end(c, "Completed"),
	} {
		if r.Status != http.StatusServiceUnavailable || r.code(t) != "NotLeader" {
			t.Errorf("%s while draining: %d %s", name, r.Status, r.Body)
		}
	}
	if r, p := in.read(c, 0); r.Status != http.StatusOK || len(p.Records) == 0 {
		t.Fatalf("reads continue while draining: %d %s", r.Status, r.Body)
	}
}

func TestTriggerRoutes_AreNotFoundBeforeAnyOtherProcessing(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance(func(o *instanceOpts) { o.phase = server.PhaseStandby })
	paths := []string{
		"/v1/triggers/anything", "/v1/internal/anything", "/v1/internal/", "/v1/triggers/x/fire",
		"/v1/agent/../internal/x", "/v1/sessions/../triggers/x", "/v1/triggers",
	}
	n := 0
	for _, p := range paths {
		for _, method := range []string{"GET", "POST", "PUT", "DELETE"} {
			for _, token := range []string{"", "garbage", agentToken, uiToken} {
				r := in.do(req{method: method, path: p, token: token, raw: []byte(`{"not":"read"}`)})
				if r.Status != http.StatusNotFound || r.code(t) != "NotFound" {
					t.Fatalf("%s %s token %q: %d %s", method, p, token, r.Status, r.Body)
				}
				n++
			}
		}
	}
	if calls := e.review.Calls(); len(calls) != 0 {
		t.Fatalf("%d TokenReviews were made for trigger routes", len(calls))
	}
	if got := testutil.ToFloat64(in.Authn.Auth.WithLabelValues(authn.MethodTrigger, authn.OutcomeRejected)); int(got) != n {
		t.Fatalf("auth_total{method=trigger} = %v, want %d", got, n)
	}
	if ev := in.Logs.events(); len(ev) == 0 || ev[0]["event"] != "auth.rejected" || ev[0]["method"] != "trigger" {
		t.Fatalf("no auth.rejected audit event for a trigger route: %v", ev)
	}
}

func TestStoreAppendTimeout_AnswersStoreUnavailableAndTheRetrySucceedsExactlyOnce(t *testing.T) {
	for name, fault := range map[string]journaltest.Fault{
		"lines landed, response lost": journaltest.DropAfterWrite,
		"lines never landed":          journaltest.Hang,
	} {
		t.Run(name, func(t *testing.T) {
			e := newEnv(t)
			in := e.newInstance(func(o *instanceOpts) { o.appendTimeout = 150 * time.Millisecond })
			c := in.startAndClaim("hello")
			base := len(e.transcript(c.SessionID))

			in.Store.FailAppends(fault, 1)
			r := in.appendRecords(c, 1, note("one"), note("two"))
			if r.Status != http.StatusServiceUnavailable || r.code(t) != "StoreUnavailable" {
				t.Fatalf("timeout: %d %s", r.Status, r.Body)
			}
			var env struct {
				Error struct{ Retryable bool }
			}
			r.json(t, &env)
			if !env.Error.Retryable {
				t.Fatal("StoreUnavailable must be retryable")
			}
			retry := in.appendRecords(c, 1, note("one"), note("two"))
			if retry.Status != http.StatusOK {
				t.Fatalf("retry: %d %s", retry.Status, retry.Body)
			}
			if n := len(e.transcript(c.SessionID)) - base; n != 2 {
				t.Fatalf("%d records stored after the retry, want exactly 2", n)
			}
			if r := in.appendRecords(c, 2, note("three")); r.Status != http.StatusOK {
				t.Fatalf("next batch: %d %s", r.Status, r.Body)
			}
		})
	}
}

func TestAudit_EventsCarryIdentifiersAndNeverContent(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	secret := "SECRET-CONTENT-7f3a"
	if _, err := in.S.StartSession(context.Background(), startInput(secret)); err != nil {
		t.Fatal(err)
	}
	_, c := in.claim("t-audit", 1)
	in.appendRecords(c, 1, note(secret))
	in.do(req{method: "POST", path: "/v1/agent/runs/" + c.RunID + "/heartbeat", token: "bad-bearer-value", lease: c.LeaseToken})
	in.do(req{method: "POST", path: "/v1/agent/runs/" + c.RunID + "/end", token: agentToken, lease: c.LeaseToken,
		body: map[string]any{"outcome": "Completed", "reason": "Done", "summary": secret}})

	seen := map[string]map[string]any{}
	for _, ev := range in.Logs.events() {
		seen[ev["event"].(string)] = ev
	}
	for _, want := range []string{"run.claimed", "run.ended", "auth.rejected"} {
		if seen[want] == nil {
			t.Errorf("missing audit event %s (have %v)", want, keys(seen))
		}
	}
	if ev := seen["run.claimed"]; ev["runId"] != c.RunID || ev["sessionId"] != c.SessionID || ev["attempt"] != float64(1) {
		t.Errorf("run.claimed = %v", ev)
	}
	if ev := seen["run.ended"]; ev["outcome"] != "Completed" || ev["reason"] != "Done" {
		t.Errorf("run.ended = %v", ev)
	}
	logs := in.Logs.String()
	for what, needle := range map[string]string{"record content": secret, "lease token": c.LeaseToken, "bearer token": "bad-bearer-value", "agent bearer": agentToken} {
		if strings.Contains(logs, needle) {
			t.Errorf("the log contains the %s", what)
		}
	}
}

func TestProbes_LivezReadyzAndMetrics(t *testing.T) {
	in := newEnv(t).newInstance()
	probes := in.probes()
	get := func(path string) int {
		rec := doProbe(probes, path)
		return rec
	}
	if get("/livez") != 200 || get("/readyz") != 200 {
		t.Fatal("a serving leader must be live and ready")
	}
	in.Life.Set(server.PhaseRebuilding)
	if get("/livez") != 200 || get("/readyz") != 503 {
		t.Fatal("a rebuilding leader is live and not ready")
	}
	in.Life.Set(server.PhaseStandby)
	if get("/readyz") != 503 {
		t.Fatal("a standby that has not seen the Lease is not ready")
	}
	in.Life.SetLeaseObserved()
	if get("/readyz") != 200 {
		t.Fatal("a standby that has seen the Lease is ready")
	}
	in.Life.Set(server.PhaseServing)
	in.Life.SetShuttingDown()
	if get("/readyz") != 503 || get("/livez") != 200 {
		t.Fatal("shutdown fails readyz and leaves livez")
	}
	if get("/metrics") != 200 {
		t.Fatal("metrics")
	}
}
