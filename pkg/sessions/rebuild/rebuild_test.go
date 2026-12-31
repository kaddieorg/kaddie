package rebuild_test

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	dto "github.com/prometheus/client_model/go"

	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal/journaltest"
	"github.com/kaddieorg/kaddie/pkg/sessions/rebuild"
	"github.com/kaddieorg/kaddie/pkg/sessionstore"
)

var discard = slog.New(slog.NewTextHandler(io.Discard, nil))

type mode struct {
	mu     sync.Mutex
	events *[]string
	err    error
}

func (m *mode) Refresh(context.Context) error {
	m.mu.Lock()
	*m.events = append(*m.events, "refresh")
	m.mu.Unlock()
	return m.err
}

func (m *mode) Halted(context.Context) (bool, error) { return false, nil }

type order struct {
	sessionstore.Store
	events *[]string
	mu     sync.Mutex
}

func (o *order) ListSummaries(ctx context.Context, p sessionstore.PageRequest) (sessionstore.SummaryPage, error) {
	o.mu.Lock()
	*o.events = append(*o.events, "list")
	o.mu.Unlock()
	return o.Store.ListSummaries(ctx, p)
}

type failList struct{ sessionstore.Store }

func (failList) ListSummaries(context.Context, sessionstore.PageRequest) (sessionstore.SummaryPage, error) {
	return sessionstore.SummaryPage{}, errors.New("store down")
}

func newLeader(t testing.TB, store sessionstore.Store, maxRuns int) (*journal.Journal, *queue.Scheduler) {
	t.Helper()
	j := journal.New(journal.Config{Store: store, SummaryInterval: 10 * time.Millisecond, Logger: discard})
	t.Cleanup(j.Close)
	return j, queue.New(queue.Config{MaxConcurrentRuns: maxRuns, Mode: &mode{events: new([]string)}, Logger: discard}, j)
}

func human(text string) queue.StartInput {
	return queue.StartInput{Input: queue.Input{Source: session.SourceHuman, User: "ann", Text: text}}
}

func TestRun_ReadsModeLiveThenLoadsThenRestoresAndObservesSeconds(t *testing.T) {
	var events []string
	inner, dir := journaltest.NewFSStore(t)
	ctx := context.Background()

	j1, s1 := newLeader(t, inner, 4)
	res, err := s1.StartSession(ctx, human("hi"))
	if err != nil {
		t.Fatal(err)
	}
	claim, err := s1.Claim(ctx, "t", 0)
	if err != nil || claim == nil {
		t.Fatalf("claim: %v %v", claim, err)
	}
	if err := j1.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	j2, s2 := newLeader(t, &order{Store: journaltest.OpenFS(t, dir), events: &events}, 4)
	seconds := rebuild.NewSeconds()
	if err := rebuild.Run(ctx, rebuild.Deps{Mode: &mode{events: &events}, Journal: j2, Scheduler: s2, Seconds: seconds, Log: discard}); err != nil {
		t.Fatal(err)
	}
	if len(events) < 2 || events[0] != "refresh" || events[1] != "list" {
		t.Fatalf("order of steps: %v", events)
	}
	if n := observations(t, seconds); n != 1 {
		t.Fatalf("kaddie_sessions_rebuild_seconds has %d observations, want 1", n)
	}
	if _, err := s2.Heartbeat(ctx, claim.RunID, claim.LeaseToken); err != nil {
		t.Fatalf("the token of a claimed run must keep working after the rebuild: %v", err)
	}
	if got := j2.Snapshot(); len(got) != 1 || got[0].ID != res.SessionID || got[0].CurrentRun == nil || got[0].CurrentRun.Attempt != 1 {
		t.Fatalf("restored summaries: %+v", got)
	}
}

func TestRun_UnreadableModeDoesNotFailTheRebuild(t *testing.T) {
	var events []string
	inner, _ := journaltest.NewFSStore(t)
	j, s := newLeader(t, inner, 4)
	err := rebuild.Run(context.Background(), rebuild.Deps{Mode: &mode{events: &events, err: errors.New("apiserver down")}, Journal: j, Scheduler: s, Log: discard})
	if err != nil {
		t.Fatalf("Run: %v", err)
	}
}

func TestRun_StoreFailureFailsAndDoesNotObserve(t *testing.T) {
	var events []string
	inner, _ := journaltest.NewFSStore(t)
	j, s := newLeader(t, failList{inner}, 4)
	seconds := rebuild.NewSeconds()
	err := rebuild.Run(context.Background(), rebuild.Deps{Mode: &mode{events: &events}, Journal: j, Scheduler: s, Seconds: seconds, Log: discard})
	if !errors.Is(err, journal.ErrStoreUnavailable) {
		t.Fatalf("Run = %v, want ErrStoreUnavailable", err)
	}
	if n := observations(t, seconds); n != 0 {
		t.Fatalf("a failed rebuild must not observe the histogram, got %d", n)
	}
}

// timingEnv turns on wall-clock assertions. `make test-timing` sets it and runs
// those tests alone: the rebuild is file-open bound, so other test binaries
// competing for the disk and CPU stretch it past the bound.
const timingEnv = "KADDIE_TIMING_TESTS"

func TestHS4_RebuildOfAThousandSessionsWithRunsInProgressIsReadyWithinTenSeconds(t *testing.T) {
	if testing.Short() {
		t.Skip("writes 1000 sessions")
	}
	timed := os.Getenv(timingEnv) == "1"
	inner, dir := journaltest.NewFSStore(t)
	j1, s1 := newLeader(t, inner, 1000)
	ctx := context.Background()
	for i := range 1000 {
		if _, err := s1.StartSession(ctx, human("hi")); err != nil {
			t.Fatalf("start %d: %v", i, err)
		}
	}
	for i := range 1000 {
		if c, err := s1.Claim(ctx, "", 0); err != nil || c == nil {
			t.Fatalf("claim %d: %v %v", i, c, err)
		}
	}
	if err := j1.Flush(ctx); err != nil {
		t.Fatal(err)
	}

	j2, s2 := newLeader(t, journaltest.OpenFS(t, dir), 1000)
	start := time.Now()
	if err := rebuild.Run(ctx, rebuild.Deps{Mode: &mode{events: new([]string)}, Journal: j2, Scheduler: s2, Log: discard}); err != nil {
		t.Fatal(err)
	}
	took := time.Since(start)
	t.Logf("rebuilt 1000 sessions in %v", took)
	if timed && took > 10*time.Second {
		t.Fatalf("rebuild took %v, want within 10s (HS4)", took)
	}
	if n := len(j2.Snapshot()); n != 1000 {
		t.Fatalf("%d sessions restored", n)
	}
}

func observations(t *testing.T, h prometheus.Histogram) uint64 {
	t.Helper()
	var m dto.Metric
	if err := h.Write(&m); err != nil {
		t.Fatal(err)
	}
	return m.GetHistogram().GetSampleCount()
}
