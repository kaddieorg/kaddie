// Package propose serves the proposal tools of kaddie-tools (base §6.1, §6.2,
// §10.1, §10.2; kaddie-tools tab §12.4): propose, which checks a drafted Api
// proposal and creates the SREProposal; propose_git, which checks file edits to
// a registered repository (git.go); and get_proposal, which reads one back with
// its outcome. kaddie-tools is the only identity that can create a proposal (base
// §5.1), so the checks here can't be skipped by the agent.
//
// propose runs, in this order:
//  1. A live read of SREConfig/default, never the kill-switch cache: a missing
//     or Halted config refuses.
//  2. pkg/proposal.EvaluateStatic. A draft that can't be carried out is refused:
//     one with a connect subresource, or one that breaks a format rule.
//  3. The checks of what it asks for, which its requests alone say: a type to
//     read (read.go) or a change of the registered repositories
//     (repository.go). For anything else, the ownership marks on the live
//     objects it patches or deletes: one that a reconciler deploys from git
//     refuses (managed.go).
//  4. The riskExplanation. Any other finding of step 2 is never a refusal by
//     itself: the call must carry a riskExplanation that names every finding's
//     reason (see unaddressed).
//  5. The duplicate check against open and declined proposals (dedupe.go).
//  6. The create, with generateName proposal-, the session and run from the
//     call's headers, and an API-server rejection returned at once.
package propose

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"

	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/dynamic"
	"sigs.k8s.io/controller-runtime/pkg/client"

	"github.com/kaddieorg/kaddie/pkg/apis/v1alpha1"
	"github.com/kaddieorg/kaddie/pkg/proposal"
	"github.com/kaddieorg/kaddie/pkg/proposal/schema"
	"github.com/kaddieorg/kaddie/pkg/session"
	"github.com/kaddieorg/kaddie/pkg/tools/api"
	"github.com/kaddieorg/kaddie/pkg/tools/attribution"
	"github.com/kaddieorg/kaddie/pkg/tools/catalog"
)

// Cluster is kaddie-tools' own identity as the proposal tools use it. Its
// reads must be live: an informer-backed reader would answer the SREConfig
// and the duplicate check from a cache.
type Cluster interface {
	client.Reader
	client.Writer
}

type Deps struct {
	Cluster   Cluster
	Namespace string
	Redactor  Redactor
	Schemas   schema.Provider
	// Types says which API types the agent can already read.
	Types Types
	// Dynamic reads the live objects a proposal changes, for their ownership
	// marks.
	Dynamic dynamic.Interface
	// Git reads the registered repositories, and says which others it could
	// read.
	Git Git
	// GitCredentialsSecret is the name of the Secret with the git hosts'
	// credentials, for messages.
	GitCredentialsSecret string
	// Expiry is proposals.expirySeconds; zero means never. A proposal past it
	// no longer counts as open for the duplicate check.
	Expiry time.Duration
	// Now defaults to time.Now.
	Now func() time.Time
}

func (d Deps) now() time.Time {
	if d.Now != nil {
		return d.Now()
	}
	return time.Now()
}

const (
	contentJSON = "application/json"

	// generateName is base §4.1's.
	generateName = "proposal-"

	// proposeDescription takes the name of the git credentials Secret.
	proposeDescription = "Draft a change for a person to review. `requests` is 1 to 20 Kubernetes API requests " +
		"(create, patch or delete; never update) that a person executes, in order, only after reviewing them in kaddie-ui. " +
		"`body` is the exact JSON of the object (create) or the patch document (patch), as a string. " +
		"Nothing runs now, and after a successful call there is no further automated verdict to wait for. " +
		"A proposal that touches a built-in protection or holds a `<redacted:` placeholder is flagged high risk. " +
		"It is not refused for that, but the call is refused until `riskExplanation` names each flagged reason code " +
		"and says, for each, why the change can't be avoided and which lower-risk alternatives you ruled out. " +
		"A request on an exec, attach, portforward or proxy subresource is always refused: a proposal can't carry one out. " +
		"A patch or delete of an object that a reconciler deploys from git, which reads show with `managedBy`, or of an object such a one owns, " +
		"is refused with ReconcilerManaged: make that change with propose_git. " +
		"To ask to read an API type that list_api_resources reports as type-only, patch the ClusterRole kaddie-agent-read " +
		"(apiVersion rbac.authorization.k8s.io/v1, resource clusterroles, patchType application/json-patch+json) with exactly this body, " +
		"for the core group with the group \"\": " + readBody + " " +
		"The type becomes readable, without a restart, once a person executes it. Read requests have a budget of their own while every request of the call is one. " +
		"Refused for a type that is already readable or that a read proposal which is open or was declined names. " +
		"Never ask for Secrets, RBAC, service account tokens, exec, attach, portforward or proxy subresources, or kaddie.org types. " +
		"To register a git repository or set the deploy paths of a registered one, send as the only request a patch of SREConfig/default " +
		"(apiVersion kaddie.org/v1alpha1, resource sreconfigs, name default, patchType application/json-patch+json) with one of these bodies. " + repositoryBodies + " " +
		"Read SREConfig/default with get_resource first: N is the entry's index in spec.repositories, from 0. " +
		"deployPaths replaces the whole list, so send every path to keep, its extraArgs included. Its items hold name, path (relative to the repository's root, \".\" for the root), " +
		"tool (Plain, Helm or Kustomize) and optionally namespace and extraArgs (flags for helm template or kubectl kustomize, one argument each); leave the list empty when you don't know the paths. " +
		"The url is https, or http for a host in the cluster, without credentials. " +
		"Refused, whatever the riskExplanation, for any other change of spec.repositories, when the Secret %s has no key for the url's host (a person adds it), " +
		"when the name or url is registered differently, and for a redacted value. " +
		"A proposal identical to one that is open, or that a person dismissed, is refused as a duplicate: don't resubmit it. " +
		"Session and run are recorded by kaddie-tools."

	getProposalDescription = "Return one proposal by name, redacted, with its outcome: Open, Executed, PartiallyExecuted, " +
		"Failed, Dismissed (a person declined it), Expired, or for a Git proposal Merged, ReviewerClosed (a person closed its pull request), " +
		"Closed (kaddie closed it, for the reason in `pr.closedReason`) or PushFailed. " +
		"The status holds who acted and what each request did. An Open proposal can have " +
		"some requests already applied, listed in its status. " +
		"For a Git proposal `status` comes before the proposal, and a part that is missing hasn't happened yet. " +
		"`render` is what the edits change in the cluster: its phase and reason, and how many requests each deploy path rendered. " +
		"A Waiting render can't start until a person fixes what its message says about kaddie's setup, so don't redraft for it. " +
		"An Unrenderable render doesn't show everything the edits do, and a person can still approve it. " +
		"With the reason UnconsumedPath, at least one edited file was used by no deploy path that rendered, and the proposal is high risk. " +
		"A Failed render leaves the proposal open and high risk, and a person can't approve it: " +
		"read its reason and the reason of each deploy path, then redraft or stop. " +
		"`approval` is an operator's decision: ReadyForPR, or Dismissed when they declined it, and then don't propose the same edits again. " +
		"`pr` is the pull request. Merged means the change is on the target branch, not that it was deployed: read the live objects to see that. " +
		"`pushFailure` means the edits were not pushed, and why. Nobody declined them: read its reason, then redraft or stop. " +
		"After PushRejected (a branch rule or a hook of the git host refuses the push) or HostNotSupported (kaddie can't open pull requests on that git host), " +
		"the same happens to a new proposal until a person changes the git host or the registered repository: say so, and redraft only when someone says that it was changed. " +
		"After ForeignBranch (someone else pushed to the proposal's branch), a new proposal gets a new branch."

	nameFragment = `"type":"string","minLength":1,"maxLength":253`
)

// The schema compiler uses RE2, so a name that is neither "." nor ".." is
// spelled out by its leading dots.
const (
	dnsLabel   = `[a-z0-9]([-a-z0-9]*[a-z0-9])?`
	dnsLabel35 = `[a-z]([-a-z0-9]*[a-z0-9])?`

	apiVersionPattern = `^(v1|` + dnsLabel + `(\\.` + dnsLabel + `)*/` + dnsLabel35 + `)$`
	segmentPattern    = `^` + dnsLabel + `$`
	optSegmentPattern = `^(` + dnsLabel + `)?$`
	namePattern       = `^([^/%.][^/%]*|\\.[^/%.][^/%]*|\\.\\.[^/%.][^/%]*|\\.\\.\\.[^/%]*)?$`

	// evidenceInput is the evidence property of an input schema.
	evidenceInput = `"evidence":{"type":"array","maxItems":20,"items":{"type":"object","additionalProperties":false,"properties":{` +
		`"apiGroup":{"type":"string","maxLength":253},"kind":{"type":"string","minLength":1,"maxLength":253},` +
		`"namespace":{"type":"string","maxLength":63},"name":{"type":"string","minLength":1,"maxLength":253}},` +
		`"required":["kind","name"]}}`
)

func Tools(d Deps) []catalog.Builtin {
	return []catalog.Builtin{
		{
			Def: api.ToolDef{
				WireName:    "propose",
				Description: fmt.Sprintf(proposeDescription, d.GitCredentialsSecret),
				InputSchema: json.RawMessage(`{"type":"object","properties":{` +
					`"requests":{"type":"array","minItems":1,"maxItems":20,"items":{"type":"object","additionalProperties":false,` +
					`"properties":{` +
					`"verb":{"enum":["create","patch","delete"]},` +
					`"apiVersion":{"type":"string","minLength":1,"maxLength":253,"pattern":"` + apiVersionPattern + `","description":"group/version, or v1 for the core group"},` +
					`"resource":{"type":"string","minLength":1,"maxLength":253,"pattern":"` + segmentPattern + `","description":"plural resource name"},` +
					`"subresource":{"type":"string","maxLength":63,"pattern":"` + optSegmentPattern + `"},` +
					`"namespace":{"type":"string","maxLength":63,"pattern":"` + optSegmentPattern + `","description":"empty for cluster-scoped resources"},` +
					`"name":{"type":"string","maxLength":253,"pattern":"` + namePattern + `","description":"required for patch and delete"},` +
					`"patchType":{"enum":["application/json-patch+json","application/merge-patch+json","application/strategic-merge-patch+json"],"description":"patch only"},` +
					`"body":{"type":"string","maxLength":65536,"description":"JSON string: the object (create) or the patch document (patch)"}},` +
					`"required":["verb","apiVersion","resource"]}},` +
					`"justification":{"type":"string","minLength":1,"maxLength":4000,"description":"Plain text: why this change fixes the problem."},` +
					`"riskExplanation":{"type":"string","maxLength":4000,"description":"Required when the proposal is flagged high risk."},` +
					evidenceInput + `},` +
					`"required":["requests","justification"]}`),
			},
			Handle: d.propose,
			// A proposal is bounded by the request cap, not the per-call cap
			// for sources: its spec may be 256 KiB (base §4.1).
			MaxArgumentBytes: api.MaxRequestBytes,
		},
		{
			Def: api.ToolDef{
				WireName:    "get_proposal",
				Description: getProposalDescription,
				InputSchema: json.RawMessage(`{"type":"object","properties":{"name":{` + nameFragment +
					`,"pattern":"^[a-z0-9]([-a-z0-9.]*[a-z0-9])?$"}},"required":["name"]}`),
			},
			Handle: d.get,
		},
		proposeGitTool(d),
	}
}

type proposeArgs struct {
	Requests        []v1alpha1.APIRequest  `json:"requests"`
	Justification   string                 `json:"justification"`
	RiskExplanation string                 `json:"riskExplanation"`
	Evidence        []v1alpha1.EvidenceRef `json:"evidence"`
}

func (d Deps) propose(ctx context.Context, c catalog.Call) (catalog.Result, error) {
	var a proposeArgs
	if err := json.Unmarshal(c.Args, &a); err != nil {
		return catalog.Result{}, api.NewError(api.ReasonInvalidArguments, "arguments are not the described object")
	}
	spec := v1alpha1.SREProposalSpec{
		Type:            v1alpha1.ProposalTypeAPI,
		API:             &v1alpha1.APIProposal{Requests: a.Requests},
		Justification:   a.Justification,
		RiskExplanation: a.RiskExplanation,
		Evidence:        a.Evidence,
		SessionID:       c.Session,
		RunID:           c.Run,
	}
	draft := &v1alpha1.SREProposal{ObjectMeta: metav1.ObjectMeta{Namespace: d.Namespace}, Spec: spec}

	live, err := d.preCheck(ctx)
	if err != nil {
		return catalog.Result{}, err
	}
	findings := proposal.EvaluateStatic(draft, d.Schemas)
	if e := connects(findings); e != nil {
		return catalog.Result{}, e
	}
	if e := malformed(findings); e != nil {
		return catalog.Result{}, e
	}
	var notes []string
	types := proposal.ReadRequestTypes(a.Requests)
	change, isRepository := proposal.RepositoryOf(draft)
	switch {
	case len(types) > 0:
		err = d.checkRead(ctx, types)
	case isRepository:
		spec.API, err = d.checkRepository(ctx, live, draft, change, findings)
		notes = markNote(live, change.Name)
	case slices.ContainsFunc(a.Requests, func(r v1alpha1.APIRequest) bool { return proposal.TouchesRepositories(r.RequestFields) }):
		err = otherRepositoryPatch(findings)
	default:
		err = d.reconcilerManaged(ctx, live, draft)
	}
	if err != nil {
		return catalog.Result{}, err
	}
	risks := make([]risk, len(findings))
	for i, f := range findings {
		risks[i] = risk{string(f.Reason), where(f), f.Explanation}
	}
	if e := unexplained(risks, a.RiskExplanation); e != nil {
		e.Details["findings"] = findings
		return catalog.Result{}, e
	}
	return d.dedupeAndCreate(ctx, spec, risks, notes...)
}

// dedupeAndCreate appends the notes to the message of a created proposal.
func (d Deps) dedupeAndCreate(ctx context.Context, spec v1alpha1.SREProposalSpec, risks []risk, notes ...string) (catalog.Result, error) {
	hash, err := ContentHash(&spec)
	if err != nil {
		return catalog.Result{}, err
	}
	dup, err := findDuplicate(ctx, d.Cluster, d.Namespace, hash, d.Expiry, d.now())
	if err != nil {
		return catalog.Result{}, fmt.Errorf("duplicate check: %w", err)
	}
	if dup != nil {
		return catalog.Result{}, dup.refuse()
	}

	obj := &v1alpha1.SREProposal{
		ObjectMeta: metav1.ObjectMeta{
			GenerateName: generateName,
			Namespace:    d.Namespace,
			Labels:       map[string]string{LabelContentHash: hash},
		},
		Spec: spec,
	}
	if err := d.Cluster.Create(ctx, obj); err != nil {
		return catalog.Result{}, createError(err)
	}
	return d.created(obj, risks, notes)
}

// preCheck refuses while kaddie is halted and returns the SREConfig it read
// to find out.
func (d Deps) preCheck(ctx context.Context) (*v1alpha1.SREConfig, error) {
	var cfg v1alpha1.SREConfig
	err := d.Cluster.Get(ctx, client.ObjectKey{Name: v1alpha1.SREConfigName}, &cfg)
	switch {
	case apierrors.IsNotFound(err):
		return nil, api.NewError(api.ReasonHalted, "SREConfig/default is missing, which means Halted: no proposal was created")
	case err != nil:
		if ctx.Err() != nil {
			return nil, err
		}
		return nil, api.NewError(api.ReasonHalted, "SREConfig/default could not be read, which means Halted: no proposal was created")
	case cfg.Spec.Mode != v1alpha1.ModeEnabled && cfg.Spec.Mode != v1alpha1.ModeExecutionPaused:
		return nil, api.NewError(api.ReasonHalted, "kaddie is halted: no proposal was created")
	}
	return &cfg, nil
}

// risk is a finding that the model must explain.
type risk struct{ reason, where, explanation string }

func unaddressed(risks []risk, explanation string) []string {
	var out []string
	for _, r := range risks {
		if slices.Contains(out, r.reason) {
			continue
		}
		if !regexp.MustCompile(`\b` + regexp.QuoteMeta(r.reason) + `\b`).MatchString(explanation) {
			out = append(out, r.reason)
		}
	}
	return out
}

// connects refuses a draft with an exec, attach, portforward or proxy request.
// This is not about risk: a request holds no command or path, and kaddie-ui
// sends none of the four, so a person could only dismiss such a proposal.
func connects(findings []proposal.Finding) *api.Error {
	return refuse(findings, proposal.ConnectSubresource,
		"a proposal can't carry out an exec, attach, portforward or proxy request, so it can't be created:",
		"A riskExplanation doesn't change this. A request has no field for the command exec runs or the path proxy calls, "+
			"and nothing holds open the connection attach and portforward need. "+
			"Rethink the fix as a change to an object: a patch that restarts or reconfigures the workload, a scale, or a pod eviction. "+
			"If only such a command would help, don't propose it: put it in your report and say why, for a person to judge and run themselves.")
}

// malformed refuses a draft that breaks a format rule of base §4.1. Unlike a
// protection finding, a broken format rule is not a risk a riskExplanation can
// accept: such a proposal is never created.
func malformed(findings []proposal.Finding) *api.Error {
	return refuse(findings, proposal.Malformed,
		"the proposal breaks the proposal format, so it can't be created:",
		"Fix each and resubmit.")
}

// refuse lists the findings with the reason between intro and advice, or
// returns nil when there are none. The details carry every finding, so the
// model sees the protections it would also have to explain.
func refuse(findings []proposal.Finding, reason proposal.Reason, intro, advice string) *api.Error {
	var b strings.Builder
	for _, f := range findings {
		if f.Reason == reason {
			fmt.Fprintf(&b, "- %s: %s\n", where(f), f.Explanation)
		}
	}
	if b.Len() == 0 {
		return nil
	}
	e := api.NewError(api.ReasonInvalidArguments, intro+"\n"+b.String()+advice)
	e.Details = map[string]any{"findings": findings}
	return e
}

func where(f proposal.Finding) string {
	if f.Request == proposal.NoRequest {
		return "the whole proposal"
	}
	return fmt.Sprintf("request %d", f.Request)
}

// unexplained refuses a proposal with a risk whose reason the explanation
// doesn't name, or returns nil when it names them all.
func unexplained(risks []risk, explanation string) *api.Error {
	codes := unaddressed(risks, explanation)
	if len(codes) == 0 {
		return nil
	}
	var b strings.Builder
	fmt.Fprintf(&b, "this proposal is flagged high risk, with %d finding(s):\n", len(risks))
	for _, r := range risks {
		fmt.Fprintf(&b, "- %s (%s): %s\n", r.reason, r.where, r.explanation)
	}
	if explanation != "" {
		fmt.Fprintf(&b, "Your riskExplanation doesn't name: %s. ", strings.Join(codes, ", "))
	}
	fmt.Fprintf(&b, "High risk doesn't stop a proposal. Resubmit it, or a lower-risk one, with a riskExplanation that names each of %s "+
		"and says, for each, why the change can't be avoided and which lower-risk alternatives you ruled out.", strings.Join(codes, ", "))
	e := api.NewError(api.ReasonRiskExplanationRequired, b.String())
	e.Details = map[string]any{"unaddressed": codes}
	return e
}

func createError(err error) error {
	var status apierrors.APIStatus
	if !errors.As(err, &status) {
		return err
	}
	msg := status.Status().Message
	switch {
	case apierrors.IsInvalid(err), apierrors.IsBadRequest(err), apierrors.IsRequestEntityTooLargeError(err), apierrors.IsForbidden(err):
		return api.NewError(api.ReasonRejected, "the API server rejected the proposal: "+msg)
	case apierrors.IsTimeout(err), apierrors.IsServerTimeout(err):
		return api.NewError(api.ReasonTimeout, msg)
	case apierrors.IsTooManyRequests(err):
		e := api.NewError(api.ReasonRateLimited, msg)
		if secs, ok := apierrors.SuggestsClientDelay(err); ok {
			e.Details = map[string]any{"retryAfterSeconds": secs}
		}
		return e
	}
	return err
}

func (d Deps) created(obj *v1alpha1.SREProposal, risks []risk, notes []string) (catalog.Result, error) {
	spec, err := catalog.JSON(obj.Spec)
	if err != nil {
		return catalog.Result{}, err
	}
	evidence := make([]session.ObjectRef, len(obj.Spec.Evidence))
	for i, e := range obj.Spec.Evidence {
		evidence[i] = session.ObjectRef{APIGroup: e.APIGroup, Kind: e.Kind, Namespace: e.Namespace, Name: e.Name}
	}
	msg := fmt.Sprintf("Proposal %s was created. A person will now review it in kaddie-ui and decide whether to execute it; "+
		"there is no further automated verdict to wait for. Don't propose it again.", obj.Name)
	if obj.Spec.Type == v1alpha1.ProposalTypeGit {
		msg = fmt.Sprintf("Proposal %s was created. Nothing is pushed yet: a person will review it in kaddie-ui and decide whether kaddie opens a pull request. "+
			"get_proposal shows the render, the decision and the pull request once they exist; don't wait for them. Don't propose it again.", obj.Name)
	}
	created := api.ProposalCreated{
		Name: obj.Name, UID: string(obj.UID), Spec: json.RawMessage(spec), Evidence: evidence, Message: msg,
	}
	if len(risks) > 0 {
		created.Message += " It is flagged high risk, and the person sees each finding next to your riskExplanation."
		created.HighRiskReason = risks[0].reason
	}
	created.Message = strings.Join(append([]string{created.Message}, notes...), " ")
	content, err := catalog.JSON(created)
	if err != nil {
		return catalog.Result{}, err
	}
	return catalog.Result{
		ContentType: api.ContentTypeProposalCreated,
		Content:     content,
		Attribution: namespacesOf(&obj.Spec),
	}, nil
}

func namespacesOf(spec *v1alpha1.SREProposalSpec) api.Attribution {
	var ns []string
	if spec.API != nil {
		for _, r := range spec.API.Requests {
			if r.Namespace != "" {
				ns = append(ns, r.Namespace)
			}
			if r.Resource == "namespaces" && r.APIVersion == "v1" && r.Name != "" {
				ns = append(ns, r.Name)
			}
			if r.Verb == v1alpha1.RequestVerbCreate {
				var body struct {
					Metadata struct {
						Namespace string `json:"namespace"`
					} `json:"metadata"`
				}
				if json.Unmarshal([]byte(r.Body), &body) == nil && body.Metadata.Namespace != "" {
					ns = append(ns, body.Metadata.Namespace)
				}
			}
		}
	}
	return attribution.New(ns, false, nil)
}
