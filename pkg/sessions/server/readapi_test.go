package server_test

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"hash/crc32"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	authzv1 "k8s.io/api/authorization/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/authn"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/session/queue"
	"github.com/kaddieorg/kaddie/pkg/sessions/journal/journaltest"
	"github.com/kaddieorg/kaddie/pkg/sessions/server"
)

type grants struct {
	mu sync.Mutex
	m  map[string]map[string]bool
}

func (g *grants) set(user string, namespaces ...string) {
	g.mu.Lock()
	defer g.mu.Unlock()
	if g.m == nil {
		g.m = map[string]map[string]bool{}
	}
	g.m[user] = map[string]bool{}
	for _, ns := range namespaces {
		g.m[user][ns] = true
	}
}

func (g *grants) decide(spec authzv1.SubjectAccessReviewSpec) (bool, error) {
	g.mu.Lock()
	defer g.mu.Unlock()
	a := spec.ResourceAttributes
	if a.Resource == authn.ResourceSessions {
		return true, nil
	}
	if a.Resource == "pods" && a.Subresource == "log" {
		have := g.m[spec.User]
		return have[a.Namespace] || have[""], nil
	}
	return false, nil
}

func (e *env) useGrants() *grants {
	g := &grants{}
	e.access.Decide = g.decide
	return g
}

func (in *instance) as(user, method, path string) resp {
	in.t.Helper()
	return in.do(humanReq(in.t, user, method, path))
}

func humanReq(t testing.TB, user, method, path string) req {
	t.Helper()
	a, err := authn.EncodeAssertion(authn.Identity{Username: user, UID: "uid-" + user})
	if err != nil {
		t.Fatal(err)
	}
	return req{method: method, path: path, token: uiToken, headers: map[string]string{authn.AssertionHeader: a}}
}

func (in *instance) withRead(rc server.ReadConfig) *instance {
	in.t.Helper()
	cfg := in.Srv.Config
	cfg.Read = rc
	srv := server.New(cfg)
	ts := httptest.NewTLSServer(srv.Handler())
	in.t.Cleanup(ts.Close)
	cp := *in
	cp.Srv, cp.HTTP, cp.base, cp.http = srv, ts, ts.URL, ts.Client()
	return &cp
}

func toolCall(namespaces []string, clusterWide bool, objs ...session.ObjectRef) map[string]any {
	if objs == nil {
		objs = []session.ObjectRef{}
	}
	return map[string]any{"type": "tool_call", "data": map[string]any{"namespaces": namespaces, "clusterWide": clusterWide, "objects": objs}}
}

func proposalCreated(name string, evidence ...session.ObjectRef) map[string]any {
	return map[string]any{"type": "proposal_created", "data": map[string]any{"name": name, "evidence": evidence}}
}

func (in *instance) seed(text string, recs ...map[string]any) string {
	in.t.Helper()
	c := in.startAndClaim(text)
	if len(recs) > 0 {
		if r := in.appendRecords(c, 1, recs...); r.Status != http.StatusOK {
			in.t.Fatalf("append: %d %s", r.Status, r.Body)
		}
	}
	if r := in.end(c, "Completed"); r.Status != http.StatusOK {
		in.t.Fatalf("end: %d %s", r.Status, r.Body)
	}
	return c.SessionID
}

type served struct {
	Summary session.Summary   `json:"summary"`
	Records []json.RawMessage `json:"records"`
	NextSeq uint64            `json:"nextSeq"`
	More    bool              `json:"more"`
}

func (in *instance) get(user, sid, query string) (resp, served) {
	in.t.Helper()
	r := in.as(user, "GET", "/v1/sessions/"+sid+query)
	var s served
	if r.Status == http.StatusOK {
		r.json(in.t, &s)
	}
	return r, s
}

type listed struct {
	Sessions      []session.Summary `json:"sessions"`
	NextPageToken string            `json:"nextPageToken"`
}

func (in *instance) list(user string, q url.Values) (resp, listed) {
	in.t.Helper()
	r := in.as(user, "GET", "/v1/sessions?"+q.Encode())
	var l listed
	if r.Status == http.StatusOK {
		r.json(in.t, &l)
	}
	return r, l
}

func (l listed) ids() []string {
	out := make([]string, len(l.Sessions))
	for i, s := range l.Sessions {
		out[i] = s.ID
	}
	return out
}

func sameSet(a, b []string) bool {
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

func obj(group, kind, ns, name string) session.ObjectRef {
	return session.ObjectRef{APIGroup: group, Kind: kind, Namespace: ns, Name: name}
}

func TestGetSession_PagesByExclusiveFromSeqAndReportsNextSeq(t *testing.T) {
	in := newEnv(t).newInstance()
	var recs []map[string]any
	for i := range 6 {
		recs = append(recs, note(fmt.Sprintf("n%d", i)))
	}
	sid := in.seed("page me", recs...)
	total := uint64(len(in.env.transcript(sid)))

	r, all := in.get("ann", sid, "")
	if r.Status != http.StatusOK || uint64(len(all.Records)) != total || all.More || all.NextSeq != total {
		t.Fatalf("full read: %d records %d next %d more %v (%s)", r.Status, len(all.Records), all.NextSeq, all.More, r.Body)
	}
	if all.Summary.ID != sid || all.Summary.LastSeq != total || all.Summary.Integrity != session.IntegrityOk {
		t.Fatalf("summary %+v", all.Summary)
	}

	var got []uint64
	from := uint64(0)
	for {
		_, p := in.get("ann", sid, fmt.Sprintf("?fromSeq=%d&limit=3", from))
		for _, raw := range p.Records {
			var rec session.Record
			if err := json.Unmarshal(raw, &rec); err != nil {
				t.Fatal(err)
			}
			got = append(got, rec.Seq)
		}
		if p.NextSeq <= from && len(p.Records) > 0 {
			t.Fatalf("nextSeq %d did not advance from %d", p.NextSeq, from)
		}
		from = p.NextSeq
		if !p.More {
			break
		}
	}
	for i, seq := range got {
		if seq != uint64(i)+1 {
			t.Fatalf("paged seqs %v", got)
		}
	}
	if uint64(len(got)) != total {
		t.Fatalf("paged %d records, want %d", len(got), total)
	}

	if _, p := in.get("ann", sid, fmt.Sprintf("?fromSeq=%d", total)); len(p.Records) != 0 || p.NextSeq != total || p.More {
		t.Fatalf("past the end: %+v", p)
	}
}

func TestGetSession_ServesTheStoredLinesByteForByteAndNoLeaseTokenHashInTheSummary(t *testing.T) {
	in := newEnv(t).newInstance()
	c := in.startAndClaim("hello")
	in.appendRecords(c, 1, note("x"))

	r, p := in.get("ann", c.SessionID, "")
	if r.Status != http.StatusOK {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	var raw struct {
		Summary struct {
			CurrentRun map[string]any `json:"currentRun"`
		} `json:"summary"`
	}
	r.json(t, &raw)
	if _, ok := raw.Summary.CurrentRun["leaseTokenHash"]; p.Summary.CurrentRun == nil || ok {
		t.Fatalf("the summary serves the lease token hash: %s", r.Body)
	}
	recs := in.env.transcript(c.SessionID)
	for i, raw := range p.Records {
		var rec session.Record
		_ = json.Unmarshal(raw, &rec)
		if rec.Hash != recs[i].Hash || !bytes.Contains(raw, []byte(`"hash":"`+recs[i].Hash+`"`)) {
			t.Fatalf("record %d differs from the stored one: %s", i, raw)
		}
	}
}

func TestGetSession_RefusesBadParametersAndUnknownSessionsAndOtherCallers(t *testing.T) {
	in := newEnv(t).newInstance()
	sid := in.seed("x")
	for _, q := range []string{"?limit=0", "?limit=-1", "?limit=abc", "?fromSeq=-1", "?fromSeq=x"} {
		if r, _ := in.get("ann", sid, q); r.Status != http.StatusBadRequest || r.code(t) != "InvalidArgument" {
			t.Errorf("%s: %d %s", q, r.Status, r.Body)
		}
	}
	if r, _ := in.get("ann", "ses_missing", ""); r.Status != http.StatusNotFound || r.code(t) != "NotFound" {
		t.Errorf("unknown session: %d %s", r.Status, r.Body)
	}
	if r, _ := in.get("ann", "usr_ann", ""); r.Status != http.StatusNotFound {
		t.Errorf("reserved id: %d", r.Status)
	}
	if r := in.do(req{method: "GET", path: "/v1/sessions/" + sid, token: agentToken}); r.Status != http.StatusForbidden {
		t.Errorf("agent on a human route: %d", r.Status)
	}
	if r := in.do(req{method: "GET", path: "/v1/sessions/" + sid, token: uiToken}); r.Status != http.StatusUnauthorized {
		t.Errorf("no assertion: %d", r.Status)
	}
}

func TestGetSession_NeedsGetOnSessions(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	sid := in.seed("x")
	e.access.Decide = func(authzv1.SubjectAccessReviewSpec) (bool, error) { return false, nil }
	if r, _ := in.get("ann", sid, ""); r.Status != http.StatusForbidden || r.code(t) != "Forbidden" {
		t.Fatalf("%d %s", r.Status, r.Body)
	}
	if r, _ := in.list("ann", nil); r.Status != http.StatusForbidden {
		t.Fatalf("list: %d", r.Status)
	}
}

func TestHT7_GetSession_ModifiedStoredLineIsIntegrityFailedWithTheDataAndTheMetric(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	sid := a.seed("tamper", note("original text"), note("second"))
	total := len(e.transcript(sid))
	if err := a.J.Flush(context.Background()); err != nil {
		t.Fatal(err)
	}

	if _, p := a.get("ann", sid, ""); p.Summary.Integrity != session.IntegrityOk {
		t.Fatalf("before the edit: %s", p.Summary.Integrity)
	}
	if got := metricValue(t, a, "kaddie_sessions_integrity_failures_total"); got != 0 {
		t.Fatalf("integrity failures before the edit: %v", got)
	}
	tamperStoredLine(t, e, sid, "original text", "0riginal text")

	r, p := a.get("ann", sid, "")
	if r.Status != http.StatusOK || len(p.Records) != total {
		t.Fatalf("after the edit: %d with %d of %d records", r.Status, len(p.Records), total)
	}
	if p.Summary.Integrity != session.IntegrityFailed {
		t.Fatalf("summary integrity %q", p.Summary.Integrity)
	}
	if !bytes.Contains(r.Body, []byte("0riginal text")) {
		t.Fatal("the stored (edited) data is not what is served")
	}
	if got := metricValue(t, a, "kaddie_sessions_integrity_failures_total"); got != 1 {
		t.Fatalf("integrity failures %v, want 1", got)
	}
	_, again := a.get("ann", sid, "")
	if again.Summary.Integrity != session.IntegrityFailed || metricValue(t, a, "kaddie_sessions_integrity_failures_total") != 1 {
		t.Fatal("a second read changed the verdict or counted the failure twice")
	}
	_, l := a.list("ann", nil)
	if len(l.Sessions) != 1 || l.Sessions[0].Integrity != session.IntegrityFailed {
		t.Fatalf("the list does not show the failure: %+v", l.Sessions)
	}
}

func metricValue(t testing.TB, a *appInstance, name string) float64 {
	t.Helper()
	res, err := http.Get(a.probeURL + "/metrics")
	if err != nil {
		t.Fatal(err)
	}
	defer res.Body.Close()
	var buf bytes.Buffer
	_, _ = buf.ReadFrom(res.Body)
	for _, line := range strings.Split(buf.String(), "\n") {
		if rest, ok := strings.CutPrefix(line, name+" "); ok {
			var v float64
			if _, err := fmt.Sscan(rest, &v); err != nil {
				t.Fatalf("metric %s: %q", name, line)
			}
			return v
		}
	}
	t.Fatalf("metric %s not exposed", name)
	return 0
}

func tamperStoredLine(t testing.TB, e *env, sid, old, repl string) {
	t.Helper()
	if len(old) != len(repl) {
		t.Fatal("replacement must keep the length")
	}
	matches, err := filepath.Glob(filepath.Join(e.dir, "data", "*", "*.log"))
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range matches {
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Contains(b, []byte(`"session":"`+sid+`"`)) || !bytes.Contains(b, []byte(old)) {
			continue
		}
		castagnoli := crc32.MakeTable(crc32.Castagnoli)
		for off := 0; off+8 <= len(b); {
			n := int(binary.LittleEndian.Uint32(b[off:]))
			body := b[off+8 : off+8+n]
			if i := bytes.Index(body, []byte(old)); i >= 0 {
				copy(body[i:], repl)
				binary.LittleEndian.PutUint32(b[off+4:], crc32.Checksum(body, castagnoli))
				if err := os.WriteFile(path, b, 0o600); err != nil {
					t.Fatal(err)
				}
				return
			}
			off += 8 + n
		}
	}
	t.Fatalf("no stored line of %s contains %q", sid, old)
}

func TestHT13_VisibilityDecidesGetFollowAndList(t *testing.T) {
	e := newEnv(t)
	g := e.useGrants()
	g.set("both", "a", "b")
	g.set("onlya", "a")
	g.set("admin", "")
	g.set("nsscoped", "a", "b")
	in := e.newInstance()

	ab := in.seed("reads a and b", toolCall([]string{"a", "b"}, false))
	wide := in.seed("cluster wide", toolCall([]string{"a", "b"}, true))
	plain := in.seed("touches nothing")

	for _, tc := range []struct {
		user    string
		session string
		allowed bool
	}{
		{"both", ab, true}, {"onlya", ab, false}, {"admin", ab, true},
		{"nsscoped", wide, false}, {"admin", wide, true},
		{"onlya", plain, true},
	} {
		r, p := in.get(tc.user, tc.session, "")
		switch {
		case tc.allowed && (r.Status != http.StatusOK || len(p.Records) == 0):
			t.Errorf("GetSession %s %s: %d %s", tc.user, tc.session, r.Status, r.Body)
		case !tc.allowed && (r.Status != http.StatusForbidden || r.code(t) != "VisibilityDenied"):
			t.Errorf("GetSession %s %s: %d %s, want VisibilityDenied", tc.user, tc.session, r.Status, r.Body)
		}
		fr := followStatus(t, in, tc.user, tc.session)
		if tc.allowed != (fr == http.StatusOK) || (!tc.allowed && fr != http.StatusForbidden) {
			t.Errorf("FollowSession %s %s: status %d", tc.user, tc.session, fr)
		}
	}

	for user, want := range map[string][]string{
		"both":     {ab, plain},
		"onlya":    {plain},
		"admin":    {ab, wide, plain},
		"nsscoped": {ab, plain},
	} {
		if _, l := in.list(user, nil); !sameSet(l.ids(), want) {
			t.Errorf("ListSessions as %s = %v, want %v", user, l.ids(), want)
		}
	}
	if testutil.ToFloat64(in.Authn.VisibilityDenied) == 0 {
		t.Error("kaddie_sessions_visibility_denied_total did not move")
	}
}

func TestGetSession_ServesNothingPastTheCommittedLastSeqAfterALostAppendResponse(t *testing.T) {
	e := newEnv(t)
	g := e.useGrants()
	g.set("onlya", "a")
	in := e.newInstance(func(o *instanceOpts) { o.appendTimeout = 300 * time.Millisecond })

	c := in.startAndClaim("hello")
	if r := in.appendRecords(c, 1, toolCall([]string{"a"}, false)); r.Status != http.StatusOK {
		t.Fatalf("append: %d %s", r.Status, r.Body)
	}
	_, before := in.get("onlya", c.SessionID, "")
	committed := before.Summary.LastSeq

	in.Store.FailAppends(journaltest.DropAfterWrite, 1)
	if r := in.appendRecords(c, 2, toolCall([]string{"secret"}, false), note("SECRET-POD-LOG")); r.Status != http.StatusServiceUnavailable {
		t.Fatalf("append with a lost response: %d %s", r.Status, r.Body)
	}

	r, p := in.get("onlya", c.SessionID, "")
	if r.Status != http.StatusOK {
		t.Fatalf("get: %d %s", r.Status, r.Body)
	}
	for _, rec := range p.Records {
		if strings.Contains(string(rec), "SECRET-POD-LOG") || strings.Contains(string(rec), `"secret"`) {
			t.Fatalf("served an unconfirmed line: %s", rec)
		}
	}
	if uint64(len(p.Records)) != committed || p.NextSeq != committed || p.More {
		t.Fatalf("page: %d records, nextSeq %d, more %v; want %d records, nextSeq %d, no more", len(p.Records), p.NextSeq, p.More, committed, committed)
	}
}

func TestHT25_ReadsKeepWorkingInHalted(t *testing.T) {
	e := newEnv(t)
	a := e.startApp()
	a.waitReady()
	sid := a.seed("before the halt", note("kept"))

	e.setMode(v1alpha1.ModeHalted)
	waitUntil(t, "claims refused", func() bool {
		r, _ := a.claim("probe", 0)
		return r.Status == http.StatusConflict && r.code(t) == "Halted"
	})

	if r, p := a.get("ann", sid, ""); r.Status != http.StatusOK || len(p.Records) == 0 {
		t.Fatalf("GetSession in Halted: %d %s", r.Status, r.Body)
	}
	if r, l := a.list("ann", nil); r.Status != http.StatusOK || !sameSet(l.ids(), []string{sid}) {
		t.Fatalf("ListSessions in Halted: %d %s", r.Status, r.Body)
	}
	s := openFollow(t, a.instance, "ann", sid, nil)
	defer s.close()
	if ev := s.expect("summary"); ev.data == "" {
		t.Fatal("FollowSession in Halted sent no summary")
	}
	if ev := s.expect("record"); ev.id != "1" {
		t.Fatalf("first record %+v", ev)
	}
}

func seedMany(in *instance) (ids map[string]string) {
	in.t.Helper()
	ids = map[string]string{}
	web := obj("apps", "Deployment", "prod", "web")
	node := obj("", "Node", "", "node-1")
	step := func() { in.env.clock.Advance(time.Minute) }
	ids["humanProd"] = in.seed("human prod", toolCall([]string{"prod"}, false, web), proposalCreated("fix-web", obj("apps", "Deployment", "prod", "web-evidence")))
	step()
	ids["humanStaging"] = in.seed("human staging", toolCall([]string{"staging"}, false, obj("", "Pod", "staging", "p1")))
	step()
	ids["humanBoth"] = in.seed("human both", toolCall([]string{"prod", "staging"}, false, node))
	step()
	ids["secret"] = in.seed("human secret ns", toolCall([]string{"secret"}, false, web))

	step()
	if _, err := in.S.StartSession(context.Background(), queue.StartInput{
		Input: queue.Input{Source: session.SourceTrigger, Trigger: "high-error-rate",
			Signal: json.RawMessage(`{"object":{"apiGroup":"apps","kind":"Deployment","namespace":"prod","name":"web"}}`)},
		TriggerInstance: "ins_1",
	}); err != nil {
		in.t.Fatal(err)
	}
	for _, s := range in.J.Snapshot() {
		if s.Source == session.SourceTrigger {
			ids["trigger"] = s.ID
		}
	}
	return ids
}

func TestHT38_EveryFilterReturnsExactlyTheMatchingReadableSessions(t *testing.T) {
	e := newEnv(t)
	g := e.useGrants()
	g.set("ann", "prod", "staging")
	g.set("admin", "")
	in := e.newInstance()
	ids := seedMany(in)
	byID := map[string]session.Summary{}
	for _, s := range in.J.Snapshot() {
		byID[s.ID] = s
	}
	readable := map[string][]string{
		"ann":   {ids["humanProd"], ids["humanStaging"], ids["humanBoth"], ids["trigger"]},
		"admin": {ids["humanProd"], ids["humanStaging"], ids["humanBoth"], ids["trigger"], ids["secret"]},
	}
	hidden := ids["secret"]

	stagingAt, bothAt := byID[ids["humanStaging"]].CreatedAt, byID[ids["humanBoth"]].CreatedAt
	cases := []struct {
		name  string
		query url.Values
		match []string
	}{
		{"no filter", nil, []string{ids["humanProd"], ids["humanStaging"], ids["humanBoth"], ids["trigger"], ids["secret"]}},
		{"source Human", url.Values{"source": {"Human"}}, []string{ids["humanProd"], ids["humanStaging"], ids["humanBoth"], ids["secret"]}},
		{"source Trigger", url.Values{"source": {"Trigger"}}, []string{ids["trigger"]}},
		{"trigger", url.Values{"trigger": {"high-error-rate"}}, []string{ids["trigger"]}},
		{"trigger unknown", url.Values{"trigger": {"nope"}}, nil},
		{"triggerInstance", url.Values{"triggerInstance": {"ins_1"}}, []string{ids["trigger"]}},
		{"requestedBy", url.Values{"requestedBy": {"ann"}}, []string{ids["humanProd"], ids["humanStaging"], ids["humanBoth"], ids["secret"]}},
		{"requestedBy trigger", url.Values{"requestedBy": {"high-error-rate"}}, []string{ids["trigger"]}},
		{"namespace prod", url.Values{"namespace": {"prod"}}, []string{ids["humanProd"], ids["humanBoth"]}},
		{"namespace staging", url.Values{"namespace": {"staging"}}, []string{ids["humanStaging"], ids["humanBoth"]}},
		{"namespace secret", url.Values{"namespace": {"secret"}}, []string{ids["secret"]}},
		{"object deployment", url.Values{"object": {"apps/Deployment/prod/web"}}, []string{ids["humanProd"], ids["secret"], ids["trigger"]}},
		{"object cluster scoped", url.Values{"object": {"/Node//node-1"}}, []string{ids["humanBoth"]}},
		{"object core pod", url.Values{"object": {"/Pod/staging/p1"}}, []string{ids["humanStaging"]}},
		{"object proposal evidence", url.Values{"object": {"apps/Deployment/prod/web-evidence"}}, []string{ids["humanProd"]}},
		{"object differs in one field", url.Values{"object": {"apps/Deployment/staging/web"}}, nil},
		{"proposal", url.Values{"proposal": {"fix-web"}}, []string{ids["humanProd"]}},
		{"from is inclusive", url.Values{"from": {bothAt}}, []string{ids["humanBoth"], ids["secret"], ids["trigger"]}},
		{"to is inclusive", url.Values{"to": {stagingAt}}, []string{ids["humanProd"], ids["humanStaging"]}},
		{"from and to", url.Values{"from": {stagingAt}, "to": {bothAt}}, []string{ids["humanStaging"], ids["humanBoth"]}},
		{"filters combine", url.Values{"source": {"Human"}, "namespace": {"prod"}, "object": {"/Node//node-1"}}, []string{ids["humanBoth"]}},
	}

	for _, user := range []string{"ann", "admin"} {
		for _, c := range cases {
			want := intersect(c.match, readable[user])
			r, l := in.list(user, c.query)
			if r.Status != http.StatusOK || !sameSet(l.ids(), want) {
				t.Errorf("%s / %s: got %v, want %v (%d %s)", user, c.name, l.ids(), want, r.Status, r.Body)
			}
			if user == "ann" && slices.Contains(l.ids(), hidden) {
				t.Errorf("ann / %s: listed a session GetSession denies", c.name)
			}
		}
	}
	if r, _ := in.get("ann", hidden, ""); r.Status != http.StatusForbidden {
		t.Fatalf("GetSession on the hidden session: %d", r.Status)
	}
}

func intersect(a, b []string) []string {
	var out []string
	for _, x := range a {
		if slices.Contains(b, x) {
			out = append(out, x)
		}
	}
	return out
}

func TestHT38_SummaryObjectsAreTheUnionOfToolCallsSignalsAndProposalsTruncatedAt200(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	sigObj := obj("apps", "Deployment", "prod", "from-signal")
	if _, err := in.S.StartSession(context.Background(), queue.StartInput{
		Input: queue.Input{Source: session.SourceTrigger, Trigger: "t",
			Signal: json.RawMessage(`{"object":{"apiGroup":"apps","kind":"Deployment","namespace":"prod","name":"from-signal"}}`)},
	}); err != nil {
		t.Fatal(err)
	}
	_, c := in.claim("th", 1)
	var many []session.ObjectRef
	for i := range 205 {
		many = append(many, obj("", "Pod", "prod", fmt.Sprintf("pod-%03d", i)))
	}
	evidence := obj("", "Service", "prod", "from-proposal")
	if r := in.appendRecords(c, 1, toolCall([]string{"prod"}, false, many[:100]...), toolCall([]string{"prod"}, false, many[100:]...), proposalCreated("p", evidence)); r.Status != http.StatusOK {
		t.Fatalf("append: %d %s", r.Status, r.Body)
	}

	_, l := in.list("ann", url.Values{"object": {"apps/Deployment/prod/from-signal"}})
	if len(l.Sessions) != 1 {
		t.Fatalf("listed %d", len(l.Sessions))
	}
	s := l.Sessions[0]
	if len(s.Objects) != session.MaxSummaryObjects || !s.ObjectsTruncated {
		t.Fatalf("objects %d truncated %v, want %d and true", len(s.Objects), s.ObjectsTruncated, session.MaxSummaryObjects)
	}
	if s.Objects[0] != sigObj {
		t.Fatalf("first object %v, want the signal's", s.Objects[0])
	}
	_, p := in.get("ann", c.SessionID, "")
	if len(p.Summary.Objects) != len(s.Objects) || !p.Summary.ObjectsTruncated {
		t.Fatalf("GetSession summary differs from the listed one")
	}
	if slices.Contains(s.Objects, evidence) {
		t.Fatal("an object past the cap was kept")
	}
}

func TestListSessions_OrdersByLastActivityAndPagesWithAStableToken(t *testing.T) {
	e := newEnv(t)
	in := e.newInstance()
	var created []string
	for i := range 7 {
		created = append(created, in.seed(fmt.Sprintf("s%d", i)))
		in.env.clock.Advance(time.Second)
	}
	_, all := in.list("ann", nil)
	if len(all.Sessions) != 7 || all.NextPageToken != "" {
		t.Fatalf("one page: %d, token %q", len(all.Sessions), all.NextPageToken)
	}
	for i := 1; i < len(all.Sessions); i++ {
		if all.Sessions[i-1].LastActivityAt < all.Sessions[i].LastActivityAt {
			t.Fatalf("not most recently active first: %v", all.ids())
		}
	}
	if all.Sessions[0].ID != created[6] {
		t.Fatalf("newest first expected, got %v", all.ids())
	}

	_, first := in.list("ann", url.Values{"pageSize": {"3"}})
	if len(first.Sessions) != 3 || first.NextPageToken == "" {
		t.Fatalf("first page %d token %q", len(first.Sessions), first.NextPageToken)
	}

	for _, id := range []string{first.Sessions[2].ID, all.Sessions[5].ID} {
		if r, err := in.S.PostInput(context.Background(), id, queue.Input{Source: session.SourceHuman, User: "ann", Text: "again"}); err != nil {
			t.Fatalf("post: %v %+v", err, r)
		}
		in.env.clock.Advance(time.Second)
	}
	seen := first.ids()
	token := first.NextPageToken
	for token != "" {
		r, p := in.list("ann", url.Values{"pageSize": {"3"}, "pageToken": {token}})
		if r.Status != http.StatusOK {
			t.Fatalf("page: %d %s", r.Status, r.Body)
		}
		seen = append(seen, p.ids()...)
		token = p.NextPageToken
	}
	seenSet := map[string]int{}
	for _, id := range seen {
		seenSet[id]++
		if seenSet[id] > 1 {
			t.Fatalf("%s listed twice across pages: %v", id, seen)
		}
	}
	for _, id := range created {
		if id == all.Sessions[5].ID {
			continue
		}
		if seenSet[id] != 1 {
			t.Fatalf("%s untouched since the first page but missing from the walk: %v", id, seen)
		}
	}
}

func TestListSessions_PageSizeDefaultsAndIsCappedAtTheMaximum(t *testing.T) {
	in := newEnv(t).newInstance().withRead(server.ReadConfig{MaxPageSize: 4})
	for i := range 6 {
		in.seed(fmt.Sprintf("p%d", i))
	}
	if _, l := in.list("ann", url.Values{"pageSize": {"1000"}}); len(l.Sessions) != 4 || l.NextPageToken == "" {
		t.Fatalf("pageSize over the maximum: %d sessions, token %q", len(l.Sessions), l.NextPageToken)
	}
	if _, l := in.list("ann", url.Values{"pageSize": {"2"}}); len(l.Sessions) != 2 {
		t.Fatalf("pageSize 2: %d", len(l.Sessions))
	}
	for _, bad := range []string{"0", "-1", "x"} {
		if r, _ := in.list("ann", url.Values{"pageSize": {bad}}); r.Status != http.StatusBadRequest {
			t.Errorf("pageSize %q: %d", bad, r.Status)
		}
	}
	full := newEnv(t).newInstance()
	for i := range 51 {
		full.seed(fmt.Sprintf("d%d", i))
	}
	if _, l := full.list("ann", nil); len(l.Sessions) != 50 || l.NextPageToken == "" {
		t.Fatalf("default page size: %d, token %q", len(l.Sessions), l.NextPageToken)
	}
}

func TestListSessions_StopsAfterTheAccessReviewCapAndTheTokenResumes(t *testing.T) {
	e := newEnv(t)
	g := e.useGrants()
	g.set("ann", "n0", "n1", "n2", "n3", "n4", "n5", "n6", "n7")
	g.set("bob", "n1", "n3", "n5", "n7")
	in := e.newInstance()
	var all []string
	for i := range 8 {
		all = append(all, in.seed(fmt.Sprintf("s%d", i), toolCall([]string{fmt.Sprintf("n%d", i)}, false)))
		e.clock.Advance(time.Second)
	}
	capped := in.withRead(server.ReadConfig{MaxAccessReviews: 3})

	podReviews := func() int {
		n := 0
		for _, c := range e.access.Calls() {
			if c.ResourceAttributes != nil && c.ResourceAttributes.Resource == "pods" {
				n++
			}
		}
		return n
	}
	var walked []string
	token := ""
	pages := 0
	for {
		q := url.Values{}
		if token != "" {
			q.Set("pageToken", token)
		}
		before := podReviews()
		r, l := capped.list("ann", q)
		if r.Status != http.StatusOK {
			t.Fatalf("%d %s", r.Status, r.Body)
		}
		if made := podReviews() - before; made > 3 {
			t.Fatalf("a request made %d reviews, the cap is 3", made)
		}
		walked = append(walked, l.ids()...)
		pages++
		if token = l.NextPageToken; token == "" {
			break
		}
		if pages > 10 {
			t.Fatal("the walk does not end")
		}
	}
	if pages != 3 || len(walked) != 8 {
		t.Fatalf("%d pages walked %v", pages, walked)
	}
	for i, id := range walked {
		if id != all[7-i] {
			t.Fatalf("walk %v, want newest first %v", walked, all)
		}
	}

	var bobs []string
	token = ""
	for {
		q := url.Values{}
		if token != "" {
			q.Set("pageToken", token)
		}
		_, l := capped.list("bob", q)
		bobs = append(bobs, l.ids()...)
		if token = l.NextPageToken; token == "" {
			break
		}
	}
	if want := []string{all[1], all[3], all[5], all[7]}; !sameSet(bobs, want) {
		t.Fatalf("bob walked %v, want %v: denied sessions must be skipped across pages", bobs, want)
	}
}

func TestListSessions_RefusesWhatItCannotHonour(t *testing.T) {
	in := newEnv(t).newInstance()
	in.seed("x")
	in.seed("y")
	_, first := in.list("ann", url.Values{"pageSize": {"1"}})
	for name, q := range map[string]url.Values{
		"state is gone":               {"state": {"Open"}},
		"unknown parameter":           {"namespaec": {"a"}},
		"repeated parameter":          {"source": {"Human", "Trigger"}},
		"bad source":                  {"source": {"Robot"}},
		"bad time":                    {"from": {"yesterday"}},
		"bad object":                  {"object": {"Deployment/web"}},
		"object without a name":       {"object": {"apps/Deployment/prod/"}},
		"garbage token":               {"pageToken": {"%%%"}},
		"token not made by the API":   {"pageToken": {"e30"}},
		"token for different filters": {"pageToken": {first.NextPageToken}, "namespace": {"a"}},
	} {
		if r, _ := in.list("ann", q); r.Status != http.StatusBadRequest || r.code(t) != "InvalidArgument" {
			t.Errorf("%s: %d %s", name, r.Status, r.Body)
		}
	}
	if r, _ := in.list("ann", url.Values{"pageToken": {first.NextPageToken}, "pageSize": {"1"}}); r.Status != http.StatusOK {
		t.Fatalf("a token with the same filters: %d %s", r.Status, r.Body)
	}
}
