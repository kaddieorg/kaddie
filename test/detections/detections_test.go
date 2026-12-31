package detections

import (
	"bufio"
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"

	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/test/internal/testutil"
)

// v1Detections is every detection the release ships: base D1 to D12, HD1 to
// HD9, UD2, UD4, UD5, kaddie-tools TD1 to TD5, Session Store §16.4's flapping
// leadership, and the GitOps detections that read the cluster. GD3 to GD6 read
// the git host and are in hostDetections.
var v1Detections = []string{
	"D1", "D2", "D3", "D4", "D5", "D6", "D7", "D8", "D9", "D10", "D11", "D12",
	"HD1", "HD2", "HD3", "HD4", "HD5", "HD6", "HD7", "HD8", "HD9",
	"TD1", "TD2", "TD3", "TD4", "TD5", "UD2", "UD4", "UD5", "SS16.4",
	"GD1", "GD2", "GD8", "GD9", "GD10",
}

var uuidRE = regexp.MustCompile(`^[0-9a-f]{8}-[0-9a-f]{4}-4[0-9a-f]{3}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$`)

func sigmaRules(t *testing.T) map[string]*Rule {
	t.Helper()
	files, err := filepath.Glob(testutil.Path("deploy", "detections", "sigma", "*.yml"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no Sigma rules (%v)", err)
	}
	out := map[string]*Rule{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		r, err := Parse(raw)
		if err != nil {
			t.Fatalf("%s: %v", filepath.Base(f), err)
		}
		out[filepath.Base(f)] = r
	}
	return out
}

func specID(t *testing.T, r *Rule) string {
	t.Helper()
	for _, tag := range r.Tags {
		if id, ok := strings.CutPrefix(tag, "kaddie."); ok {
			return strings.ToUpper(id)
		}
	}
	t.Fatalf("%s has no kaddie.<id> tag", r.Title)
	return ""
}

func TestSigma_EveryRuleHasTheSigmaFieldsAndNamesItsSpecID(t *testing.T) {
	ids := map[string]string{}
	for file, r := range sigmaRules(t) {
		if !uuidRE.MatchString(r.ID) {
			t.Errorf("%s: id %q is not a UUID", file, r.ID)
		}
		if other, dup := ids[r.ID]; dup {
			t.Errorf("%s and %s share the id %s", file, other, r.ID)
		}
		ids[r.ID] = file
		spec := specID(t, r)
		if !strings.HasPrefix(r.Title, spec+" ") {
			t.Errorf("%s: the title %q does not start with its spec ID %s", file, r.Title, spec)
		}
		if !slices.Contains(v1Detections, spec) {
			t.Errorf("%s: %s is not a v1 detection", file, spec)
		}
		if r.Status == "" || r.Description == "" || r.LogSource.Product == "" || r.LogSource.Service == "" || len(r.FalsePositives) == 0 {
			t.Errorf("%s: needs status, description, logsource product and service, and falsepositives", file)
		}
		if !slices.Contains([]string{"informational", "low", "medium", "high", "critical"}, r.Level) {
			t.Errorf("%s: level %q", file, r.Level)
		}
		if len(r.References) == 0 {
			t.Errorf("%s: no references", file)
		}
	}
}

func TestDetections_EveryV1DetectionHasARuleAndNothingElseDoes(t *testing.T) {
	have := map[string]string{}
	for file, r := range sigmaRules(t) {
		have[specID(t, r)] = file
	}
	raw, err := os.ReadFile(testutil.Path("deploy", "detections", "prometheus", "kaddie-rules.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var rf struct {
		Groups []struct {
			Rules []struct {
				Alert  string            `json:"alert"`
				Labels map[string]string `json:"labels"`
			} `json:"rules"`
		} `json:"groups"`
	}
	if err := yaml.Unmarshal(raw, &rf); err != nil {
		t.Fatal(err)
	}
	for _, g := range rf.Groups {
		for _, r := range g.Rules {
			for _, id := range strings.Split(r.Labels["spec"], ",") {
				have[strings.TrimSpace(id)] = r.Alert
			}
		}
	}
	for _, id := range v1Detections {
		if have[id] == "" {
			t.Errorf("no rule implements %s", id)
		}
	}
	for id, by := range have {
		if !slices.Contains(v1Detections, id) {
			t.Errorf("%s implements %s, which is not a v1 detection", by, id)
		}
	}
}

func readFixtures(t *testing.T, dir string) (map[string]map[string]any, map[string][]string) {
	t.Helper()
	files, err := filepath.Glob(filepath.Join(dir, "*.json"))
	if err != nil || len(files) == 0 {
		t.Fatalf("no fixtures in %s (%v)", dir, err)
	}
	events := map[string]map[string]any{}
	for _, f := range files {
		raw, err := os.ReadFile(f)
		if err != nil {
			t.Fatal(err)
		}
		var e map[string]any
		if err := json.Unmarshal(raw, &e); err != nil {
			t.Fatalf("%s: %v", f, err)
		}
		events[strings.TrimSuffix(filepath.Base(f), ".json")] = e
	}
	raw, err := os.ReadFile(filepath.Join(dir, "expect.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var expect map[string][]string
	if err := yaml.Unmarshal(raw, &expect); err != nil {
		t.Fatal(err)
	}
	return events, expect
}

// fired returns the spec IDs of the rules over the logsource that match.
func fired(t *testing.T, rules map[string]*Rule, product, service string, event map[string]any) []string {
	t.Helper()
	var ids []string
	for _, r := range rules {
		if r.LogSource.Product == product && r.LogSource.Service == service && r.Match(event) {
			if id := specID(t, r); !slices.Contains(ids, id) {
				ids = append(ids, id)
			}
		}
	}
	slices.Sort(ids)
	return ids
}

// Events captured from the kind cluster (hack/auditfixtures): the planted and
// the real events that must fire a rule do, and the ones the normal flow of
// Checkpoint 6 writes fire nothing.
func TestSigma_AuditRulesFireOnTheEventsTheyDescribeAndNotOnTheNormalFlow(t *testing.T) {
	rules := sigmaRules(t)
	events, expect := readFixtures(t, testutil.Path("test", "detections", "testdata", "audit"))
	if len(events) != len(expect) {
		t.Fatalf("%d fixtures but %d expectations", len(events), len(expect))
	}
	firedBy := map[string]bool{}
	normal := 0
	for name, e := range events {
		want, ok := expect[name]
		if !ok {
			t.Errorf("fixture %s has no expectation", name)
			continue
		}
		slices.Sort(want)
		got := fired(t, rules, "kubernetes", "audit", e)
		if !slices.Equal(got, want) {
			t.Errorf("%s fires %v, want %v", name, got, want)
		}
		for _, id := range got {
			firedBy[id] = true
		}
		if strings.HasPrefix(name, "normal-") {
			normal++
		}
	}
	if normal < 8 {
		t.Errorf("%d normal-flow fixtures, want at least 8", normal)
	}
	for _, r := range rules {
		if id := specID(t, r); r.LogSource.Product == "kubernetes" && !strings.HasPrefix(id, "GD") && !firedBy[id] {
			t.Errorf("no fixture fires %s (%s)", specID(t, r), r.Title)
		}
	}
}

// kaddie-sessions' own audit lines (Session Store §16.3), captured from the
// e2e stack's pod log by the T31 run.
func TestSigma_SessionsRulesFireOnForeignActorsAndNotOnTheNormalFlow(t *testing.T) {
	rules := sigmaRules(t)
	path := testutil.Path("test", "detections", "testdata", "sessions", "audit.jsonl")
	f, err := os.Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var normal, started, claimed int
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 1<<20), 16<<20)
	for sc.Scan() {
		var line map[string]any
		if err := json.Unmarshal(sc.Bytes(), &line); err != nil {
			t.Fatal(err)
		}
		if got := fired(t, rules, "kaddie", "kaddie-sessions", line); len(got) != 0 {
			t.Errorf("the normal flow fires %v on %s", got, sc.Bytes())
		}
		normal++
		switch line["event"] {
		case "session.started":
			started++
		case "run.claimed":
			claimed++
		}
	}
	if started == 0 || claimed == 0 {
		t.Fatalf("the capture holds %d session.started and %d run.claimed lines of %d: the normal flow was not exercised", started, claimed, normal)
	}

	// The same lines with a foreign actor fire HD1.
	for _, tc := range []struct {
		name  string
		line  string
		fires bool
	}{
		{"a session started by a service account", `{"audit":true,"event":"session.started","actor":"system:serviceaccount:kaddie-system:kaddie-agent"}`, true},
		{"a session started by an unknown actor", `{"audit":true,"event":"session.started","actor":"bob"}`, true},
		{"a session started by a human", `{"audit":true,"event":"session.started","actor":"human:oidc:alice@example.com"}`, false},
		{"a session started by a trigger", `{"audit":true,"event":"session.started","actor":"trigger:crashloop"}`, false},
		{"a run claimed by a human's token", `{"audit":true,"event":"run.claimed","actor":"human:oidc:alice@example.com"}`, true},
		{"a run claimed by the agent", `{"audit":true,"event":"run.claimed","actor":"system:serviceaccount:kaddie-system:kaddie-agent"}`, false},
		{"a message from anyone", `{"audit":true,"event":"session.message","actor":"bob"}`, false},
	} {
		var line map[string]any
		if err := json.NewDecoder(bytes.NewBufferString(tc.line)).Decode(&line); err != nil {
			t.Fatal(err)
		}
		got := fired(t, rules, "kaddie", "kaddie-sessions", line)
		if (len(got) > 0) != tc.fires {
			t.Errorf("%s: fires %v, want fires=%v", tc.name, got, tc.fires)
		}
	}
}
