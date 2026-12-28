package retention

import (
	"context"
	"go/parser"
	"go/token"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus/testutil"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	v1 "github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
)

var (
	t0        = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	retention = 72 * time.Hour
	expiry    = 24 * time.Hour
)

func ts(t time.Time) *metav1.Time { m := metav1.NewTime(t); return &m }

func proposal(name string, created time.Time, mutate func(*v1.SREProposal)) *v1.SREProposal {
	p := &v1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{
			Name: name, Namespace: Namespace, UID: types.UID("uid-" + name),
			CreationTimestamp: metav1.NewTime(created),
		},
		Spec: v1.SREProposalSpec{Type: v1.ProposalTypeAPI},
	}
	if mutate != nil {
		mutate(p)
	}
	return p
}

func execution(phase v1.ExecutionPhase, at time.Time) func(*v1.SREProposal) {
	return func(p *v1.SREProposal) {
		p.Status.Execution = &v1.ExecutionStatus{Phase: phase, ActedAt: ts(at)}
	}
}

func TestT46_ClosedAt(t *testing.T) {
	created := t0.Add(-100 * time.Hour)
	closedAt := t0.Add(-10 * time.Hour)
	statusWrite := t0.Add(-5 * time.Hour)
	withStatusWrite := func(p *v1.SREProposal) {
		p.ManagedFields = []metav1.ManagedFieldsEntry{
			{Manager: "spec", Operation: metav1.ManagedFieldsOperationUpdate, Time: ts(t0.Add(-90 * time.Hour))},
			{Manager: "git-adapter", Operation: metav1.ManagedFieldsOperationUpdate, Subresource: "status", Time: ts(statusWrite)},
		}
	}
	compose := func(fs ...func(*v1.SREProposal)) func(*v1.SREProposal) {
		return func(p *v1.SREProposal) {
			for _, f := range fs {
				f(p)
			}
		}
	}

	tests := []struct {
		name       string
		mutate     func(*v1.SREProposal)
		expiry     time.Duration
		wantClosed bool
		wantAt     time.Time
		wantReason Reason
	}{
		{"open, no status", nil, 0, false, time.Time{}, ""},
		{"open, expiry not reached", nil, 200 * time.Hour, false, time.Time{}, ""},
		{"Executed", execution("Executed", closedAt), 0, true, closedAt, ReasonExecuted},
		{"partially executed", execution("PartiallyExecuted", closedAt), 0, true, closedAt, ReasonPartiallyExecuted},
		{"Failed", execution("Failed", closedAt), 0, true, closedAt, ReasonFailed},
		{"api dismissed", execution("Dismissed", closedAt), 0, true, closedAt, ReasonDismissed},
		{"execution block without a phase is open", func(p *v1.SREProposal) {
			p.Status.Execution = &v1.ExecutionStatus{ActedBy: "alice@example.com"}
		}, 0, false, time.Time{}, ""},
		{"git approval dismissed", func(p *v1.SREProposal) {
			p.Status.Approval = &v1.ApprovalStatus{Phase: v1.ApprovalPhaseDismissed, ActedAt: ts(closedAt)}
		}, 0, true, closedAt, ReasonDismissed},
		{"git ready for PR is open", func(p *v1.SREProposal) {
			p.Status.Approval = &v1.ApprovalStatus{Phase: v1.ApprovalPhaseReadyForPR, ActedAt: ts(closedAt)}
		}, 0, false, time.Time{}, ""},
		{"PR open is open", func(p *v1.SREProposal) {
			p.Status.PR = &v1.PRStatus{State: v1.PRStateOpen}
		}, 0, false, time.Time{}, ""},
		{"PR merged, timed by the status write", compose(withStatusWrite, func(p *v1.SREProposal) {
			p.Status.PR = &v1.PRStatus{State: v1.PRStateMerged}
		}), 0, true, statusWrite, ReasonPRMerged},
		{"PR closed, timed by the status write", compose(withStatusWrite, func(p *v1.SREProposal) {
			p.Status.PR = &v1.PRStatus{State: v1.PRStateClosed}
		}), 0, true, statusWrite, ReasonPRClosed},
		{"PR merged with no managed fields falls back to creation", func(p *v1.SREProposal) {
			p.Status.PR = &v1.PRStatus{State: v1.PRStateMerged}
		}, 0, true, created, ReasonPRMerged},
		{"outcome without a time uses the status write", compose(withStatusWrite, func(p *v1.SREProposal) {
			p.Status.Execution = &v1.ExecutionStatus{Phase: "Executed"}
		}), 0, true, statusWrite, ReasonExecuted},
		{"push failure", func(p *v1.SREProposal) {
			p.Status.PushFailure = &v1.PushFailure{Reason: "BaseTooOld", At: ts(closedAt)}
		}, 0, true, closedAt, ReasonPushFailure},
		{"Expired", nil, expiry, true, created.Add(expiry), ReasonExpired},
		{"expiry exactly now", nil, t0.Sub(created), true, t0, ReasonExpired},
		{"outcome before expiry wins", execution("Executed", closedAt), 100 * time.Hour, true, closedAt, ReasonExecuted},
		{"expiry before a late outcome wins", execution("Executed", t0.Add(-time.Hour)), expiry, true, created.Add(expiry), ReasonExpired},
		{"expiry zero never expires", nil, 0, false, time.Time{}, ""},
		{"negative expiry never expires", nil, -time.Hour, false, time.Time{}, ""},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			p := proposal("p", created, tc.mutate)
			at, reason, closed := ClosedAt(p, tc.expiry, t0)
			if closed != tc.wantClosed || reason != tc.wantReason || !at.Equal(tc.wantAt) {
				t.Fatalf("ClosedAt = (%s, %q, %v), want (%s, %q, %v)", at, reason, closed, tc.wantAt, tc.wantReason, tc.wantClosed)
			}
		})
	}
}

func TestT46_ClosedAtIgnoresRisk(t *testing.T) {
	p := secretPatchProposal("risky", t0.Add(-1000*time.Hour))
	for _, exp := range []time.Duration{0, 24 * 365 * time.Hour} {
		if _, _, closed := ClosedAt(p, exp, t0); closed {
			t.Fatalf("open high-risk proposal reported closed with expiry %s", exp)
		}
	}
}

func secretPatchProposal(name string, created time.Time) *v1.SREProposal {
	return proposal(name, created, func(p *v1.SREProposal) {
		p.Spec.API = &v1.APIProposal{Requests: []v1.APIRequest{{RequestFields: v1.RequestFields{
			Verb: "patch", APIVersion: "v1", Resource: "secrets", Namespace: "payments", Name: "db",
			PatchType: v1.PatchTypeMergePatch, Body: `{"data":{"password":"eA=="}}`,
		}}}}
	})
}

func fakeClient(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) client.Client {
	t.Helper()
	s := runtime.NewScheme()
	if err := v1.AddToScheme(s); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(s).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
}

func kept(t *testing.T, c client.Client) map[string]bool {
	t.Helper()
	var list v1.SREProposalList
	if err := c.List(context.Background(), &list); err != nil {
		t.Fatal(err)
	}
	out := map[string]bool{}
	for _, p := range list.Items {
		out[p.Name] = true
	}
	return out
}

func pass(c client.Client, now time.Time, ret, exp time.Duration) *Proposals {
	return &Proposals{Client: c, Retention: ret, Expiry: exp, Deleted: NewDeletedCounter(), Now: func() time.Time { return now }}
}

func TestT46_PassDeletesEveryClosureKindAfterRetention(t *testing.T) {
	old := t0.Add(-1000 * time.Hour)
	closed := t0.Add(-retention - time.Hour)
	objs := []client.Object{
		proposal("Executed", old, execution("Executed", closed)),
		proposal("partial", old, execution("PartiallyExecuted", closed)),
		proposal("Failed", old, execution("Failed", closed)),
		proposal("Dismissed", old, execution("Dismissed", closed)),
		proposal("approval-dismissed", old, func(p *v1.SREProposal) {
			p.Status.Approval = &v1.ApprovalStatus{Phase: v1.ApprovalPhaseDismissed, ActedAt: ts(closed)}
		}),
		proposal("push-failure", old, func(p *v1.SREProposal) {
			p.Status.PushFailure = &v1.PushFailure{At: ts(closed)}
		}),
		proposal("Expired", t0.Add(-retention-expiry-time.Hour), nil),
	}
	r := pass(fakeClient(t, interceptor.Funcs{}, objs...), t0, retention, expiry)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != len(objs) || res.AlreadyGone != 0 {
		t.Fatalf("result = %+v, want %d deleted", res, len(objs))
	}
	if left := kept(t, r.Client); len(left) != 0 {
		t.Fatalf("left behind: %v", left)
	}
}

func TestT46_PassNeverDeletesOpenProposals(t *testing.T) {
	ancient := t0.Add(-100000 * time.Hour)
	for _, exp := range []time.Duration{0, 24 * time.Hour * 365 * 100} {
		objs := []client.Object{
			proposal("open", ancient, nil),
			proposal("ready", ancient, func(p *v1.SREProposal) {
				p.Status.Approval = &v1.ApprovalStatus{Phase: v1.ApprovalPhaseReadyForPR}
			}),
			proposal("pr-open", ancient, func(p *v1.SREProposal) {
				p.Status.PR = &v1.PRStatus{State: v1.PRStateOpen}
			}),
			secretPatchProposal("high-risk", ancient),
		}
		r := pass(fakeClient(t, interceptor.Funcs{}, objs...), t0, 0, exp)
		res, err := r.Run(context.Background())
		if err != nil {
			t.Fatal(err)
		}
		if res.Deleted != 0 || len(kept(t, r.Client)) != len(objs) {
			t.Fatalf("expiry %s: result %+v, kept %v; open proposals must all stay", exp, res, kept(t, r.Client))
		}
	}
}

func TestT46_PassKeepsOpenHighRiskProposalAmongClosedOnes(t *testing.T) {
	closed := t0.Add(-1000 * time.Hour)
	risky := secretPatchProposal("secret-patch", closed)
	done := secretPatchProposal("secret-patch-dismissed", closed)
	execution("Dismissed", closed)(done)
	r := pass(fakeClient(t, interceptor.Funcs{}, risky, done), t0, retention, 0)
	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	got := kept(t, r.Client)
	if !got["secret-patch"] || got["secret-patch-dismissed"] {
		t.Fatalf("kept = %v, want only the open Secret-patching proposal", got)
	}
}

func TestT46_RetentionBoundaryIsExact(t *testing.T) {
	closed := t0.Add(-retention)
	for _, tc := range []struct {
		name string
		now  time.Time
		gone bool
	}{
		{"one nanosecond early", t0.Add(-time.Nanosecond), false},
		{"exactly at the boundary", t0, true},
		{"one nanosecond late", t0.Add(time.Nanosecond), true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := pass(fakeClient(t, interceptor.Funcs{}, proposal("p", t0.Add(-1000*time.Hour), execution("Executed", closed))), tc.now, retention, 0)
			if _, err := r.Run(context.Background()); err != nil {
				t.Fatal(err)
			}
			if got := !kept(t, r.Client)["p"]; got != tc.gone {
				t.Fatalf("deleted = %v, want %v", got, tc.gone)
			}
		})
	}
}

func TestT46_ZeroRetentionDeletesClosedAtOnce(t *testing.T) {
	r := pass(fakeClient(t, interceptor.Funcs{},
		proposal("closed", t0.Add(-time.Hour), execution("Failed", t0)),
		proposal("open", t0.Add(-time.Hour), nil)), t0, 0, 0)
	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got := kept(t, r.Client); got["closed"] || !got["open"] {
		t.Fatalf("kept = %v", got)
	}
}

func TestT46_ExpiryPlusRetention(t *testing.T) {
	created := t0.Add(-expiry - retention)
	r := pass(fakeClient(t, interceptor.Funcs{}, proposal("p", created, nil)), t0.Add(-time.Nanosecond), retention, expiry)
	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if !kept(t, r.Client)["p"] {
		t.Fatal("deleted before creation+expiry+retention")
	}
	r.Now = func() time.Time { return t0 }
	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if kept(t, r.Client)["p"] {
		t.Fatal("kept at creation+expiry+retention")
	}
}

// serverUIDPrecondition makes the fake client enforce Preconditions.UID as
// the API server does; the fake only checks resourceVersion preconditions.
func serverUIDPrecondition(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
	o := &client.DeleteOptions{}
	o.ApplyOptions(opts)
	if o.Preconditions != nil && o.Preconditions.UID != nil {
		live := &v1.SREProposal{}
		if err := c.Get(ctx, client.ObjectKeyFromObject(obj), live); err != nil {
			return err
		}
		if live.UID != *o.Preconditions.UID {
			return apierrors.NewConflict(v1.GroupVersion.WithResource("sreproposals").GroupResource(), obj.GetName(), nil)
		}
	}
	return c.Delete(ctx, obj, opts...)
}

func TestT46_UIDMismatchIsNotDeleted(t *testing.T) {
	closed := t0.Add(-1000 * time.Hour)
	stale := interceptor.Funcs{
		Delete: serverUIDPrecondition,
		List: func(ctx context.Context, c client.WithWatch, list client.ObjectList, opts ...client.ListOption) error {
			if err := c.List(ctx, list, opts...); err != nil {
				return err
			}
			items := list.(*v1.SREProposalList).Items
			for i := range items {
				items[i].UID = "an-earlier-incarnation"
			}
			return nil
		},
	}
	r := pass(fakeClient(t, stale, proposal("p", closed, execution("Executed", closed))), t0, retention, 0)
	res, err := r.Run(context.Background())
	if err != nil {
		t.Fatalf("a precondition conflict must not be an error: %v", err)
	}
	if res.Deleted != 0 || res.AlreadyGone != 1 || !kept(t, r.Client)["p"] {
		t.Fatalf("result %+v, kept %v; a replaced proposal must stay", res, kept(t, r.Client))
	}
	if n := testutil.CollectAndCount(r.Deleted); n != 0 {
		t.Fatalf("%d counter series after a conflict, want none", n)
	}
}

func TestT46_DeleteSendsUIDPrecondition(t *testing.T) {
	closed := t0.Add(-1000 * time.Hour)
	var got *types.UID
	spy := interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		o := &client.DeleteOptions{}
		o.ApplyOptions(opts)
		if o.Preconditions != nil {
			got = o.Preconditions.UID
		}
		return c.Delete(ctx, obj, opts...)
	}}
	r := pass(fakeClient(t, spy, proposal("p", closed, execution("Executed", closed))), t0, retention, 0)
	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got == nil || *got != "uid-p" {
		t.Fatalf("precondition UID = %v, want uid-p", got)
	}
}

func TestT46_NotFoundIsAlreadyGone(t *testing.T) {
	closed := t0.Add(-1000 * time.Hour)
	gone := interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		return apierrors.NewNotFound(v1.GroupVersion.WithResource("sreproposals").GroupResource(), obj.GetName())
	}}
	r := pass(fakeClient(t, gone, proposal("p", closed, execution("Executed", closed))), t0, retention, 0)
	res, err := r.Run(context.Background())
	if err != nil || res.Deleted != 0 || res.AlreadyGone != 1 {
		t.Fatalf("result %+v err %v, want one already gone and no error", res, err)
	}
}

func TestT46_OtherDeleteErrorsDoNotStopThePass(t *testing.T) {
	closed := t0.Add(-1000 * time.Hour)
	flaky := interceptor.Funcs{Delete: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.DeleteOption) error {
		if obj.GetName() == "a" {
			return apierrors.NewInternalError(context.DeadlineExceeded)
		}
		return c.Delete(ctx, obj, opts...)
	}}
	r := pass(fakeClient(t, flaky,
		proposal("a", closed, execution("Executed", closed)),
		proposal("b", closed, execution("Executed", closed))), t0, retention, 0)
	res, err := r.Run(context.Background())
	if err == nil || !strings.Contains(err.Error(), "sreproposal a") {
		t.Fatalf("err = %v, want the failed delete of a", err)
	}
	if res.Deleted != 1 || kept(t, r.Client)["b"] || !kept(t, r.Client)["a"] {
		t.Fatalf("result %+v, kept %v", res, kept(t, r.Client))
	}
}

func TestT46_CounterLabelsByReason(t *testing.T) {
	old := t0.Add(-1000 * time.Hour)
	objs := []client.Object{
		proposal("e1", old, execution("Executed", old)),
		proposal("e2", old, execution("Executed", old)),
		proposal("f", old, execution("Failed", old)),
		proposal("push", old, func(p *v1.SREProposal) { p.Status.PushFailure = &v1.PushFailure{At: ts(old)} }),
		proposal("exp", old, nil),
		proposal("open", t0, nil),
	}
	r := pass(fakeClient(t, interceptor.Funcs{}, objs...), t0, retention, expiry)
	if _, err := r.Run(context.Background()); err != nil {
		t.Fatal(err)
	}
	want := map[Reason]float64{ReasonExecuted: 2, ReasonFailed: 1, ReasonPushFailure: 1, ReasonExpired: 1}
	for _, reason := range Reasons {
		if got := testutil.ToFloat64(r.Deleted.WithLabelValues(string(reason))); got != want[reason] {
			t.Errorf("reason %q = %v, want %v", reason, got, want[reason])
		}
	}
	if n := testutil.CollectAndCount(r.Deleted); n != len(Reasons) {
		t.Errorf("%d series, want %d", n, len(Reasons))
	}
}

func TestT46_RunValidatesDependenciesAndRetention(t *testing.T) {
	c := fakeClient(t, interceptor.Funcs{})
	for name, r := range map[string]*Proposals{
		"no client":          {Deleted: NewDeletedCounter()},
		"no counter":         {Client: c},
		"negative retention": {Client: c, Deleted: NewDeletedCounter(), Retention: -time.Second},
	} {
		if _, err := r.Run(context.Background()); err == nil {
			t.Errorf("%s: want an error", name)
		}
	}
}

func TestT46_PassIgnoresOtherNamespaces(t *testing.T) {
	closed := t0.Add(-1000 * time.Hour)
	other := proposal("p", closed, execution("Executed", closed))
	other.Namespace = "default"
	r := pass(fakeClient(t, interceptor.Funcs{}, other), t0, retention, 0)
	if res, err := r.Run(context.Background()); err != nil || res.Deleted != 0 {
		t.Fatalf("result %+v err %v", res, err)
	}
}

func TestT46_PackageNeverImportsProposalEngine(t *testing.T) {
	files, err := filepath.Glob("*.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		parsed, err := parser.ParseFile(token.NewFileSet(), f, nil, parser.ImportsOnly)
		if err != nil {
			t.Fatal(err)
		}
		for _, imp := range parsed.Imports {
			if strings.Contains(imp.Path.Value, "/pkg/proposal") {
				t.Errorf("%s imports %s; retention never evaluates risk (Session Store §14.5)", f, imp.Path.Value)
			}
		}
	}
}
