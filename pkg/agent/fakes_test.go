package agent

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/kaddieorg/kaddie/pkg/llm"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/sessions/agentwire"
	"github.com/kaddieorg/kaddie/pkg/tools/api"

	agentsessions "github.com/kaddieorg/kaddie/pkg/agent/sessions"
)

var t0 = time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC)

// fakeConn is an in-memory kaddie-sessions for one claimed run. It seals real
// records, so what the agent reads back is what the store would hold.
type fakeConn struct {
	mu        sync.Mutex
	sessionID string
	// run is the run the agent appends for; empty means run_1.
	run      string
	tail     session.Tail
	records  []session.Record
	clock    func() time.Time
	pageSize int

	stale      atomic.Bool
	heartbeats atomic.Int32
	ended      *agentwire.EndRequest
	endCalls   int
	// appends is the record types of each Append call: one call is one batch.
	appends [][]string
}

func newFakeConn(sessionID string, clock func() time.Time) *fakeConn {
	return &fakeConn{sessionID: sessionID, clock: clock, pageSize: 1000}
}

func (f *fakeConn) seed(t *testing.T, run, actor, typ string, data any) {
	t.Helper()
	d, err := session.NewDraft(run, actor, typ, data)
	if err != nil {
		t.Fatal(err)
	}
	f.seal(t, d)
}

func (f *fakeConn) seal(t *testing.T, ds ...session.Draft) (uint64, uint64) {
	t.Helper()
	recs, _, tail, err := session.Seal(f.sessionID, f.tail, f.clock(), ds)
	if err != nil {
		t.Fatal(err)
	}
	f.tail = tail
	first := recs[0].Seq
	f.records = append(f.records, recs...)
	return first, recs[len(recs)-1].Seq
}

func (f *fakeConn) staleErr() error {
	if f.stale.Load() {
		return &agentsessions.Error{Status: 409, Code: "StaleLease", Message: "StaleLease"}
	}
	return nil
}

func (f *fakeConn) Heartbeat(context.Context) error {
	f.heartbeats.Add(1)
	return f.staleErr()
}

func (f *fakeConn) ReadRun(_ context.Context, fromSeq uint64) (agentwire.ReadResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.staleErr(); err != nil {
		return agentwire.ReadResponse{}, err
	}
	var resp agentwire.ReadResponse
	resp.Integrity = session.IntegrityOk
	for _, r := range f.records {
		if r.Seq <= fromSeq {
			continue
		}
		if len(resp.Records) == f.pageSize {
			resp.More = true
			break
		}
		b, _ := json.Marshal(r)
		resp.Records = append(resp.Records, b)
		resp.NextSeq = r.Seq
	}
	return resp, nil
}

func (f *fakeConn) Append(_ context.Context, recs []agentwire.AppendRecord) (agentwire.AppendResponse, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.staleErr(); err != nil {
		return agentwire.AppendResponse{}, err
	}
	var ds []session.Draft
	var types []string
	for _, r := range recs {
		types = append(types, r.Type)
		d := session.Draft{Run: f.runID(), Actor: Actor, Type: r.Type, Data: r.Data}
		if err := session.ValidateAgentDraft(d); err != nil {
			return agentwire.AppendResponse{}, &agentsessions.Error{Status: 422, Code: "InvalidRecord", Message: err.Error()}
		}
		ds = append(ds, d)
	}
	recsOut, _, tail, err := session.Seal(f.sessionID, f.tail, f.clock(), ds)
	if err != nil {
		return agentwire.AppendResponse{}, err
	}
	f.tail = tail
	f.records = append(f.records, recsOut...)
	f.appends = append(f.appends, types)
	return agentwire.AppendResponse{FirstSeq: recsOut[0].Seq, LastSeq: recsOut[len(recsOut)-1].Seq}, nil
}

func (f *fakeConn) runID() string {
	if f.run != "" {
		return f.run
	}
	return "run_1"
}

func (f *fakeConn) EndRun(_ context.Context, req agentwire.EndRequest) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if err := f.staleErr(); err != nil {
		return err
	}
	f.endCalls++
	f.ended = &req
	return nil
}

// byType returns the stored records of one type, decoded.
func records[T any](f *fakeConn, typ string) []T {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []T
	for _, r := range f.records {
		if r.Type != typ {
			continue
		}
		var v T
		_ = json.Unmarshal(r.Data, &v)
		out = append(out, v)
	}
	return out
}

func (f *fakeConn) all() []session.Record {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]session.Record(nil), f.records...)
}

// step is one scripted model reply.
type step struct {
	resp llm.Response
	err  error
	// before runs when the call starts, for tests that change the world mid-run.
	before func()
}

// scripted is a model that replays steps and records every request.
type scripted struct {
	mu       sync.Mutex
	steps    []step
	requests []llm.Request
	caps     llm.Caps
}

func (s *scripted) Name() string   { return "scripted" }
func (s *scripted) Model() string  { return "scripted-model" }
func (s *scripted) Caps() llm.Caps { return s.caps }
func (s *scripted) count() int     { s.mu.Lock(); defer s.mu.Unlock(); return len(s.requests) }
func (s *scripted) reqs() []llm.Request {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]llm.Request(nil), s.requests...)
}

func (s *scripted) Complete(_ context.Context, req llm.Request) (llm.Response, error) {
	s.mu.Lock()
	i := len(s.requests)
	s.requests = append(s.requests, req)
	var st step
	if i < len(s.steps) {
		st = s.steps[i]
	} else {
		st = step{err: fmt.Errorf("script exhausted at call %d", i+1)}
	}
	s.mu.Unlock()
	if st.before != nil {
		st.before()
	}
	return st.resp, st.err
}

// fakeTools is kaddie-tools.
type fakeTools struct {
	mu       sync.Mutex
	catalog  api.Catalog
	mode     string
	modeErr  error
	calls    []string
	callArgs []json.RawMessage
	handler  func(name string, args json.RawMessage) (api.CallResult, error)
	live     []api.ProposalView
	// runLive are the run's proposals the API server holds, for resume.
	runLive []api.ProposalView
	// catalogErr and liveErr, when set, are what Catalog and SessionProposals
	// answer.
	catalogErr, liveErr error
	// runErr, when set, is what RunProposals answers.
	runErr error
	modeN  int
}

func (f *fakeTools) Catalog(context.Context, api.IDs) (api.Catalog, error) {
	if f.catalogErr != nil {
		return api.Catalog{}, f.catalogErr
	}
	return f.catalog, nil
}

func (f *fakeTools) Mode(context.Context, api.IDs) (api.Mode, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.modeN++
	if f.modeErr != nil {
		return api.Mode{}, f.modeErr
	}
	return api.Mode{Mode: f.mode}, nil
}

func (f *fakeTools) setMode(m string) { f.mu.Lock(); f.mode = m; f.mu.Unlock() }

func (f *fakeTools) Call(_ context.Context, _ api.IDs, name string, args json.RawMessage) (api.CallResult, error) {
	f.mu.Lock()
	f.calls = append(f.calls, name)
	f.callArgs = append(f.callArgs, args)
	h := f.handler
	f.mu.Unlock()
	if h == nil {
		return api.CallResult{Tool: name, Content: "ok " + name}, nil
	}
	return h(name, args)
}

func (f *fakeTools) called() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]string(nil), f.calls...)
}

func (f *fakeTools) SessionProposals(context.Context, api.IDs) (api.Proposals, error) {
	if f.liveErr != nil {
		return api.Proposals{}, f.liveErr
	}
	return api.Proposals{Items: f.live}, nil
}
func (f *fakeTools) RunProposals(context.Context, api.IDs) (api.Proposals, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.runErr != nil {
		return api.Proposals{}, f.runErr
	}
	return api.Proposals{Items: append([]api.ProposalView(nil), f.runLive...)}, nil
}

func testCatalog() api.Catalog {
	return api.Catalog{
		Tools: []api.ToolDef{
			{WireName: "get_resource", DisplayName: "get_resource", Kind: api.KindBuiltin, Description: "Returns one redacted object.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string"},"namespace":{"type":"string"},"name":{"type":"string"}},"required":["kind","name"],"additionalProperties":false}`)},
			{WireName: "list_resources", DisplayName: "list_resources", Kind: api.KindBuiltin, Description: "Lists objects of a kind.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"kind":{"type":"string"},"limit":{"type":"integer","maximum":100}},"required":["kind"]}`)},
			{WireName: "prom__query", DisplayName: "prom.query", Source: "prom", Kind: api.KindExternal, Description: "Runs a query.",
				InputSchema: json.RawMessage(`{"type":"object","properties":{"expr":{"type":"string"}},"required":["expr"]}`)},
		},
	}
}
