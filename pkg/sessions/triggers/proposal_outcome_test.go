package triggers

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
	"sigs.k8s.io/yaml"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/trigger"
)

func outcomeClient(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
}

func newOutcome(c client.Client, enabled bool) *ProposalOutcome {
	return &ProposalOutcome{Client: c, Enabled: enabled, Log: slog.New(slog.NewTextHandler(io.Discard, nil)), Retry: time.Millisecond}
}

func getOutcome(t *testing.T, c client.Client) (*v1alpha1.SRETrigger, error) {
	t.Helper()
	var tr v1alpha1.SRETrigger
	err := c.Get(context.Background(), client.ObjectKey{Name: ProposalOutcomeName}, &tr)
	return &tr, err
}

// T8.3.
func TestHT18_ProposalOutcomeSpecEqualsTheFixture(t *testing.T) {
	raw, err := os.ReadFile(filepath.Join("..", "..", "..", "test", "fixtures", "yaml-samples", "crds", "sretrigger-watch-proposal-outcome.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	var want v1alpha1.SRETrigger
	if err := yaml.UnmarshalStrict(raw, &want); err != nil {
		t.Fatal(err)
	}
	if want.Name != ProposalOutcomeName {
		t.Fatalf("fixture is %q", want.Name)
	}
	if got := ProposalOutcomeSpec(); !reflect.DeepEqual(got, want.Spec) {
		t.Errorf("embedded spec = %+v, want the fixture's %+v", got, want.Spec)
	}
}

func TestHT18_ProposalOutcomeIsCreatedWhenMissing(t *testing.T) {
	c := outcomeClient(t, interceptor.Funcs{})
	if err := newOutcome(c, true).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, err := getOutcome(t, c)
	if err != nil {
		t.Fatal(err)
	}
	if got.Labels["app.kubernetes.io/managed-by"] != "kaddie-sessions" {
		t.Errorf("labels = %v, want managed-by kaddie-sessions", got.Labels)
	}
	if !reflect.DeepEqual(got.Spec, ProposalOutcomeSpec()) {
		t.Errorf("spec = %+v", got.Spec)
	}
}

func TestHT18_ProposalOutcomeLeavesAnEditedOneAlone(t *testing.T) {
	edited := &v1alpha1.SRETrigger{ObjectMeta: metav1.ObjectMeta{Name: ProposalOutcomeName}, Spec: ProposalOutcomeSpec()}
	edited.Spec.Mode = v1alpha1.TriggerModeShadow
	edited.Spec.Controls.Cooldown = "1h"
	c := outcomeClient(t, interceptor.Funcs{}, edited)
	if err := newOutcome(c, true).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
	got, _ := getOutcome(t, c)
	if got.Spec.Mode != v1alpha1.TriggerModeShadow || got.Spec.Controls.Cooldown != "1h" || got.Labels != nil {
		t.Errorf("an operator's edits were overwritten: %+v", got)
	}
}

func TestHT18_ProposalOutcomeDisabledDeletesOnlyTheLabelledOne(t *testing.T) {
	for name, tc := range map[string]struct {
		labels   map[string]string
		wantGone bool
	}{
		"ours":       {map[string]string{"app.kubernetes.io/managed-by": "kaddie-sessions"}, true},
		"operator's": {nil, false},
		"helm's":     {map[string]string{"app.kubernetes.io/managed-by": "Helm"}, false},
	} {
		t.Run(name, func(t *testing.T) {
			c := outcomeClient(t, interceptor.Funcs{}, &v1alpha1.SRETrigger{ObjectMeta: metav1.ObjectMeta{Name: ProposalOutcomeName, Labels: tc.labels}, Spec: ProposalOutcomeSpec()})
			if err := newOutcome(c, false).Reconcile(context.Background()); err != nil {
				t.Fatal(err)
			}
			_, err := getOutcome(t, c)
			if gone := apierrors.IsNotFound(err); gone != tc.wantGone {
				t.Errorf("deleted = %v, want %v (err %v)", gone, tc.wantGone, err)
			}
		})
	}
	if err := newOutcome(outcomeClient(t, interceptor.Funcs{}), false).Reconcile(context.Background()); err != nil {
		t.Errorf("missing trigger while disabled: %v", err)
	}
}

func TestHT18_ProposalOutcomeAlreadyExistsOnCreateIsSuccess(t *testing.T) {
	c := outcomeClient(t, interceptor.Funcs{Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
		return apierrors.NewAlreadyExists(schema.GroupResource{Group: "kaddie.org", Resource: "sretriggers"}, ProposalOutcomeName)
	}})
	if err := newOutcome(c, true).Reconcile(context.Background()); err != nil {
		t.Fatal(err)
	}
}

func TestHT18_ProposalOutcomeRetriesOnError(t *testing.T) {
	for name, enabled := range map[string]bool{"create": true, "delete": false} {
		t.Run(name, func(t *testing.T) {
			fails := 2
			attempts := 0
			boom := func() error {
				attempts++
				if fails > 0 {
					fails--
					return errors.New("api down")
				}
				return nil
			}
			var seed []client.Object
			if !enabled {
				seed = append(seed, &v1alpha1.SRETrigger{ObjectMeta: metav1.ObjectMeta{Name: ProposalOutcomeName, Labels: map[string]string{"app.kubernetes.io/managed-by": "kaddie-sessions"}}, Spec: ProposalOutcomeSpec()})
			}
			c := outcomeClient(t, interceptor.Funcs{
				Create: func(ctx context.Context, w client.WithWatch, o client.Object, opts ...client.CreateOption) error {
					if err := boom(); err != nil {
						return err
					}
					return w.Create(ctx, o, opts...)
				},
				Delete: func(ctx context.Context, w client.WithWatch, o client.Object, opts ...client.DeleteOption) error {
					if err := boom(); err != nil {
						return err
					}
					return w.Delete(ctx, o, opts...)
				},
			}, seed...)
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			newOutcome(c, enabled).Run(ctx)
			if attempts != 3 {
				t.Errorf("attempts = %d, want 3 (two failures, then success)", attempts)
			}
			_, err := getOutcome(t, c)
			if enabled == apierrors.IsNotFound(err) {
				t.Errorf("enabled=%v but Get err = %v", enabled, err)
			}
		})
	}
}

func TestHT18_ProposalOutcomeWhenMatchesEveryOutcomeAndNoOpenProposal(t *testing.T) {
	comp, err := trigger.Compile(ProposalOutcomeSpec(), trigger.Limits{CostLimit: 1_000_000, Timeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	m := func(kv ...any) map[string]any {
		out := map[string]any{}
		for i := 0; i < len(kv); i += 2 {
			out[kv[i].(string)] = kv[i+1]
		}
		return out
	}
	cases := []struct {
		name   string
		status map[string]any
		want   bool
	}{
		{"executed", m("execution", m("phase", "Executed")), true},
		{"partially executed", m("execution", m("phase", "PartiallyExecuted")), true},
		{"execution failed", m("execution", m("phase", "Failed")), true},
		{"execution dismissed", m("execution", m("phase", "Dismissed")), true},
		{"approval dismissed", m("approval", m("phase", "Dismissed")), true},
		{"render failed", m("render", m("phase", "Failed")), true},
		{"pr merged", m("render", m("phase", "Rendered"), "approval", m("phase", "ReadyForPR"), "pr", m("state", "Merged")), true},
		{"pr closed", m("pr", m("state", "Closed")), true},
		{"push failure", m("approval", m("phase", "ReadyForPR"), "pushFailure", m("reason", "BaseTooOld")), true},
		{"no outcome", m(), false},
		{"execution not yet set", m("execution", m()), false},
		{"approved, rendered, pr open", m("render", m("phase", "Rendered"), "approval", m("phase", "ReadyForPR"), "pr", m("state", "Open")), false},
		{"unrenderable", m("render", m("phase", "Unrenderable")), false},
		{"render waiting", m("render", m("phase", "Waiting", "reason", "NoGitCredential")), false},
	}
	now := time.Date(2026, 12, 19, 10, 0, 0, 0, time.UTC)
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			obj := map[string]any{
				"apiVersion": "kaddie.org/v1alpha1", "kind": "SREProposal",
				"metadata": map[string]any{"name": "p", "namespace": "kaddie-system"},
				"spec":     map[string]any{"type": "Git", "sessionId": "ses_1"},
				"status":   c.status,
			}
			got, err := comp.WatchWhen(context.Background(), obj, now)
			if err != nil || got != c.want {
				t.Fatalf("when = %v, %v; want %v", got, err, c.want)
			}
		})
	}
	t.Run("no status", func(t *testing.T) {
		obj := map[string]any{"apiVersion": "kaddie.org/v1alpha1", "kind": "SREProposal", "metadata": map[string]any{"name": "p"}}
		if got, err := comp.WatchWhen(context.Background(), obj, now); err != nil || got {
			t.Fatalf("when = %v, %v; want false", got, err)
		}
	})
}
