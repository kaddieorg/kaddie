package server_test

import (
	"context"
	"encoding/json"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	authzv1 "k8s.io/api/authorization/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal/journaltest"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

const maxText = 16 << 10

type hwRBAC struct {
	verbs map[string][]string
	logs  map[string][]string
}

func (g hwRBAC) decide(s authzv1.SubjectAccessReviewSpec) (bool, error) {
	a := s.ResourceAttributes
	switch {
	case a == nil:
		return false, nil
	case a.Resource == "sresessions" && a.Group == "kaddie.org":
		return slices.Contains(g.verbs[s.User], a.Verb), nil
	case a.Resource == "pods" && a.Subresource == "log" && a.Verb == "get":
		return slices.Contains(g.logs[s.User], a.Namespace), nil
	}
	return false, nil
}

func (e *env) grant(g hwRBAC) { e.access.Decide = g.decide }

var allVerbs = []string{"create", "get", "list", "delete"}

func (in *instance) hw(user, method, path string, body any) resp {
	in.t.Helper()
	a, err := authn.EncodeAssertion(authn.Identity{Username: user, UID: "uid-" + user})
	if err != nil {
		in.t.Fatal(err)
	}
	return in.do(req{method: method, path: path, token: uiToken, body: body, headers: map[string]string{authn.AssertionHeader: a}})
}

type hwStarted struct {
	SessionID string `json:"sessionId"`
	RunID     string `json:"runId"`
	Seq       uint64 `json:"seq"`
}

type hwPosted struct {
	Seq             uint64 `json:"seq"`
	RunQueued       bool   `json:"runQueued"`
	FollowUpPending bool   `json:"followUpPending"`
}

func (in *instance) hwStart(user, text string) hwStarted {
	in.t.Helper()
	r := in.hw(user, "POST", "/v1/sessions", map[string]any{"message": text})
	if r.Status != http.StatusCreated {
		in.t.Fatalf("start as %s: %d %s", user, r.Status, r.Body)
	}
	var s hwStarted
	r.json(in.t, &s)
	return s
}

func (in *instance) sessionCount() int { return len(in.J.Snapshot()) }

func wantCode(t *testing.T, what string, r resp, status int, code string) {
	t.Helper()
	if r.Status != status || r.code(t) != code {
		t.Fatalf("%s: %d %s, want %d %s", what, r.Status, r.Body, status, code)
	}
}

func TestStartSession_ReturnsTheSessionRunAndFirstInputSeq(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()

	s := in.hwStart("ann", "why is checkout slow?")
	if !strings.HasPrefix(s.SessionID, "ses_") || !strings.HasPrefix(s.RunID, "run_") || s.Seq != 2 {
		t.Fatalf("response %+v", s)
	}
	recs := e.transcript(s.SessionID)
	var types []string
	for _, r := range recs {
		types = append(types, r.Type)
	}
	if !slices.Equal(types, []string{"session_started", "message", "run_queued"}) {
		t.Fatalf("records %v", types)
	}
	for _, r := range recs[:2] {
		if r.Actor != "human:ann" {
			t.Errorf("record %s actor %q", r.Type, r.Actor)
		}
	}
	sum := in.J.Snapshot()[0]
	if sum.RequestedBy != "ann" || sum.Source != session.SourceHuman || sum.Title != "why is checkout slow?" {
		t.Errorf("summary %+v", sum)
	}
}

func TestStartSession_TitleIsTheFirst120RunesAndTheBodyNamesNoRequester(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()

	long := strings.Repeat("é", 200)
	s := in.hwStart("ann", long)
	if got := in.J.Snapshot()[0]; got.ID != s.SessionID || got.Title != session.MessageTitle(long) {
		t.Fatalf("title %q", got.Title)
	}
	for _, field := range []string{"requestedBy", "actor", "user"} {
		r := in.hw("ann", "POST", "/v1/sessions", map[string]any{"message": "hi", field: "mallory"})
		wantCode(t, "body field "+field, r, http.StatusBadRequest, "InvalidArgument")
	}
	if in.sessionCount() != 1 {
		t.Fatalf("a refused body created a session: %d", in.sessionCount())
	}
	r := in.hw("ann", "POST", "/v1/sessions", map[string]any{"message": ""})
	wantCode(t, "empty message", r, http.StatusBadRequest, "InvalidArgument")
}

func TestHT12_ServerPart_SessionVerbsGateTheHumanWrites(t *testing.T) {
	e := newEnv(t)
	e.grant(hwRBAC{verbs: map[string][]string{
		"viewer":   {"get", "list"},
		"starter":  {"create"},
		"deleter":  {"delete"},
		"operator": allVerbs,
	}})
	in := e.newInstance()
	victim := in.hwStart("operator", "to delete")

	for _, user := range []string{"viewer", "deleter", "nobody"} {
		wantCode(t, user+" start", in.hw(user, "POST", "/v1/sessions", map[string]any{"message": "x"}), http.StatusForbidden, "Forbidden")
		wantCode(t, user+" post", in.hw(user, "POST", "/v1/sessions/"+victim.SessionID+"/messages", map[string]any{"text": "x"}), http.StatusForbidden, "Forbidden")
	}
	for _, user := range []string{"viewer", "starter", "nobody"} {
		wantCode(t, user+" delete", in.hw(user, "DELETE", "/v1/sessions/"+victim.SessionID, nil), http.StatusForbidden, "Forbidden")
	}
	if in.sessionCount() != 1 || len(e.transcript(victim.SessionID)) != 3 {
		t.Fatal("a denied request changed the store")
	}

	started := in.hwStart("starter", "from a starter")
	if r := in.hw("starter", "POST", "/v1/sessions/"+started.SessionID+"/messages", map[string]any{"text": "more"}); r.Status != http.StatusAccepted {
		t.Fatalf("starter post: %d %s", r.Status, r.Body)
	}
	if r := in.hw("deleter", "DELETE", "/v1/sessions/"+started.SessionID, nil); r.Status != http.StatusNoContent {
		t.Fatalf("deleter delete: %d %s", r.Status, r.Body)
	}

	op := in.hwStart("operator", "from an operator")
	if r := in.hw("operator", "POST", "/v1/sessions/"+op.SessionID+"/messages", map[string]any{"text": "more"}); r.Status != http.StatusAccepted {
		t.Fatalf("operator post: %d %s", r.Status, r.Body)
	}
	if r := in.hw("operator", "DELETE", "/v1/sessions/"+op.SessionID, nil); r.Status != http.StatusNoContent {
		t.Fatalf("operator delete: %d %s", r.Status, r.Body)
	}

	denied := 0
	for _, ev := range in.Logs.events() {
		if ev["event"] == "access.denied" && ev["reason"] == "sar_denied" {
			denied++
		}
	}
	if denied != 6+3 {
		t.Errorf("%d access.denied events for the 9 SAR denials", denied)
	}
}

func TestHT12_ServerPart_PostMessageOnASessionTheUserCannotReadIsVisibilityDenied(t *testing.T) {
	e := newEnv(t)
	e.grant(hwRBAC{
		verbs: map[string][]string{"ann": {"create"}, "bob": {"create"}, "cy": {"create"}},
		logs:  map[string][]string{"ann": {"prod", "dev"}, "bob": {"dev"}},
	})
	in := e.newInstance()
	s := in.hwStart("ann", "look at prod")
	_, c := in.claim("t1", 1)
	if r := in.appendRecords(c, 1, map[string]any{"type": "tool_call", "data": map[string]any{"namespaces": []string{"prod", "dev"}, "clusterWide": false}}); r.Status != http.StatusOK {
		t.Fatalf("append: %d %s", r.Status, r.Body)
	}
	waitUntil(t, "the summary to show the namespaces", func() bool {
		return slices.Equal(in.J.Snapshot()[0].Namespaces, []string{"dev", "prod"})
	})
	before := len(e.transcript(s.SessionID))
	path := "/v1/sessions/" + s.SessionID + "/messages"

	for _, user := range []string{"bob", "cy"} {
		wantCode(t, user+" post", in.hw(user, "POST", path, map[string]any{"text": "me too"}), http.StatusForbidden, "VisibilityDenied")
	}
	if got := len(e.transcript(s.SessionID)); got != before {
		t.Fatalf("a denied post stored records: %d -> %d", before, got)
	}
	if r := in.hw("ann", "POST", path, map[string]any{"text": "mine"}); r.Status != http.StatusAccepted {
		t.Fatalf("ann post: %d %s", r.Status, r.Body)
	}

	var visibility int
	for _, ev := range in.Logs.events() {
		if ev["event"] == "access.denied" && ev["reason"] == "pods_log_denied" && ev["sessionId"] == s.SessionID {
			visibility++
		}
	}
	if visibility != 2 {
		t.Errorf("%d visibility access.denied events, want 2", visibility)
	}
	wantCode(t, "post to an unknown session", in.hw("ann", "POST", "/v1/sessions/ses_nope/messages", map[string]any{"text": "x"}), http.StatusNotFound, "NotFound")
}

func TestPostMessage_RunQueuedFollowUpPendingAndDedupe(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	s := in.hwStart("ann", "first")
	post := func(text, crid string) (resp, hwPosted) {
		in.t.Helper()
		body := map[string]any{"text": text}
		if crid != "" {
			body["clientRequestId"] = crid
		}
		r := in.hw("ann", "POST", "/v1/sessions/"+s.SessionID+"/messages", body)
		var p hwPosted
		if r.Status == http.StatusAccepted {
			r.json(t, &p)
		}
		return r, p
	}

	if r, p := post("while queued", ""); r.Status != 202 || p.RunQueued || p.FollowUpPending || p.Seq != 4 {
		t.Fatalf("post to a queued run: %d %s", r.Status, r.Body)
	}
	_, c := in.claim("t1", 1)
	r1, p1 := post("while running", "crid-1")
	if r1.Status != 202 || p1.RunQueued || !p1.FollowUpPending {
		t.Fatalf("post to a claimed run: %d %s", r1.Status, r1.Body)
	}
	r2, p2 := post("while running", "crid-1")
	if r2.Status != 202 || p2 != p1 {
		t.Fatalf("retry with the same clientRequestId: %d %s, want the first response %+v", r2.Status, r2.Body, p1)
	}
	if got := countMessages(e.transcript(s.SessionID)); got != 3 {
		t.Fatalf("%d messages stored, want 3: the retried one once", got)
	}

	if r := in.end(c, "Completed"); r.Status != 200 {
		t.Fatalf("end: %d %s", r.Status, r.Body)
	}
	if r, _ := post("after the run", ""); r.Status != 202 {
		t.Fatalf("post after end: %d %s", r.Status, r.Body)
	}
	for _, rec := range e.transcript(s.SessionID) {
		if rec.Type == session.TypeMessage && rec.Actor != "human:ann" {
			t.Errorf("message actor %q", rec.Actor)
		}
	}
	wantCode(t, "unknown field", in.hw("ann", "POST", "/v1/sessions/"+s.SessionID+"/messages", map[string]any{"text": "x", "actor": "human:root"}), http.StatusBadRequest, "InvalidArgument")
}

func TestHS8_StartSessionRetriedWithTheSameClientRequestIDCreatesOneSession(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	body := map[string]any{"message": "once", "clientRequestId": "6f1c3a52-0001-4b6e-9a77-aaaaaaaaaaaa"}

	r1 := in.hw("ann", "POST", "/v1/sessions", body)
	r2 := in.hw("ann", "POST", "/v1/sessions", body)
	var a, b hwStarted
	if r1.Status != 201 || r2.Status != 201 {
		t.Fatalf("%d %s / %d %s", r1.Status, r1.Body, r2.Status, r2.Body)
	}
	r1.json(t, &a)
	r2.json(t, &b)
	if a != b {
		t.Fatalf("retry answered %+v, first answered %+v", b, a)
	}
	if in.sessionCount() != 1 || len(e.transcript(a.SessionID)) != 3 {
		t.Fatalf("%d sessions, %d records", in.sessionCount(), len(e.transcript(a.SessionID)))
	}
}

func TestHS8_StartSessionRetriedAcrossAStoreTimeoutWhoseLinesLandedCreatesOneSession(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance(func(o *instanceOpts) { o.appendTimeout = 300 * time.Millisecond })
	body := map[string]any{"message": "lost response", "clientRequestId": "6f1c3a52-0002-4b6e-9a77-aaaaaaaaaaaa"}

	in.Store.FailAppends(journaltest.DropAfterWrite, 1)
	wantCode(t, "first attempt", in.hw("ann", "POST", "/v1/sessions", body), http.StatusServiceUnavailable, "StoreUnavailable")
	r := in.hw("ann", "POST", "/v1/sessions", body)
	if r.Status != 201 {
		t.Fatalf("retry: %d %s", r.Status, r.Body)
	}
	var s hwStarted
	r.json(t, &s)
	if again := in.hw("ann", "POST", "/v1/sessions", body); again.Status != 201 {
		t.Fatalf("second retry: %d %s", again.Status, again.Body)
	}
	if in.sessionCount() != 1 {
		t.Fatalf("%d sessions after the retried start", in.sessionCount())
	}
	if recs := e.transcript(s.SessionID); len(recs) != 3 || recs[0].Type != "session_started" {
		t.Fatalf("transcript %d records", len(recs))
	}
}

func TestHT25_SessionsWritePart_HaltedAndMissingSREConfigRefuseStartPostAndClaim(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()

	held := a.hwStart("ann", "in flight")
	_, c := a.claim("t-held", 1)
	if c == nil || c.SessionID != held.SessionID {
		t.Fatalf("claim: %+v", c)
	}
	queued := a.hwStart("ann", "still queued")
	startsAndPosts := func() (start, post, claim resp) {
		start = a.hw("ann", "POST", "/v1/sessions", map[string]any{"message": "new"})
		post = a.hw("ann", "POST", "/v1/sessions/"+held.SessionID+"/messages", map[string]any{"text": "more"})
		claim, _ = a.claim("t-new", 0)
		return
	}
	halted := func() bool {
		s, p, c := startsAndPosts()
		return s.Status == 409 && s.code(t) == "Halted" && p.Status == 409 && p.code(t) == "Halted" && c.Status == 409 && c.code(t) == "Halted"
	}
	var batch uint64
	inFlight := func(when string) {
		t.Helper()
		batch++
		if r := a.heartbeat(c); r.Status != 200 {
			t.Fatalf("heartbeat %s: %d %s", when, r.Status, r.Body)
		}
		if r := a.appendRecords(c, batch, note("working "+when)); r.Status != 200 {
			t.Fatalf("append %s: %d %s", when, r.Status, r.Body)
		}
	}

	for _, change := range []struct {
		name   string
		apply  func()
		revert func()
	}{
		{"Halted", func() { e.setMode(v1alpha1.ModeHalted) }, func() { e.setMode(v1alpha1.ModeEnabled) }},
		{"SREConfig deleted", e.deleteSREConfig, e.createSREConfig},
	} {
		t.Run(change.name, func(t *testing.T) {
			changed := time.Now()
			change.apply()
			waitUntil(t, "starts, posts and claims to be refused", halted)
			if d := time.Since(changed); d > 5*time.Second {
				t.Fatalf("took %v", d)
			}
			inFlight("while " + change.name)
			waitUntil(t, "the queued run to be aborted", func() bool {
				recs := e.transcript(queued.SessionID)
				last := recs[len(recs)-1]
				return last.Type == session.TypeRunEnded && strings.Contains(string(last.Data), `"Aborted"`)
			})
			change.revert()
		})
		waitUntil(t, "writes to resume", func() bool {
			return a.hw("ann", "POST", "/v1/sessions/"+held.SessionID+"/messages", map[string]any{"text": "back"}).Status == http.StatusAccepted
		})
	}

	if r := a.end(c, "Aborted"); r.Status != 200 {
		t.Fatalf("EndRun after Halted: %d %s", r.Status, r.Body)
	}
	if r, c2 := a.claim("t-after", 0); c2 != nil && c2.SessionID == queued.SessionID {
		t.Fatalf("returning to Enabled resumed an aborted run: %d %s", r.Status, r.Body)
	}
}

func (e *env) deleteSREConfig() {
	e.t.Helper()
	e.world()
	cfg := &v1alpha1.SREConfig{}
	cfg.Name = "default"
	if err := e.control.Delete(context.Background(), cfg); err != nil {
		e.t.Fatal(err)
	}
}

func (e *env) createSREConfig() {
	e.t.Helper()
	cfg := &v1alpha1.SREConfig{Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeEnabled}}
	cfg.Name = "default"
	if err := e.control.Create(context.Background(), cfg); err != nil {
		e.t.Fatal(err)
	}
}

func TestQuota_TheTwentyFirstStartInAnHourIsQuotaExceededForThatUserOnly(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	for i := range 20 {
		in.hwStart("ann", "start "+strconv.Itoa(i))
	}
	r := in.hw("ann", "POST", "/v1/sessions", map[string]any{"message": "one too many"})
	wantCode(t, "21st start", r, http.StatusTooManyRequests, "QuotaExceeded")
	if secs, err := strconv.Atoi(r.Header.Get("Retry-After")); err != nil || secs < 1 || secs > 3600 {
		t.Errorf("Retry-After %q", r.Header.Get("Retry-After"))
	}
	if in.sessionCount() != 20 {
		t.Errorf("%d sessions, the refused start must create none", in.sessionCount())
	}
	in.hwStart("bob", "bob is unaffected")
	if r := in.hw("ann", "POST", "/v1/sessions/"+in.J.Snapshot()[0].ID+"/messages", map[string]any{"text": "posting is not a start"}); r.Status != 202 {
		t.Errorf("post at the quota: %d %s", r.Status, r.Body)
	}
}

func TestQuota_AStartRetriedAtTheLimitGetsTheFirstResponse(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	for i := range 19 {
		in.hwStart("ann", "start "+strconv.Itoa(i))
	}
	body := map[string]any{"message": "the 20th", "clientRequestId": "6f1c3a52-0003-4b6e-9a77-aaaaaaaaaaaa"}
	first := in.hw("ann", "POST", "/v1/sessions", body)
	if first.Status != http.StatusCreated {
		t.Fatalf("20th start: %d %s", first.Status, first.Body)
	}
	retry := in.hw("ann", "POST", "/v1/sessions", body)
	if retry.Status != http.StatusCreated {
		t.Fatalf("retry at the limit: %d %s, want the first response", retry.Status, retry.Body)
	}
	var a, b hwStarted
	first.json(t, &a)
	retry.json(t, &b)
	if a != b || in.sessionCount() != 20 {
		t.Fatalf("retry answered %+v, first %+v; %d sessions", b, a, in.sessionCount())
	}
	wantCode(t, "a new start", in.hw("ann", "POST", "/v1/sessions", map[string]any{"message": "one too many"}), http.StatusTooManyRequests, "QuotaExceeded")
}

func TestQuota_AFailedStartDoesNotUseTheQuota(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	in.Store.FailAppends(journaltest.FailBeforeWrite, 20)
	for range 20 {
		wantCode(t, "failed start", in.hw("ann", "POST", "/v1/sessions", map[string]any{"message": "x"}), http.StatusServiceUnavailable, "StoreUnavailable")
	}
	in.hwStart("ann", "the store is back")
}

func TestQuota_TheCountSurvivesARestart(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	for i := range 20 {
		a.hwStart("ann", "start "+strconv.Itoa(i))
	}
	a.cancel()
	if err := a.wait(); err != nil {
		t.Fatal(err)
	}

	b := e.startApp()
	b.waitReady()
	wantCode(t, "21st start after the restart", b.hw("ann", "POST", "/v1/sessions", map[string]any{"message": "again"}), http.StatusTooManyRequests, "QuotaExceeded")
	b.hwStart("bob", "bob is unaffected")
	e.clock.Advance(61 * time.Minute)
	b.hwStart("ann", "an hour later")
}

func TestMessageLimit_Exactly16KiBIsAcceptedOneByteMoreIsRefusedAndNothingIsStored(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	exact, over := strings.Repeat("a", maxText), strings.Repeat("a", maxText+1)

	s := in.hwStart("ann", exact)
	if recs := e.transcript(s.SessionID); len(recs) != 3 {
		t.Fatalf("%d records", len(recs))
	}
	path := "/v1/sessions/" + s.SessionID + "/messages"
	if r := in.hw("ann", "POST", path, map[string]any{"text": exact}); r.Status != 202 {
		t.Fatalf("post of exactly 16 KiB: %d %s", r.Status, r.Body)
	}
	for _, rec := range e.transcript(s.SessionID) {
		if rec.Type == session.TypeMessage && !strings.Contains(string(rec.Data), exact) {
			t.Errorf("a message was truncated: %d bytes", len(rec.Data))
		}
	}

	appends, records := in.Store.AppendCalls(), len(e.transcript(s.SessionID))
	wantCode(t, "start with 16 KiB + 1", in.hw("ann", "POST", "/v1/sessions", map[string]any{"message": over}), http.StatusRequestEntityTooLarge, "TooLarge")
	wantCode(t, "post with 16 KiB + 1", in.hw("ann", "POST", path, map[string]any{"text": over}), http.StatusRequestEntityTooLarge, "TooLarge")
	wantCode(t, "body over 64 KiB", in.hw("ann", "POST", path, map[string]any{"text": strings.Repeat("a", 70<<10)}), http.StatusRequestEntityTooLarge, "TooLarge")
	if in.sessionCount() != 1 || in.Store.AppendCalls() != appends || len(e.transcript(s.SessionID)) != records {
		t.Fatal("a refused message reached the store")
	}
	in.hwStart("ann", "the refused starts did not use the quota")
}

func TestSessionDelete_RemovesTheSessionAndForgetsItsRun(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	s := in.hwStart("ann", "doomed")
	_, c := in.claim("t1", 1)

	if r := in.hw("ann", "DELETE", "/v1/sessions/"+s.SessionID, nil); r.Status != http.StatusNoContent || len(r.Body) != 0 {
		t.Fatalf("delete: %d %s", r.Status, r.Body)
	}
	if in.sessionCount() != 0 || len(e.transcript(s.SessionID)) != 0 {
		t.Fatal("the session is still stored")
	}
	if _, err := in.Store.GetSummary(context.Background(), sessionstore.SessionID(s.SessionID)); err == nil {
		t.Fatal("the summary document is still stored")
	}
	wantCode(t, "heartbeat of the deleted session's run", in.heartbeat(c), http.StatusConflict, "StaleLease")
	wantCode(t, "delete again", in.hw("ann", "DELETE", "/v1/sessions/"+s.SessionID, nil), http.StatusNotFound, "NotFound")
	wantCode(t, "post to the deleted session", in.hw("ann", "POST", "/v1/sessions/"+s.SessionID+"/messages", map[string]any{"text": "x"}), http.StatusNotFound, "NotFound")
	if r, c2 := in.claim("t2", 0); c2 != nil {
		t.Fatalf("a deleted session's run was claimable: %d %s", r.Status, r.Body)
	}

	var deleted map[string]any
	for _, ev := range in.Logs.events() {
		if ev["event"] == "session.deleted" {
			deleted = ev
		}
	}
	if deleted["sessionId"] != s.SessionID || deleted["actor"] != "human:ann" || deleted["reason"] != "OperatorDelete" {
		t.Errorf("session.deleted event %v", deleted)
	}
}

func TestSessionDelete_UserStateIDDeletesItsDocumentAndIsIdempotent(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	id := sessionstore.SessionID("usr_" + strings.Repeat("0", 32))
	if err := a.Store.PutSummary(context.Background(), id, []byte(`{"user":"ann"}`)); err != nil {
		t.Fatal(err)
	}
	for range 2 {
		if r := a.hw("ann", "DELETE", "/v1/sessions/"+string(id), nil); r.Status != http.StatusNoContent {
			t.Fatalf("delete usr_: %d %s", r.Status, r.Body)
		}
	}
	if _, err := a.Store.GetSummary(context.Background(), id); err == nil {
		t.Fatal("the user state document is still stored")
	}
	wantCode(t, "malformed usr_ id", a.hw("ann", "DELETE", "/v1/sessions/usr_a.b", nil), http.StatusBadRequest, "InvalidArgument")
}

type immutableStore struct{ sessionstore.Store }

func (immutableStore) Delete(context.Context, sessionstore.SessionID) error {
	return sessionstore.ErrImmutable
}

func TestSessionDelete_AnImmutableDriverBeforeItsRetentionDateIsInvalidStateImmutable(t *testing.T) {
	e := newEnv(t)
	a := e.startApp(func(o *appOpts) {
		o.wrapStore = func(s sessionstore.Store) sessionstore.Store { return immutableStore{s} }
	})
	a.waitReady()
	s := a.hwStart("ann", "locked")

	r := a.hw("ann", "DELETE", "/v1/sessions/"+s.SessionID, nil)
	wantCode(t, "delete on an immutable driver", r, http.StatusConflict, "InvalidState")
	var body struct{ Error struct{ Message string } }
	r.json(t, &body)
	if body.Error.Message != "Immutable" {
		t.Errorf("message %q", body.Error.Message)
	}
	if a.sessionCount() != 1 {
		t.Fatal("the session left the index")
	}
	if _, c := a.claim("t1", 1); c == nil || c.SessionID != s.SessionID {
		t.Fatal("a refused delete took the session's run away")
	}
}

func TestAudit_EventsCarryIdentifiersAndNeverMessageText(t *testing.T) {
	e := newEnv(t)
	e.grant(hwRBAC{verbs: map[string][]string{"ann": allVerbs, "viewer": {"get"}}})
	in := e.newInstance()
	const needle = "NEEDLE-4f9c-the-pod-password-is-hunter2"

	s := in.hwStart("ann", needle+" start")
	in.hw("ann", "POST", "/v1/sessions/"+s.SessionID+"/messages", map[string]any{"text": needle + " post"})
	in.hw("viewer", "POST", "/v1/sessions", map[string]any{"message": needle + " denied"})
	in.hw("ann", "POST", "/v1/sessions", map[string]any{"message": strings.Repeat(needle, 1000)})
	in.hw("ann", "DELETE", "/v1/sessions/"+s.SessionID, nil)

	byEvent := map[string]map[string]any{}
	for _, ev := range in.Logs.events() {
		if strings.Contains(strings.ToLower(string(mustMarshal(t, ev))), "needle") {
			t.Errorf("audit event carries message text: %v", ev)
		}
		byEvent[ev["event"].(string)] = ev
	}
	for _, name := range []string{"session.started", "session.message", "session.deleted", "access.denied"} {
		if byEvent[name] == nil {
			t.Errorf("no %s event", name)
		}
	}
	if ev := byEvent["session.started"]; ev["sessionId"] != s.SessionID || ev["runId"] != s.RunID || ev["actor"] != "human:ann" {
		t.Errorf("session.started %v", ev)
	}
	if ev := byEvent["session.message"]; ev["sessionId"] != s.SessionID || ev["actor"] != "human:ann" || ev["seq"] != float64(4) {
		t.Errorf("session.message %v", ev)
	}
	if strings.Contains(in.Logs.String(), "NEEDLE") {
		t.Errorf("the log carries message text:\n%s", in.Logs.String())
	}
}

func mustMarshal(t *testing.T, v any) []byte {
	t.Helper()
	b, err := json.Marshal(v)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func countMessages(recs []session.Record) int {
	n := 0
	for _, r := range recs {
		if r.Type == session.TypeMessage {
			n++
		}
	}
	return n
}
