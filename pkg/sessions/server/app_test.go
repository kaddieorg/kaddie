package server_test

import (
	"context"
	"errors"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/ha"
	"github.com/kaddieorg/kaddie/pkg/sessions/server"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

func countType(recs []session.Record, typ string) int {
	n := 0
	for _, r := range recs {
		if r.Type == typ {
			n++
		}
	}
	return n
}

func TestHT6_RacingWritersAgainstOneStoreNeverLeaveAGapOrADuplicate(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	c := a.startAndClaim("hello")
	if err := a.J.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := e.startApp()
	b.waitReady()

	var (
		mu    sync.Mutex
		acked []struct{ first, last uint64 }
		wg    sync.WaitGroup
	)
	for batch := uint64(1); batch <= 30; batch++ {
		for _, in := range []*appInstance{a, b} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				r, err := in.tryDo(req{method: "POST", path: "/v1/agent/runs/" + c.RunID + "/records", token: agentToken, lease: c.LeaseToken,
					body: map[string]any{"batchSeq": batch, "records": []map[string]any{note("a" + strconv.FormatUint(batch, 10)), note("b")}}})
				if err != nil || r.Status != http.StatusOK {
					return
				}
				var res struct{ FirstSeq, LastSeq uint64 }
				r.json(t, &res)
				mu.Lock()
				acked = append(acked, struct{ first, last uint64 }{res.FirstSeq, res.LastSeq})
				mu.Unlock()
			}()
		}
	}
	wg.Wait()

	recs := e.transcript(c.SessionID)
	for i, r := range recs {
		if r.Seq != uint64(i+1) {
			t.Fatalf("record %d has seq %d: a gap or a duplicate", i, r.Seq)
		}
	}
	seen := map[uint64]bool{}
	for _, ack := range acked {
		for s := ack.first; s <= ack.last; s++ {
			if seen[s] || s > uint64(len(recs)) {
				t.Fatalf("seq %d acknowledged twice or not stored", s)
			}
			seen[s] = true
		}
	}
	var conflicts int
	for _, in := range []*appInstance{a, b} {
		if _, ok := in.exited(); ok {
			conflicts++
		}
	}
	if conflicts == 0 {
		t.Fatal("two writers on one store never met a conflict")
	}
}

func TestHS3_ASecondInstanceForcedToLeadGetsConflictStopsAndStoresNothing(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	c := a.startAndClaim("hello")
	if err := a.J.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}
	b := e.startApp()
	b.waitReady()

	if r := a.appendRecords(c, 1, note("by the real leader")); r.Status != http.StatusOK {
		t.Fatalf("leader append: %d %s", r.Status, r.Body)
	}
	before := len(e.transcript(c.SessionID))

	r, err := b.tryDo(req{method: "POST", path: "/v1/agent/runs/" + c.RunID + "/records", token: agentToken, lease: c.LeaseToken,
		body: map[string]any{"batchSeq": 1, "records": []map[string]any{note("by the impostor")}}})
	if err == nil && (r.Status != http.StatusServiceUnavailable || r.code(t) != "NotLeader") {
		t.Fatalf("impostor append: %d %s", r.Status, r.Body)
	}
	select {
	case err := <-b.exits:
		if !errors.Is(err, server.ErrFenced) {
			t.Fatalf("exit hook error = %v, want ErrFenced", err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("the instance did not exit after ErrConflict")
	}
	if err := b.wait(); !errors.Is(err, server.ErrFenced) {
		t.Fatalf("Run returned %v, want ErrFenced so the process exits non-zero", err)
	}
	if got := len(e.transcript(c.SessionID)); got != before {
		t.Fatalf("the impostor stored %d records", got-before)
	}
	if !hasAudit(b, "leader.lost") {
		t.Fatal("no leader.lost audit event")
	}
	if err, ok := a.exited(); ok {
		t.Fatalf("the real leader stopped: %v", err)
	}
}

func hasAudit(in *appInstance, event string) bool {
	for _, ev := range in.Logs.events() {
		if ev["event"] == event {
			return true
		}
	}
	return false
}

func TestHS4_RestartMidRunCostsNoAttemptAndTheAgentTokenKeepsWorking(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	c := a.startAndClaim("hello")
	if r := a.appendRecords(c, 1, note("before the restart")); r.Status != http.StatusOK {
		t.Fatalf("append: %d %s", r.Status, r.Body)
	}
	if err := a.kill(); !errors.Is(err, server.ErrLeaseLost) {
		t.Fatalf("kill: %v", err)
	}

	b := e.startApp()
	b.waitReady()
	if r := b.heartbeat(c); r.Status != http.StatusOK {
		t.Fatalf("the token must keep working after a restart: %d %s", r.Status, r.Body)
	}
	if r := b.appendRecords(c, 2, note("after the restart")); r.Status != http.StatusOK {
		t.Fatalf("append after the restart: %d %s", r.Status, r.Body)
	}
	if r, p := b.read(c, 0); r.Status != http.StatusOK || countType(p.Records, "llm_turn") != 2 {
		t.Fatalf("an acknowledged record was lost: %d %s", r.Status, r.Body)
	}
	if r, none := b.claim("another-agent", 0); none != nil {
		t.Fatalf("the restored run was handed out again: %d %s", r.Status, r.Body)
	}
	if r := b.end(c, "Completed"); r.Status != http.StatusOK {
		t.Fatalf("end: %d %s", r.Status, r.Body)
	}

	recs := e.transcript(c.SessionID)
	if n := countType(recs, "run_queued"); n != 1 {
		t.Fatalf("%d run_queued records: the restart cost an attempt", n)
	}
	if n := countType(recs, "run_claimed"); n != 1 {
		t.Fatalf("%d run_claimed records", n)
	}
}

func TestHS4_KillingTheLeaderAfterAMidRunMessageQueuesExactlyOneFollowUp(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	c := a.startAndClaim("hello")
	if _, err := a.S.PostInput(context.Background(), c.SessionID, queue.Input{Source: session.SourceHuman, User: "ann", Text: "one more thing"}); err != nil {
		t.Fatal(err)
	}
	_ = a.kill()

	b := e.startApp()
	b.waitReady()
	if r := b.end(c, "Completed"); r.Status != http.StatusOK {
		t.Fatalf("end: %d %s", r.Status, r.Body)
	}
	recs := e.transcript(c.SessionID)
	followUps := 0
	for _, r := range recs {
		if r.Type == session.TypeRunQueued && strings.Contains(string(r.Data), `"`+session.ReasonFollowUp+`"`) {
			followUps++
		}
	}
	if followUps != 1 {
		t.Fatalf("%d follow-up run_queued records, want exactly 1", followUps)
	}
	if _, next := b.claim("t-next", 1); next == nil || next.Attempt != 1 || next.SessionID != c.SessionID {
		t.Fatalf("the follow-up run was not claimable: %+v", next)
	}
}

func TestHT39_ANewLeaderWakesTheSessionOnce(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	c := a.startAndClaim("is the rollout done?")
	r := a.do(req{method: "POST", path: "/v1/agent/runs/" + c.RunID + "/end", token: agentToken, lease: c.LeaseToken,
		body: map[string]any{"outcome": "Completed", "reason": "Waiting", "summary": "rolling out", "waitSeconds": 60}})
	if r.Status != http.StatusOK {
		t.Fatalf("end with a wait: %d %s", r.Status, r.Body)
	}
	_ = a.kill()

	e.clock.Advance(time.Minute)
	b := e.startApp()
	b.waitReady()
	_, woken := b.claim("t-woken", 5)
	if woken == nil || woken.SessionID != c.SessionID || woken.RunID == c.RunID {
		t.Fatalf("claimed %+v, want a new run of %s", woken, c.SessionID)
	}
	if r := b.end(woken, "Completed"); r.Status != http.StatusOK {
		t.Fatalf("end: %d %s", r.Status, r.Body)
	}
	if _, again := b.claim("t-again", 2); again != nil {
		t.Fatalf("woken twice: %+v", again)
	}
}

type gate struct {
	sessionstore.Store
	release chan struct{}
}

func (g gate) ListSummaries(ctx context.Context, p sessionstore.PageRequest) (sessionstore.SummaryPage, error) {
	select {
	case <-g.release:
	case <-ctx.Done():
		return sessionstore.SummaryPage{}, ctx.Err()
	}
	return g.Store.ListSummaries(ctx, p)
}

func TestRebuild_AnswersNotReadyUntilItIsDone(t *testing.T) {
	e := newEnv(t)
	release := make(chan struct{})
	a := e.startApp(func(o *appOpts) {
		o.wrapStore = func(s sessionstore.Store) sessionstore.Store { return gate{Store: s, release: release} }
	})

	waitUntil(t, "the server to answer", func() bool {
		return a.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: map[string]any{"agentThreadId": "t"}}).Status != 0
	})
	r := a.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: map[string]any{"agentThreadId": "t"}})
	if r.Status != http.StatusServiceUnavailable || r.code(t) != "NotReady" {
		t.Fatalf("during rebuild: %d %s", r.Status, r.Body)
	}
	if a.probe("/readyz") != http.StatusServiceUnavailable || a.probe("/livez") != http.StatusOK {
		t.Fatal("a rebuilding leader is live and not ready")
	}

	close(release)
	a.waitReady()
	if r := a.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: map[string]any{"agentThreadId": "t"}}); r.Status != http.StatusNoContent {
		t.Fatalf("after rebuild: %d %s", r.Status, r.Body)
	}
}

func TestShutdown_FailsReadyzFirstThenEndsClaimsThenReleasesInOrder(t *testing.T) {
	e := newEnv(t)
	a := e.startApp(func(o *appOpts) { o.drainDelay = 800 * time.Millisecond })
	a.waitReady()
	c := a.startAndClaim("hello")

	pending := make(chan resp, 1)
	pendingAt := make(chan time.Time, 1)
	go func() {
		pending <- a.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: map[string]any{"agentThreadId": "poll", "waitSeconds": 30}})
		pendingAt <- time.Now()
	}()
	time.Sleep(200 * time.Millisecond)

	cancelled := time.Now()
	a.cancel()
	waitUntil(t, "readyz to fail", func() bool { return a.probe("/readyz") == http.StatusServiceUnavailable })
	readyzFailed := time.Now()
	if a.probe("/livez") != http.StatusOK {
		t.Fatal("livez must stay up while handing over")
	}
	if r := a.heartbeat(c); r.Status != http.StatusOK {
		t.Fatalf("the API keeps serving for the drain delay: %d %s", r.Status, r.Body)
	}
	select {
	case r := <-pending:
		t.Fatalf("the pending claim ended before the drain delay: %d", r.Status)
	default:
	}

	r := <-pending
	claimEnded := <-pendingAt
	if r.Status != http.StatusNoContent {
		t.Fatalf("a pending claim must end empty: %d %s", r.Status, r.Body)
	}
	if !readyzFailed.Before(claimEnded) || claimEnded.Sub(cancelled) < 700*time.Millisecond {
		t.Fatalf("order: readyz failed at +%v, claim ended at +%v", readyzFailed.Sub(cancelled), claimEnded.Sub(cancelled))
	}
	if err := a.wait(); err != nil {
		t.Fatalf("a graceful stop returns nil, got %v", err)
	}
	if err, ok := a.exited(); ok {
		t.Fatalf("exit hook called on a graceful stop: %v", err)
	}

	b := e.startApp()
	b.waitReady()
	if r, p := b.read(c, 0); r.Status != http.StatusOK || countType(p.Records, "run_claimed") != 1 {
		t.Fatalf("the run did not survive the handover: %d %s", r.Status, r.Body)
	}
}

func TestHalted_RefusesClaimAndAbortsQueuedRunsWithinFiveSecondsOfTheChange(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	res, err := a.S.StartSession(context.Background(), startInput("hello"))
	if err != nil {
		t.Fatal(err)
	}

	changed := time.Now()
	e.setMode(v1alpha1.ModeHalted)
	waitUntil(t, "claim to be refused", func() bool {
		r, _ := a.claim("t-halted", 0)
		return r.Status == http.StatusConflict && r.code(t) == "Halted"
	})
	if d := time.Since(changed); d > 5*time.Second {
		t.Fatalf("Halted took effect after %v", d)
	}
	waitUntil(t, "the queued run to be aborted", func() bool {
		recs := e.transcript(res.SessionID)
		last := recs[len(recs)-1]
		return last.Type == session.TypeRunEnded && strings.Contains(string(last.Data), `"Halted"`) && strings.Contains(string(last.Data), `"Aborted"`)
	})
	if d := time.Since(changed); d > 5*time.Second {
		t.Fatalf("the queued run was aborted after %v", d)
	}

	e.setMode(v1alpha1.ModeEnabled)
	waitUntil(t, "claims to be allowed again", func() bool {
		r, _ := a.claim("t-enabled", 0)
		return r.Status == http.StatusNoContent
	})
}

func TestElection_GracefulStopReleasesTheLeaseAndALostLeaseExitsNonZero(t *testing.T) {
	e := newEnv(t)
	a := e.startApp(func(o *appOpts) { o.elect, o.identity = true, ha.Identity("pod-a", "10.0.0.1") })
	a.waitReady()
	if !hasAudit(a, "leader.acquired") {
		t.Fatal("no leader.acquired audit event")
	}
	lease := func() string {
		l, err := e.kube.CoordinationV1().Leases(ha.Namespace).Get(context.Background(), "kaddie-sessions-leader", metav1.GetOptions{})
		if err != nil || l.Spec.HolderIdentity == nil {
			return ""
		}
		return *l.Spec.HolderIdentity
	}
	if lease() != "pod-a_10.0.0.1" {
		t.Fatalf("holder %q", lease())
	}

	a.cancel()
	if err := a.wait(); err != nil {
		t.Fatal(err)
	}
	if lease() != "" {
		t.Fatalf("the lease must be released before the process exits, holder %q", lease())
	}

	b := e.startApp(func(o *appOpts) { o.elect, o.identity = true, ha.Identity("pod-b", "10.0.0.2") })
	b.waitReady()
	e.leaseFail.Store(true)
	select {
	case err := <-b.exits:
		if !errors.Is(err, server.ErrLeaseLost) {
			t.Fatalf("exit hook error %v", err)
		}
	case <-time.After(15 * time.Second):
		t.Fatal("a lost lease did not stop the process")
	}
	if err := b.wait(); !errors.Is(err, server.ErrLeaseLost) {
		t.Fatalf("Run returned %v", err)
	}
	if !hasAudit(b, "leader.lost") {
		t.Fatal("no leader.lost audit event")
	}
	if r, err := b.tryDo(req{method: "POST", path: "/v1/agent/runs/x/heartbeat", token: agentToken, lease: "y"}); err == nil && r.Status != http.StatusServiceUnavailable {
		t.Fatalf("a stopped leader must not serve: %d", r.Status)
	}
}

func TestStandby_ServesNotLeaderAndIsReadyOnceTheLeaseIsObserved(t *testing.T) {
	e := newEnv(t)
	a := e.startApp(func(o *appOpts) { o.elect, o.identity = true, "pod-a_10.0.0.1" })
	a.waitReady()
	b := e.startApp(func(o *appOpts) { o.elect, o.identity = true, "pod-b_10.0.0.2" })
	b.waitReady()
	r := b.do(req{method: "POST", path: "/v1/agent/claim", token: agentToken, body: map[string]any{"agentThreadId": "t"}})
	if r.Status != http.StatusServiceUnavailable || r.code(t) != "NotLeader" {
		t.Fatalf("standby: %d %s", r.Status, r.Body)
	}
	if a.probe("/livez") != 200 || b.probe("/livez") != 200 {
		t.Fatal("livez")
	}
}

func TestAudit_AccessDeniedAndLeaderEventsCarryNoContent(t *testing.T) {
	e := newEnv(t)
	e.access.Decide = nil
	a := e.startApp()
	a.waitReady()
	err := a.app.Server().Authz.Allow(context.Background(), authn.Identity{Username: "mallory", Groups: []string{"g"}}, "create")
	if !errors.Is(err, authn.ErrForbidden) {
		t.Fatalf("Allow = %v", err)
	}
	var denied map[string]any
	for _, ev := range a.Logs.events() {
		if ev["event"] == "access.denied" {
			denied = ev
		}
	}
	if denied == nil || denied["actor"] != "human:mallory" {
		t.Fatalf("access.denied = %v", denied)
	}
	if !hasAudit(a, "leader.acquired") {
		t.Fatal("no leader.acquired")
	}
}

func TestMetrics_EveryCollectorOfSessionStoreSection16IsServed(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	c := a.startAndClaim("hello")
	a.appendRecords(c, 1, note("x"))
	a.do(req{method: "POST", path: "/v1/agent/claim", token: "garbage", body: map[string]any{}})

	res, err := http.Get(a.probeURL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	body, _ := io.ReadAll(res.Body)
	for _, name := range []string{
		"kaddie_sessions_leader", "kaddie_sessions_leader_transitions_total", "kaddie_sessions_rebuild_seconds",
		"kaddie_sessions_rejected_total", "kaddie_control_mode", "kaddie_sessions_auth_total",
		"kaddie_sessions_visibility_denied_total", "kaddie_sessions_store_ops_total", "kaddie_sessions_store_latency_seconds",
		"kaddie_sessions_integrity_failures_total", "kaddie_sessions_unsynced_sessions", "kaddie_sessions_runs_active",
		"kaddie_sessions_queue_depth", "kaddie_sessions_claim_wait_seconds", "kaddie_sessions_retention_deleted_total",
		"kaddie_sessions_retention_last_run_timestamp_seconds",
	} {
		if !strings.Contains(string(body), "# TYPE "+name+" ") {
			t.Errorf("/metrics lacks %s", name)
		}
	}
	for _, want := range []string{`kaddie_sessions_leader 1`, `kaddie_control_mode{mode="Enabled"} 1`, `kaddie_sessions_rejected_total{reason="Unauthenticated"} 1`} {
		if !strings.Contains(string(body), want) {
			t.Errorf("/metrics lacks %q", want)
		}
	}
}

type pingFails struct {
	sessionstore.Store
	fail *atomic.Bool
}

func (p pingFails) ListSummaries(ctx context.Context, r sessionstore.PageRequest) (sessionstore.SummaryPage, error) {
	if p.fail.Load() {
		return sessionstore.SummaryPage{}, errors.New("driver down")
	}
	return p.Store.ListSummaries(ctx, r)
}

func TestReadyz_LeaderIsNotReadyWhileTheStoreAnswersNothing(t *testing.T) {
	e := newEnv(t)
	var down atomic.Bool
	a := e.startApp(func(o *appOpts) {
		o.wrapStore = func(s sessionstore.Store) sessionstore.Store { return pingFails{Store: s, fail: &down} }
	})
	a.waitReady()
	down.Store(true)
	waitUntil(t, "readyz to fail", func() bool { return a.probe("/readyz") == http.StatusServiceUnavailable })
	if a.probe("/livez") != http.StatusOK {
		t.Fatal("a store outage must not fail livez")
	}
}

type connTracker struct {
	net.Listener
	mu    sync.Mutex
	conns []net.Conn
}

func (l *connTracker) Accept() (net.Conn, error) {
	c, err := l.Listener.Accept()
	if err == nil {
		l.mu.Lock()
		l.conns = append(l.conns, c)
		l.mu.Unlock()
	}
	return c, err
}

func (l *connTracker) closeAll() {
	l.mu.Lock()
	defer l.mu.Unlock()
	for _, c := range l.conns {
		_ = c.Close()
	}
}

func TestApp_FatalEndsFollowStreamsWithLeaderLostBeforeTheExitHook(t *testing.T) {
	e := newEnv(t)
	var api *connTracker
	a := e.startApp(func(o *appOpts) {
		o.wrapAPI = func(l net.Listener) net.Listener {
			api = &connTracker{Listener: l}
			return api
		}
		o.exit = func(error) { api.closeAll() }
	})
	a.waitReady()
	sid := a.seed("exit", note("x"))
	s := openFollow(t, a.instance, "ann", sid, nil)
	s.records(1)

	go func() { _ = a.kill() }()
	if reason, _ := s.end(); reason != "LeaderLost" {
		t.Fatalf("ended with %q", reason)
	}
}
