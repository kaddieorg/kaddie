package gitproposal_test

import (
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/gitproposal"
	"github.com/kaddieorg/kaddie/pkg/gitproposal/conformance"
)

func create(path, content string) []v1alpha1.GitEdit {
	return []v1alpha1.GitEdit{{Path: path, Operation: v1alpha1.EditOperationCreate, Content: &content}}
}

func reasons(findings []gitproposal.Finding) []gitproposal.Reason {
	var out []gitproposal.Reason
	for _, f := range findings {
		out = append(out, f.Reason)
	}
	return out
}

func TestPathLength(t *testing.T) {
	longest := strings.Repeat("é/", 511) + "ab"
	for path, want := range map[string][]gitproposal.Reason{
		longest:       nil,
		longest + "c": {gitproposal.NonCanonicalPath},
	} {
		edits := create(path, "a: 1\n")
		if got := reasons(gitproposal.Evaluate(edits)); !slices.Equal(got, want) {
			t.Errorf("%d bytes: findings %v, want %v", len(path), got, want)
		}
		_, err := gitproposal.Apply(edits, conformance.Base{})
		var refused *gitproposal.EditError
		if got := errors.As(err, &refused) && refused.Reason == gitproposal.InvalidPath; got != (want != nil) {
			t.Errorf("%d bytes: err = %v", len(path), err)
		}
	}
}

func TestTextSize(t *testing.T) {
	registered := []v1alpha1.Repository{{Name: "r"}}
	for size, want := range map[int][]gitproposal.Reason{
		65536: nil,
		65537: {gitproposal.Malformed},
	} {
		g := &v1alpha1.GitProposal{Repository: "r", BaseSHA: strings.Repeat("a", 64), Edits: create("a.txt", strings.Repeat("a", size))}
		if got := reasons(gitproposal.Validate(g, registered)); !slices.Equal(got, want) {
			t.Errorf("%d bytes: findings %v, want %v", size, got, want)
		}
	}
}

// The largest inputs an edit can hold end at a limit, not at the test's
// timeout or in a stack overflow.
func TestHostileContentIsReadQuickly(t *testing.T) {
	const size = 65536
	for name, content := range map[string]string{
		"flow lists":      strings.Repeat("[", size),
		"closed lists":    strings.Repeat("[", size/2) + strings.Repeat("]", size/2),
		"JSON objects":    strings.Repeat(`{"a":`, size/6-1) + "1" + strings.Repeat("}", size/6-1),
		"block lists":     strings.Repeat("- ", size/2),
		"flow maps":       strings.Repeat("{a: ", size/4),
		"nested aliases":  "a: &a {b: [*a, *a, *a, *a]}\n",
		"merge aliases":   "a: &a {k: v}\n" + strings.Repeat("b: &a {<<: *a}\n---\na: &a {k: v}\n", size/64),
		"many documents":  strings.Repeat("---\n", size/4),
		"complex key":     "? {a: [b]}\n: c\n",
		"an unknown name": "a: *nope\n",
	} {
		t.Run(name, func(t *testing.T) {
			start := time.Now()
			edits := create("a.yaml", content)
			gitproposal.Evaluate(edits)
			changes, err := gitproposal.Apply(edits, conformance.Base{})
			if err != nil {
				t.Fatal(err)
			}
			gitproposal.Manifests(changes[0], nil)
			if took := time.Since(start); took > 10*time.Second {
				t.Errorf("took %s", took)
			}
		})
	}
}

type failingBase struct{ conformance.Base }

var errDisk = errors.New("disk failed")

func (failingBase) Read(string) (string, error) { return "", errDisk }

func TestABaseThatFailsIsNotAnEditThatDoesNotApply(t *testing.T) {
	_, err := gitproposal.Apply([]v1alpha1.GitEdit{{Path: "a", Operation: v1alpha1.EditOperationDelete}},
		failingBase{conformance.Base{Files: map[string]string{"a": ""}}})
	if !errors.Is(err, errDisk) || errors.As(err, new(*gitproposal.EditError)) {
		t.Errorf("err = %v, want the base's error", err)
	}
}

func TestCanPush(t *testing.T) {
	now := time.Date(2026, 11, 11, 10, 0, 0, 0, time.UTC)
	hasCredential := func(url string) bool { return url == "https://git.example.com/org/r.git" }
	for _, tc := range []struct {
		name   string
		expiry time.Duration
		change func(*v1alpha1.SREConfig, *v1alpha1.SREProposal)
		want   []gitproposal.Refusal
	}{
		{name: "approved"},
		{name: "within its expiry", expiry: 2 * time.Hour},
		{name: "expired", expiry: time.Hour, want: []gitproposal.Refusal{gitproposal.Expired}},
		{name: "paused", change: func(c *v1alpha1.SREConfig, _ *v1alpha1.SREProposal) { c.Spec.Mode = v1alpha1.ModeExecutionPaused }, want: []gitproposal.Refusal{gitproposal.ExecutionPaused}},
		{name: "halted", change: func(c *v1alpha1.SREConfig, _ *v1alpha1.SREProposal) { c.Spec.Mode = v1alpha1.ModeHalted }, want: []gitproposal.Refusal{gitproposal.Halted}},
		{name: "unknown mode", change: func(c *v1alpha1.SREConfig, _ *v1alpha1.SREProposal) { c.Spec.Mode = "enabled" }, want: []gitproposal.Refusal{gitproposal.Halted}},
		{name: "an Api proposal", change: func(_ *v1alpha1.SREConfig, p *v1alpha1.SREProposal) { p.Spec.Type = v1alpha1.ProposalTypeAPI }, want: []gitproposal.Refusal{gitproposal.NotGit}},
		{name: "no git block", change: func(_ *v1alpha1.SREConfig, p *v1alpha1.SREProposal) { p.Spec.Git = nil }, want: []gitproposal.Refusal{gitproposal.NotGit}},
		{name: "undecided", change: func(_ *v1alpha1.SREConfig, p *v1alpha1.SREProposal) { p.Status.Approval = nil }, want: []gitproposal.Refusal{gitproposal.NotApproved}},
		{name: "dismissed", change: func(_ *v1alpha1.SREConfig, p *v1alpha1.SREProposal) {
			p.Status.Approval.Phase = v1alpha1.ApprovalPhaseDismissed
		}, want: []gitproposal.Refusal{gitproposal.NotApproved}},
		{name: "approved by nobody", change: func(_ *v1alpha1.SREConfig, p *v1alpha1.SREProposal) { p.Status.Approval.ActedBy = "" }, want: []gitproposal.Refusal{gitproposal.NotApproved}},
		{name: "has a pull request", change: func(_ *v1alpha1.SREConfig, p *v1alpha1.SREProposal) { p.Status.PR = &v1alpha1.PRStatus{} }, want: []gitproposal.Refusal{gitproposal.AlreadyPushed}},
		{name: "failed to push before", change: func(_ *v1alpha1.SREConfig, p *v1alpha1.SREProposal) {
			p.Status.PushFailure = &v1alpha1.PushFailure{}
		}, want: []gitproposal.Refusal{gitproposal.PushFailed}},
		{name: "unregistered repository", change: func(c *v1alpha1.SREConfig, _ *v1alpha1.SREProposal) { c.Spec.Repositories = nil }, want: []gitproposal.Refusal{gitproposal.RepositoryNotRegistered}},
		{name: "no credential for the host", change: func(c *v1alpha1.SREConfig, _ *v1alpha1.SREProposal) {
			c.Spec.Repositories[0].URL = "https://other.example.com/org/r.git"
		}, want: []gitproposal.Refusal{gitproposal.NoGitCredential}},
		{name: "several at once", change: func(c *v1alpha1.SREConfig, p *v1alpha1.SREProposal) {
			c.Spec.Mode = v1alpha1.ModeHalted
			p.Status.Approval = nil
		}, want: []gitproposal.Refusal{gitproposal.Halted, gitproposal.NotApproved}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			cfg := &v1alpha1.SREConfig{Spec: v1alpha1.SREConfigSpec{Mode: v1alpha1.ModeEnabled,
				Repositories: []v1alpha1.Repository{{Name: "r", URL: "https://git.example.com/org/r.git"}}}}
			p := &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{CreationTimestamp: metav1.NewTime(now.Add(-time.Hour))}}
			p.Spec.Type = v1alpha1.ProposalTypeGit
			p.Spec.Git = &v1alpha1.GitProposal{Repository: "r"}
			p.Status.Approval = &v1alpha1.ApprovalStatus{Phase: v1alpha1.ApprovalPhaseReadyForPR, ActedBy: "alice@example.com"}
			if tc.change != nil {
				tc.change(cfg, p)
			}
			if got := gitproposal.CanPush(cfg, p, tc.expiry, now, hasCredential); !slices.Equal(got, tc.want) {
				t.Errorf("got %v, want %v", got, tc.want)
			}
		})
	}
	missing := gitproposal.CanPush(nil, &v1alpha1.SREProposal{}, 0, now, hasCredential)
	if !slices.Contains(missing, gitproposal.Halted) {
		t.Errorf("a missing SREConfig gives %v, want Halted", missing)
	}
}
