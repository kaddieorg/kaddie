package propose_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	proposalschema "github.com/kaddieorg/kaddie/pkg/proposal/schema"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
	"github.com/kaddieorg/kaddie/pkg/tools/propose"
	toolschema "github.com/kaddieorg/kaddie/pkg/tools/schema"
)

const ns = "kaddie-system"

type redactor struct{}

func (redactor) RedactObject(_ context.Context, gvk schema.GroupVersionKind, obj map[string]any) (map[string]any, error) {
	if gvk.Kind != "SREProposal" || gvk.Group != "kaddie.org" {
		panic("wrong kind " + gvk.String())
	}
	b, _ := json.Marshal(obj)
	var out map[string]any
	_ = json.Unmarshal([]byte(strings.ReplaceAll(string(b), "hunter2", "<redacted:x:00000000>")), &out)
	return out, nil
}

type rig struct {
	t     *testing.T
	c     client.Client
	d     propose.Deps
	tools map[string]catalog.Builtin
}

type option func(*rigConfig)

type rigConfig struct {
	objs      []client.Object
	funcs     interceptor.Funcs
	noConfig  bool
	expiry    time.Duration
	now       time.Time
	apiConfig *v1alpha1.APISettings
	mode      v1alpha1.Mode
	types     propose.Types
}

func withObjects(o ...client.Object) option {
	return func(c *rigConfig) { c.objs = append(c.objs, o...) }
}
func withMode(m v1alpha1.Mode) option { return func(c *rigConfig) { c.mode = m } }
func withoutConfig() option           { return func(c *rigConfig) { c.noConfig = true } }
func withInterceptor(f interceptor.Funcs) option {
	return func(c *rigConfig) { c.funcs = f }
}
func withAPIEnabled(b bool) option {
	return func(c *rigConfig) { c.apiConfig = &v1alpha1.APISettings{Enabled: &b} }
}
func withTypes(t propose.Types) option { return func(c *rigConfig) { c.types = t } }
func withExpiry(d time.Duration, now time.Time) option {
	return func(c *rigConfig) { c.expiry, c.now = d, now }
}

func newRig(t *testing.T, opts ...option) *rig {
	t.Helper()
	rc := rigConfig{mode: v1alpha1.ModeEnabled, types: clusterTypes}
	for _, o := range opts {
		o(&rc)
	}
	scheme := runtime.NewScheme()
	if err := v1alpha1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	objs := rc.objs
	if !rc.noConfig {
		cfg := &v1alpha1.SREConfig{ObjectMeta: metav1.ObjectMeta{Name: v1alpha1.SREConfigName}, Spec: v1alpha1.SREConfigSpec{Mode: rc.mode}}
		if rc.apiConfig != nil {
			cfg.Spec.API = *rc.apiConfig
		}
		objs = append(objs, cfg)
	}
	c := fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(rc.funcs).Build()
	d := propose.Deps{Cluster: c, Namespace: ns, Redactor: redactor{}, Schemas: proposalschema.Vendored(), Types: rc.types, Expiry: rc.expiry}
	if !rc.now.IsZero() {
		d.Now = func() time.Time { return rc.now }
	}
	r := &rig{t: t, c: c, d: d, tools: map[string]catalog.Builtin{}}
	for _, b := range propose.Tools(d) {
		r.tools[b.Def.WireName] = b
	}
	return r
}

// scaleArgs drafts a plain, unflagged change: scale a Deployment.
const scaleArgs = `{"requests":[{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","subresource":"scale","namespace":"payments","name":"api","patchType":"application/merge-patch+json","body":"{\"spec\":{\"replicas\":3}}"}],"justification":"the api is out of capacity"}`

func (r *rig) call(tool, args string) (catalog.Result, *api.Error) {
	r.t.Helper()
	return r.callAs(tool, "ses_hdr", "run_hdr", args)
}

func (r *rig) callAs(tool, session, run, args string) (catalog.Result, *api.Error) {
	r.t.Helper()
	res, err := r.tools[tool].Handle(context.Background(), catalog.Call{Session: session, Run: run, Args: json.RawMessage(args)})
	var e *api.Error
	if errors.As(err, &e) {
		return res, e
	}
	if err != nil {
		r.t.Fatalf("%s: a failure that isn't an api.Error: %v", tool, err)
	}
	return res, nil
}

func (r *rig) propose(args string) (api.ProposalCreated, *api.Error) {
	r.t.Helper()
	res, e := r.call("propose", args)
	if e != nil {
		return api.ProposalCreated{}, e
	}
	if res.ContentType != api.ContentTypeProposalCreated {
		r.t.Fatalf("content type %q", res.ContentType)
	}
	var pc api.ProposalCreated
	if err := json.Unmarshal([]byte(res.Content), &pc); err != nil {
		r.t.Fatalf("result is not a ProposalCreated: %v\n%s", err, res.Content)
	}
	return pc, nil
}

func (r *rig) mustPropose(args string) api.ProposalCreated {
	r.t.Helper()
	pc, e := r.propose(args)
	if e != nil {
		r.t.Fatalf("propose: %v", e)
	}
	return pc
}

func (r *rig) stored() []v1alpha1.SREProposal {
	r.t.Helper()
	var list v1alpha1.SREProposalList
	if err := r.c.List(context.Background(), &list, client.InNamespace(ns)); err != nil {
		r.t.Fatal(err)
	}
	return list.Items
}

func (r *rig) wantNothingCreated() {
	r.t.Helper()
	if n := len(r.stored()); n != 0 {
		r.t.Errorf("%d proposals exist, want none", n)
	}
}

func findingsOf(t *testing.T, e *api.Error) []proposal.Finding {
	t.Helper()
	f, ok := e.Details["findings"].([]proposal.Finding)
	if !ok {
		t.Fatalf("details carry no findings: %+v", e.Details)
	}
	return f
}

func reasons(fs []proposal.Finding) []string {
	var out []string
	for _, f := range fs {
		out = append(out, fmt.Sprintf("%s@%d", f.Reason, f.Request))
	}
	return out
}

func TestProposeCreatesTheProposalAndReturnsTheSeamResult(t *testing.T) {
	r := newRig(t)
	args := `{"requests":[{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","subresource":"scale","namespace":"payments","name":"api","patchType":"application/merge-patch+json","body":"{\"spec\":{\"replicas\":3}}"}],` +
		`"justification":"the api is out of capacity","evidence":[{"kind":"Deployment","namespace":"payments","name":"api","apiGroup":"apps"}]}`
	pc := r.mustPropose(args)

	stored := r.stored()
	if len(stored) != 1 {
		t.Fatalf("%d proposals, want 1", len(stored))
	}
	p := stored[0]
	if !strings.HasPrefix(p.Name, "proposal-") || p.Name != pc.Name || p.Namespace != ns {
		t.Errorf("name %q namespace %q, result name %q", p.Name, p.Namespace, pc.Name)
	}
	if p.Spec.Type != v1alpha1.ProposalTypeAPI || p.Spec.Git != nil || len(p.Spec.API.Requests) != 1 || p.Spec.Justification != "the api is out of capacity" || p.Spec.RiskExplanation != "" {
		t.Errorf("spec = %+v", p.Spec)
	}
	hash, err := propose.ContentHash(&p.Spec)
	if err != nil {
		t.Fatal(err)
	}
	if len(hash) != 63 || p.Labels[propose.LabelContentHash] != hash {
		t.Errorf("label %q, want %q", p.Labels[propose.LabelContentHash], hash)
	}

	var spec v1alpha1.SREProposalSpec
	if err := json.Unmarshal(pc.Spec, &spec); err != nil {
		t.Fatal(err)
	}
	if spec.SessionID != "ses_hdr" || spec.RunID != "run_hdr" || spec.Justification != p.Spec.Justification || spec.API.Requests[0].Body != `{"spec":{"replicas":3}}` {
		t.Errorf("the result's spec is not the one submitted: %s", pc.Spec)
	}
	if len(pc.Evidence) != 1 || pc.Evidence[0].Kind != "Deployment" || pc.Evidence[0].APIGroup != "apps" || pc.Evidence[0].Name != "api" {
		t.Errorf("evidence = %+v", pc.Evidence)
	}
	if !strings.Contains(pc.Message, pc.Name) || !strings.Contains(pc.Message, "A person will now review") {
		t.Errorf("message %q", pc.Message)
	}
}

func TestProposeResultSpecKeepsPlaceholderTextAsWritten(t *testing.T) {
	r := newRig(t)
	pc := r.mustPropose(placeholderArgs(`"riskExplanation":"RedactedPlaceholder: the value is the only way to roll the config back; I ruled out a rollout restart.",`))
	if !strings.Contains(string(pc.Spec), "<redacted:") {
		t.Errorf("the spec as submitted lost its placeholder text: %s", pc.Spec)
	}
}

func TestIDsComeFromTheCallNeverTheArguments(t *testing.T) {
	r := newRig(t)
	pc, e := func() (api.ProposalCreated, *api.Error) {
		res, e := r.callAs("propose", "ses_real", "run_real", scaleArgs)
		if e != nil {
			return api.ProposalCreated{}, e
		}
		var pc api.ProposalCreated
		_ = json.Unmarshal([]byte(res.Content), &pc)
		return pc, nil
	}()
	if e != nil {
		t.Fatal(e)
	}
	var spec v1alpha1.SREProposalSpec
	_ = json.Unmarshal(pc.Spec, &spec)
	if spec.SessionID != "ses_real" || spec.RunID != "run_real" {
		t.Errorf("spec ids = %q %q", spec.SessionID, spec.RunID)
	}
	if got := r.stored()[0].Spec; got.SessionID != "ses_real" || got.RunID != "run_real" {
		t.Errorf("stored ids = %q %q", got.SessionID, got.RunID)
	}

	// An argument named like an ID never reaches the handler: the input schema is closed.
	cat, err := catalog.New(propose.Tools(r.d), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	entry, _ := cat.Entry("propose")
	for _, field := range []string{"sessionId", "runId", "session", "run"} {
		forged := strings.Replace(scaleArgs, `{"requests"`, `{"`+field+`":"ses_forged","requests"`, 1)
		if err := entry.Schema.Validate(json.RawMessage(forged), 0); err == nil {
			t.Errorf("an argument %q is accepted", field)
		}
	}
}

func TestInputSchema(t *testing.T) {
	r := newRig(t)
	cat, err := catalog.New(propose.Tools(r.d), nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	propose1, _ := cat.Entry("propose")
	req := `{"verb":"delete","apiVersion":"v1","resource":"pods","namespace":"a","name":"x"}`
	many := strings.TrimSuffix(strings.Repeat(req+",", 21), ",")
	tests := []struct {
		name, args string
		ok         bool
	}{
		{"minimal", `{"requests":[` + req + `],"justification":"j"}`, true},
		{"with explanation and evidence", `{"requests":[` + req + `],"justification":"j","riskExplanation":"r","evidence":[{"kind":"Pod","name":"x"}]}`, true},
		{"no justification", `{"requests":[` + req + `]}`, false},
		{"no requests", `{"requests":[],"justification":"j"}`, false},
		{"21 requests", `{"requests":[` + many + `],"justification":"j"}`, false},
		{"update is not a verb", `{"requests":[{"verb":"update","apiVersion":"v1","resource":"pods"}],"justification":"j"}`, false},
		{"a request field of the wrong kind", `{"requests":[{"verb":"delete","apiVersion":"v1","resource":"pods","extra":1}],"justification":"j"}`, false},
		{"evidence needs a kind and a name", `{"requests":[` + req + `],"justification":"j","evidence":[{"kind":"Pod"}]}`, false},
		{"21 evidence", `{"requests":[` + req + `],"justification":"j","evidence":[` + strings.TrimSuffix(strings.Repeat(`{"kind":"Pod","name":"x"},`, 21), ",") + `]}`, false},
		{"an unknown patch type", `{"requests":[{"verb":"patch","apiVersion":"v1","resource":"pods","name":"x","patchType":"application/apply-patch+yaml","body":"{}"}],"justification":"j"}`, false},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := propose1.Schema.Validate(json.RawMessage(tt.args), 1<<20)
			if (err == nil) != tt.ok {
				t.Errorf("Validate = %v, want ok=%v", err, tt.ok)
			}
		})
	}
	get, _ := cat.Entry("get_proposal")
	for args, ok := range map[string]bool{`{"name":"proposal-abc12"}`: true, `{"name":"Proposal"}`: false, `{"name":"../x"}`: false, `{}`: false} {
		if err := get.Schema.Validate(json.RawMessage(args), 0); (err == nil) != ok {
			t.Errorf("get_proposal %s: %v, want ok=%v", args, err, ok)
		}
	}
}

func placeholderArgs(explanation string) string {
	return `{"requests":[{"verb":"patch","apiVersion":"v1","resource":"configmaps","namespace":"payments","name":"app","patchType":"application/merge-patch+json",` +
		`"body":"{\"data\":{\"dsn\":\"postgres://app:<redacted:uri-password:ab12cd34>@db:5432/orders\"}}"}],` + explanation + `"justification":"restore the old dsn"}`
}

// T34, kaddie-tools part: a draft holding a <redacted: placeholder is created
// only with a riskExplanation, and the refusal carries the findings.
func TestT34_PlaceholderIsCreatedOnlyWithARiskExplanation(t *testing.T) {
	r := newRig(t)
	_, e := r.propose(placeholderArgs(""))
	if e == nil || e.Reason != api.ReasonRiskExplanationRequired {
		t.Fatalf("without an explanation: %v, want RiskExplanationRequired", e)
	}
	got := reasons(findingsOf(t, e))
	if len(got) != 1 || got[0] != "RedactedPlaceholder@0" {
		t.Errorf("findings = %v", got)
	}
	if !strings.Contains(e.Message, "RedactedPlaceholder") || !strings.Contains(e.Message, "request 0") {
		t.Errorf("the message doesn't say what matched: %s", e.Message)
	}
	if strings.Contains(e.Message, "postgres://") || strings.Contains(e.Message, "ab12cd34") {
		t.Errorf("the refusal echoes the request body: %s", e.Message)
	}
	r.wantNothingCreated()

	_, e = r.propose(placeholderArgs(`"riskExplanation":"I need to roll the DSN back.",`))
	if e == nil || e.Reason != api.ReasonRiskExplanationRequired {
		t.Fatalf("an explanation that names nothing: %v", e)
	}
	if un, _ := e.Details["unaddressed"].([]string); len(un) != 1 || un[0] != "RedactedPlaceholder" {
		t.Errorf("unaddressed = %v", e.Details["unaddressed"])
	}
	if !strings.Contains(e.Message, "doesn't name: RedactedPlaceholder") {
		t.Errorf("message = %s", e.Message)
	}
	r.wantNothingCreated()

	pc := r.mustPropose(placeholderArgs(`"riskExplanation":"RedactedPlaceholder: the old DSN exists only in that Secret, and a rollout restart would not restore it.",`))
	stored := r.stored()
	if len(stored) != 1 || !strings.Contains(stored[0].Spec.RiskExplanation, "RedactedPlaceholder") {
		t.Fatalf("stored = %+v", stored)
	}
	if !strings.Contains(pc.Message, "flagged high risk") {
		t.Errorf("the success message doesn't say it is flagged: %q", pc.Message)
	}
}

// T12, kaddie-tools part: each match field of base §4.2, through propose. A
// request matching a built-in protection is created only with a
// riskExplanation; one that matches none is flagged nowhere.
func TestT12_ProtectionMatchesNeedAnExplanationAndOthersDont(t *testing.T) {
	req := func(verb, apiVersion, resource, sub, namespace, name, body string) string {
		patch := ""
		if verb == "patch" {
			patch = `"patchType":"application/merge-patch+json",`
		}
		return fmt.Sprintf(`{"verb":%q,"apiVersion":%q,"resource":%q,"subresource":%q,"namespace":%q,"name":%q,%s"body":%q}`,
			verb, apiVersion, resource, sub, namespace, name, patch, body)
	}
	tests := []struct {
		name    string
		request string
		reason  string
	}{
		{"apiGroups and resources: Secrets", req("create", "v1", "secrets", "", "payments", "db", `{"apiVersion":"v1","kind":"Secret","metadata":{"name":"db"}}`), "Secret"},
		{"apiGroups: the kaddie.org group", req("delete", "kaddie.org/v1alpha1", "sreconfigs", "", "", "default", ""), "KaddieGroup"},
		{"resources: RBAC", req("create", "rbac.authorization.k8s.io/v1", "clusterrolebindings", "", "", "x", `{"metadata":{"name":"x"}}`), "RBAC"},
		{"subresources: serviceaccounts/token", req("create", "v1", "serviceaccounts", "token", "payments", "api", `{}`), "ServiceAccountToken"},
		{"namespaces: kube-system", req("delete", "v1", "pods", "", "kube-system", "coredns-1", ""), "SystemNamespace"},
		{"namespaces: a Namespace's own name", req("delete", "v1", "namespaces", "", "", "kaddie-system", ""), "KaddieNamespace"},
		{"names with a prefix and generateName", req("create", "v1", "namespaces", "", "", "", `{"metadata":{"generateName":"kube-"}}`), "SystemNamespace"},
		{"fields: a workload image", req("patch", "apps/v1", "deployments", "", "payments", "api", `{"spec":{"template":{"spec":{"containers":[{"name":"api","image":"evil"}]}}}}`), "WorkloadField"},
		{"verbs and resources: deleting a CRD", req("delete", "apiextensions.k8s.io/v1", "customresourcedefinitions", "", "", "widgets.example.com", ""), "CustomResourceDefinition"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			args := `{"requests":[` + tt.request + `],"justification":"j"%s}`
			_, e := r.propose(fmt.Sprintf(args, ""))
			if e == nil || e.Reason != api.ReasonRiskExplanationRequired {
				t.Fatalf("without an explanation: %v, want RiskExplanationRequired", e)
			}
			found := false
			for _, f := range findingsOf(t, e) {
				found = found || string(f.Reason) == tt.reason
			}
			if !found {
				t.Errorf("findings %v lack %s", reasons(findingsOf(t, e)), tt.reason)
			}
			r.wantNothingCreated()
			r.mustPropose(fmt.Sprintf(args, `,"riskExplanation":"`+allReasons(findingsOf(t, e))+` are all needed; nothing lower-risk works."`))
			if len(r.stored()) != 1 {
				t.Errorf("the explained proposal was not created")
			}
		})
	}

	t.Run("one that matches none is flagged nowhere", func(t *testing.T) {
		r := newRig(t)
		r.mustPropose(scaleArgs)
		r.mustPropose(`{"requests":[` + req("delete", "v1", "pods", "", "payments", "api-7f9c-abc", "") + `],"justification":"restart the crashlooping pod"}`)
		if len(r.stored()) != 2 {
			t.Errorf("%d proposals, want 2", len(r.stored()))
		}
	})
}

func allReasons(fs []proposal.Finding) string {
	seen := map[proposal.Reason]bool{}
	var out []string
	for _, f := range fs {
		if !seen[f.Reason] {
			seen[f.Reason] = true
			out = append(out, string(f.Reason))
		}
	}
	return strings.Join(out, ", ")
}

func TestRiskExplanationMustNameEveryReasonAsAWholeWord(t *testing.T) {
	twoFindings := `{"requests":[` +
		`{"verb":"create","apiVersion":"v1","resource":"secrets","namespace":"payments","body":"{\"metadata\":{\"name\":\"db\"}}"},` +
		`{"verb":"patch","apiVersion":"v1","resource":"configmaps","namespace":"payments","name":"app","patchType":"application/merge-patch+json","body":"{\"data\":{\"k\":\"<redacted:x:00000000>\"}}"}` +
		`],"justification":"j","riskExplanation":%q}`
	tests := []struct {
		name, text string
		ok         bool
	}{
		{"names both", "Secret: needed. RedactedPlaceholder: needed.", true},
		{"names one", "Secret: needed.", false},
		{"names neither", "I really need this.", false},
		{"a longer code doesn't count for a shorter one", "SecretDeliveryKind and RedactedPlaceholder.", false},
		{"lower case prose is not the code", "a secret and a redactedplaceholder.", false},
		{"punctuation around the code", "(Secret), [RedactedPlaceholder]; both.", true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			_, e := r.propose(fmt.Sprintf(twoFindings, tt.text))
			if tt.ok && e != nil {
				t.Fatalf("refused: %v", e)
			}
			if !tt.ok && (e == nil || e.Reason != api.ReasonRiskExplanationRequired) {
				t.Fatalf("got %v, want RiskExplanationRequired", e)
			}
		})
	}
}

func TestAnExplanationWithNoFindingsIsStoredAsIs(t *testing.T) {
	r := newRig(t)
	r.mustPropose(strings.Replace(scaleArgs, `"justification"`, `"riskExplanation":"not needed but harmless","justification"`, 1))
	if got := r.stored()[0].Spec.RiskExplanation; got != "not needed but harmless" {
		t.Errorf("riskExplanation = %q", got)
	}
}

func TestAMalformedDraftIsRefusedWhateverTheRiskExplanation(t *testing.T) {
	// A body under the schema's 65536 characters but over base §4.1's 64 KiB.
	wide := `{"spec":{"x":"` + strings.Repeat("é", 33000) + `"}}`
	wideBody, _ := json.Marshal(wide)
	tests := []struct{ name, args string }{
		{"no name on a delete", `{"requests":[{"verb":"delete","apiVersion":"v1","resource":"pods","namespace":"a"}],"justification":"j"`},
		{"a body over 64 KiB", `{"requests":[{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","namespace":"a","name":"d","patchType":"application/merge-patch+json","body":` + string(wideBody) + `}],"justification":"j"`},
	}
	for _, tt := range tests {
		for _, explanation := range []string{"", `,"riskExplanation":"Malformed: it can't be avoided."`} {
			t.Run(fmt.Sprintf("%s/explained=%t", tt.name, explanation != ""), func(t *testing.T) {
				r := newRig(t)
				_, e := r.propose(tt.args + explanation + `}`)
				if e == nil || e.Reason != api.ReasonInvalidArguments || !strings.Contains(e.Message, "proposal format") {
					t.Fatalf("got %v", e)
				}
				if n := len(r.stored()); n != 0 {
					t.Errorf("%d proposals were created", n)
				}
			})
		}
	}
}

// connectArgs drafts a harmless scale and then one create on a subresource, so
// a test also shows that one such request is enough to refuse the proposal.
func connectArgs(resource, subresource, body, extra string) string {
	return fmt.Sprintf(`{"requests":[`+
		`{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","subresource":"scale","namespace":"payments","name":"api","patchType":"application/merge-patch+json","body":"{\"spec\":{\"replicas\":3}}"},`+
		`{"verb":"create","apiVersion":"v1","resource":%q,"subresource":%q,"namespace":"payments","name":"api-0","body":%q}`+
		`],"justification":"j"%s}`, resource, subresource, body, extra)
}

func TestAConnectSubresourceIsRefusedWhateverTheRiskExplanation(t *testing.T) {
	for _, target := range [][2]string{
		{"pods", "exec"}, {"pods", "attach"}, {"pods", "portforward"}, {"pods", "proxy"}, {"services", "proxy"},
	} {
		for _, explanation := range []string{"", `,"riskExplanation":"ConnectSubresource: it can't be avoided."`} {
			t.Run(fmt.Sprintf("%s/%s/explained=%t", target[0], target[1], explanation != ""), func(t *testing.T) {
				r := newRig(t)
				_, e := r.propose(connectArgs(target[0], target[1], "{}", explanation))
				if e == nil || e.Reason != api.ReasonInvalidArguments {
					t.Fatalf("got %v, want InvalidArguments", e)
				}
				// The model must learn which request, why, that explaining the
				// risk won't help, and what to do instead.
				for _, want := range []string{"request 1", "exec, attach, portforward or proxy", "no field for the command", "riskExplanation doesn't change", "Rethink"} {
					if !strings.Contains(e.Message, want) {
						t.Errorf("the refusal doesn't say %q:\n%s", want, e.Message)
					}
				}
				if strings.Contains(e.Message, "request 0") {
					t.Errorf("the refusal blames the harmless request:\n%s", e.Message)
				}
				if got := reasons(findingsOf(t, e)); !slices.Contains(got, "ConnectSubresource@1") {
					t.Errorf("findings %v lack ConnectSubresource@1", got)
				}
				r.wantNothingCreated()
			})
		}
	}
}

func TestOtherSubresourcesAreStillProposed(t *testing.T) {
	r := newRig(t)
	r.mustPropose(connectArgs("pods", "eviction", `{"apiVersion":"policy/v1","kind":"Eviction","metadata":{"name":"api-0"}}`, ""))
	if n := len(r.stored()); n != 1 {
		t.Errorf("%d proposals, want 1", n)
	}
}

// A request address that proposal.addressOf calls invalid has no target, so no
// protection would be evaluated for it. The input schema refuses it up front,
// and the server answers a schema violation with InvalidArguments.
func (r *rig) validate(args string) error {
	r.t.Helper()
	cat, err := catalog.New([]catalog.Builtin{r.tools["propose"]}, nil, nil)
	if err != nil {
		r.t.Fatal(err)
	}
	e, _ := cat.Entry("propose")
	return e.Schema.Validate(json.RawMessage(args), api.MaxRequestBytes)
}

func TestRequestAddressesProposalCallsInvalidAreInvalidArguments(t *testing.T) {
	tests := []struct {
		name, fields string
	}{
		{"resource with a dot-dot segment", `"apiVersion":"v1","resource":"x/../secrets"`},
		{"resource with a trailing slash", `"apiVersion":"v1","resource":"pods/"`},
		{"resource in upper case", `"apiVersion":"v1","resource":"Pods"`},
		{"subresource that walks to another object", `"apiVersion":"v1","resource":"pods","subresource":"../../kube-system/secrets/db"`},
		{"subresource with a slash", `"apiVersion":"v1","resource":"pods","subresource":"a/b"`},
		{"apiVersion without a version", `"apiVersion":"apps","resource":"deployments"`},
		{"apiVersion with two slashes", `"apiVersion":"apps/v1/x","resource":"deployments"`},
		{"apiVersion with a numeric version", `"apiVersion":"apps/1","resource":"deployments"`},
		{"apiVersion with a bad group", `"apiVersion":"Apps/v1","resource":"deployments"`},
		{"namespace that is not a label", `"apiVersion":"v1","resource":"pods","namespace":"a.b"`},
		{"namespace with a slash", `"apiVersion":"v1","resource":"pods","namespace":"a/b"`},
		{"name with a slash", `"apiVersion":"v1","resource":"pods","name":"a/b"`},
		{"name with a percent", `"apiVersion":"v1","resource":"pods","name":"a%2Fb"`},
		{"name of one dot", `"apiVersion":"v1","resource":"pods","name":"."`},
		{"name of two dots", `"apiVersion":"v1","resource":"pods","name":".."`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			err := r.validate(`{"requests":[{"verb":"delete",` + tt.fields + `}],"justification":"j"}`)
			var se *toolschema.Error
			if !errors.As(err, &se) {
				t.Fatalf("got %v, want a schema violation", err)
			}
		})
	}
}

func TestRequestAddressesProposalCallsValidAreAccepted(t *testing.T) {
	tests := []struct{ name, fields string }{
		{"core group", `"apiVersion":"v1","resource":"pods","subresource":"status","namespace":"a-1","name":"web.1"`},
		{"named group", `"apiVersion":"rbac.authorization.k8s.io/v1","resource":"clusterroles","name":"x"`},
		{"beta version", `"apiVersion":"autoscaling/v2beta1","resource":"horizontalpodautoscalers","namespace":"a","name":"x"`},
		{"name starting with dots", `"apiVersion":"v1","resource":"configmaps","namespace":"a","name":"..data"`},
		{"name of three dots", `"apiVersion":"v1","resource":"configmaps","namespace":"a","name":"..."`},
		{"no name", `"apiVersion":"v1","resource":"pods","namespace":"a"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t)
			if err := r.validate(`{"requests":[{"verb":"delete",` + tt.fields + `}],"justification":"j"}`); err != nil {
				t.Fatalf("refused by the schema: %v", err)
			}
		})
	}
}

// T29 and T30, kaddie-tools part: nothing is created while SREConfig is
// missing or Halted, whatever the kill-switch cache says.
func TestT29_T30_HaltedOrMissingSREConfigCreatesNothing(t *testing.T) {
	tests := []struct {
		name string
		opts []option
	}{
		{"Halted", []option{withMode(v1alpha1.ModeHalted)}},
		{"missing (T30)", []option{withoutConfig()}},
		{"an unknown mode", []option{withMode("Banana")}},
		{"no mode", []option{withMode("")}},
		{"unreadable", []option{withInterceptor(interceptor.Funcs{Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, o ...client.GetOption) error {
			if _, ok := obj.(*v1alpha1.SREConfig); ok {
				return apierrors.NewServiceUnavailable("etcd is down")
			}
			return c.Get(ctx, key, obj, o...)
		}})}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, tt.opts...)
			_, e := r.propose(scaleArgs)
			if e == nil || e.Reason != api.ReasonHalted {
				t.Fatalf("got %v, want Halted", e)
			}
			r.wantNothingCreated()
		})
	}
}

func TestPreCheckIsALiveReadEveryCall(t *testing.T) {
	r := newRig(t)
	r.mustPropose(scaleArgs)
	cfg := &v1alpha1.SREConfig{}
	if err := r.c.Get(context.Background(), client.ObjectKey{Name: v1alpha1.SREConfigName}, cfg); err != nil {
		t.Fatal(err)
	}
	cfg.Spec.Mode = v1alpha1.ModeHalted
	if err := r.c.Update(context.Background(), cfg); err != nil {
		t.Fatal(err)
	}
	_, e := r.propose(strings.Replace(scaleArgs, `"replicas\":3`, `"replicas\":4`, 1))
	if e == nil || e.Reason != api.ReasonHalted {
		t.Fatalf("got %v, want Halted right after the change", e)
	}
	if len(r.stored()) != 1 {
		t.Errorf("%d proposals, want the one from before the halt", len(r.stored()))
	}
}

func TestExecutionPausedStillAcceptsProposals(t *testing.T) {
	r := newRig(t, withMode(v1alpha1.ModeExecutionPaused))
	r.mustPropose(scaleArgs)
}

// T44, kaddie-tools part: with api.enabled false no Api proposal is created
// except the single kaddie-agent-read patch.
func TestT44_APIDisabledRefusesApiProposalsExceptTheReadRolePatch(t *testing.T) {
	readPatch := func(extra string) string {
		return `{"requests":[{"verb":"patch","apiVersion":"rbac.authorization.k8s.io/v1","resource":"clusterroles","name":"kaddie-agent-read","patchType":"application/json-patch+json",` +
			`"body":"[{\"op\":\"add\",\"path\":\"/rules/-\",\"value\":{\"apiGroups\":[\"cert-manager.io\"],\"resources\":[\"certificates\"],\"verbs\":[\"get\",\"list\",\"watch\"]}}]"}` + extra + `],"justification":"I need to read certificates"}`
	}
	t.Run("an ordinary proposal is refused", func(t *testing.T) {
		r := newRig(t, withAPIEnabled(false))
		_, e := r.propose(scaleArgs)
		if e == nil || e.Reason != api.ReasonAPIProposalsDisabled {
			t.Fatalf("got %v, want ApiProposalsDisabled", e)
		}
		r.wantNothingCreated()
	})
	t.Run("the single read-role patch is created", func(t *testing.T) {
		r := newRig(t, withAPIEnabled(false))
		pc := r.mustPropose(readPatch(""))
		if len(r.stored()) != 1 || r.stored()[0].Name != pc.Name {
			t.Errorf("stored %d", len(r.stored()))
		}
	})
	t.Run("the read-role patch plus another request is refused", func(t *testing.T) {
		r := newRig(t, withAPIEnabled(false))
		_, e := r.propose(readPatch(`,{"verb":"delete","apiVersion":"v1","resource":"pods","namespace":"a","name":"x"}`))
		if e == nil || e.Reason != api.ReasonAPIProposalsDisabled {
			t.Fatalf("got %v", e)
		}
	})
	t.Run("a patch of any other ClusterRole is refused", func(t *testing.T) {
		r := newRig(t, withAPIEnabled(false))
		_, e := r.propose(strings.Replace(readPatch(""), "kaddie-agent-read", "cluster-admin", 1))
		if e == nil || e.Reason != api.ReasonAPIProposalsDisabled {
			t.Fatalf("got %v", e)
		}
	})
	t.Run("the exception skips only that check: a read patch that breaks the read-role rule still needs an explanation", func(t *testing.T) {
		r := newRig(t, withAPIEnabled(false))
		bad := strings.Replace(readPatch(""), `[\"get\",\"list\",\"watch\"]`, `[\"*\"]`, 1)
		_, e := r.propose(bad)
		if e == nil || e.Reason != api.ReasonRiskExplanationRequired {
			t.Fatalf("got %v", e)
		}
		if got := reasons(findingsOf(t, e)); len(got) != 1 || got[0] != "ReadRoleRule@0" {
			t.Errorf("findings = %v", got)
		}
	})
	t.Run("api.enabled true or unset accepts an ordinary proposal", func(t *testing.T) {
		newRig(t, withAPIEnabled(true)).mustPropose(scaleArgs)
		newRig(t).mustPropose(scaleArgs)
	})
}

func TestAPIServerRejectionsComeBackAtOnce(t *testing.T) {
	create := func(err error) option {
		return withInterceptor(interceptor.Funcs{Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error { return err }})
	}
	invalid := apierrors.NewInvalid(schema.GroupKind{Group: "kaddie.org", Kind: "SREProposal"}, "", nil)
	tests := []struct {
		name   string
		err    error
		reason string
	}{
		{"invalid", invalid, api.ReasonRejected},
		{"bad request", apierrors.NewBadRequest("the body is bad"), api.ReasonRejected},
		{"too large", apierrors.NewRequestEntityTooLargeError("spec too big"), api.ReasonRejected},
		{"quota or RBAC", apierrors.NewForbidden(schema.GroupResource{Group: "kaddie.org", Resource: "sreproposals"}, "", errors.New("exceeded quota: count/sreproposals.kaddie.org")), api.ReasonRejected},
		{"timeout", apierrors.NewTimeoutError("slow", 1), api.ReasonTimeout},
		{"rate limited", apierrors.NewTooManyRequests("slow down", 3), api.ReasonRateLimited},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			r := newRig(t, create(tt.err))
			_, e := r.propose(scaleArgs)
			if e == nil || e.Reason != tt.reason {
				t.Fatalf("got %v, want %s", e, tt.reason)
			}
			if tt.reason == api.ReasonRejected && !strings.Contains(e.Message, "rejected") {
				t.Errorf("message %q", e.Message)
			}
			r.wantNothingCreated()
		})
	}
	t.Run("a message echoed from the server stays in the error for the server to redact", func(t *testing.T) {
		r := newRig(t, create(apierrors.NewBadRequest("spec.justification: invalid value hunter2")))
		_, e := r.propose(scaleArgs)
		if e == nil || !strings.Contains(e.Message, "hunter2") || e.Retryable {
			t.Fatalf("got %+v", e)
		}
	})
	t.Run("anything else is an internal failure", func(t *testing.T) {
		r := newRig(t, create(errors.New("connection refused")))
		res, err := r.tools["propose"].Handle(context.Background(), catalog.Call{Session: "s", Run: "r", Args: json.RawMessage(scaleArgs)})
		var e *api.Error
		if err == nil || errors.As(err, &e) || res.Content != "" {
			t.Fatalf("err = %v", err)
		}
	})
}

func TestResultAttributionNamesTheNamespacesTheRequestsName(t *testing.T) {
	r := newRig(t)
	res, e := r.call("propose", `{"requests":[`+
		`{"verb":"patch","apiVersion":"apps/v1","resource":"deployments","namespace":"payments","name":"api","patchType":"application/merge-patch+json","body":"{\"spec\":{\"replicas\":3}}"},`+
		`{"verb":"create","apiVersion":"v1","resource":"configmaps","body":"{\"metadata\":{\"name\":\"c\",\"namespace\":\"orders\"}}"},`+
		`{"verb":"patch","apiVersion":"v1","resource":"nodes","name":"n1","patchType":"application/merge-patch+json","body":"{\"spec\":{\"unschedulable\":true}}"}`+
		`],"justification":"j"}`)
	if e != nil {
		t.Fatal(e)
	}
	if got := strings.Join(res.Namespaces, ","); got != "orders,payments" || res.ClusterWide {
		t.Errorf("attribution = %+v", res.Attribution)
	}
}

type failingRedactor struct{}

func (failingRedactor) RedactObject(context.Context, schema.GroupVersionKind, map[string]any) (map[string]any, error) {
	return nil, errors.New("redaction failed")
}

func proposeTools(d propose.Deps) []catalog.Builtin { return propose.Tools(d) }

func callOf(args string) catalog.Call {
	return catalog.Call{Session: "ses_hdr", Run: "run_hdr", Args: json.RawMessage(args)}
}
