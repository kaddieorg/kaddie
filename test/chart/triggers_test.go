package chart

import (
	"reflect"
	"testing"
	"time"

	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"
	"k8s.io/apimachinery/pkg/runtime"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

// T8.3: the chart installs one SRETrigger, proposal-outcome, and no example
// trigger (those are in docs/triggers).
func TestHT18_ProposalOutcomeIsTheOnlyTriggerTheChartInstalls(t *testing.T) {
	gitopsModes(t, func(t *testing.T, _ bool, args []string) {
		triggers := ofKind(render(t, chartDir, args...), "SRETrigger")
		if len(triggers) != 1 || triggers[0].GetName() != "proposal-outcome" {
			t.Fatalf("rendered %d SRETriggers, want only proposal-outcome", len(triggers))
		}
		got := triggers[0]
		if got.GetNamespace() != "" {
			t.Errorf("namespace %q: an SRETrigger is cluster-scoped", got.GetNamespace())
		}
		if got.GetLabels()["app.kubernetes.io/managed-by"] != "Helm" {
			t.Errorf("labels %v: the trigger is Helm-owned", got.GetLabels())
		}

		var tr v1alpha1.SRETrigger
		if err := runtime.DefaultUnstructuredConverter.FromUnstructured(got.Object, &tr); err != nil {
			t.Fatal(err)
		}
		if tr.Spec.Mode != v1alpha1.TriggerModeActive {
			t.Errorf("mode %q, want Active", tr.Spec.Mode)
		}
		c, err := trigger.Compile(tr.Spec, trigger.Limits{CostLimit: 1000000, Timeout: 100 * time.Millisecond})
		if err != nil {
			t.Fatalf("proposal-outcome does not compile: %v", err)
		}
		if c.Source != trigger.SourceWatch || tr.Spec.Session.Resume != "ProposalSession" || tr.Spec.Watch.Resource != "sreproposals" {
			t.Errorf("source %s, resume %q, resource %q: want a watch on sreproposals that resumes the proposal's session", c.Source, tr.Spec.Session.Resume, tr.Spec.Watch.Resource)
		}

		// The sample is the spec's text (harness §7.4).
		want, _, _ := unstructured.NestedMap(sample(t, "crds", "sretrigger-watch-proposal-outcome.yaml").Object, "spec")
		spec, _, _ := unstructured.NestedMap(got.Object, "spec")
		if !reflect.DeepEqual(spec, want) {
			t.Errorf("spec = %v, want the sample's %v", spec, want)
		}
	})
}

func TestHT18_ProposalOutcomeFollowsItsValueAndSessions(t *testing.T) {
	for name, args := range map[string][]string{
		"disabled":          {"--set", "sessions.triggers.proposalOutcome.enabled=false"},
		"sessions disabled": {"--set", "sessions.enabled=false"},
	} {
		if n := len(ofKind(render(t, chartDir, args...), "SRETrigger")); n != 0 {
			t.Errorf("%s: rendered %d SRETriggers, want none", name, n)
		}
	}
	if _, err := helmTemplate(chartDir, "--set", "sessions.triggers.proposalOutcome.enabled=maybe"); err == nil {
		t.Error("a non-boolean proposalOutcome.enabled was accepted")
	}
}
