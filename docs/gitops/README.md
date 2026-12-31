# Change git through Kaddie

When Argo CD, Flux or a pipeline deploys an object from git, a change made in
the cluster doesn't last. Kaddie changes the git repository instead. The agent
drafts file edits, an operator approves them in kaddie-ui, and
kaddie-git-adapter opens a pull request. A person merges it on the git host.

Kaddie works with GitHub, GitLab, Gitea and Forgejo. See
[Access to the git host](../deployment.md#access-to-the-git-host) for what each
one needs.

## The risk you accept

**Kaddie's built-in protections don't stop a change.** They look for changes
to Secrets, RBAC, admission configuration, CI files and other sensitive
targets. They are evaluated so that the operator can decide, and they are
enforced nowhere, not even when the change is pushed:

1. kaddie-tools evaluates them before a proposal exists. The agent must explain
   every match.
2. kaddie-ui shows each match to the operator as a high-risk flag, with its
   reason.
3. The operator decides.

An operator who approves a high-risk proposal creates a pull request for it.
That pull request still needs a review and a merge on the git host. Anyone who
can merge there can merge it. The rules of your git host and the admission
policies of your cluster are what can still stop it.

This is the main risk of changing git through Kaddie. A proposal that changes
the cluster directly works the same way: an operator can execute whatever their
own RBAC allows.

## What you must set up

Kaddie doesn't check any of these. Meet them for every repository before you
[register it](repositories.md).

- **Protect the target branch.** Allow no direct push, no force push and no
  deletion.
- **Decide how many approvals a merge needs.** Kaddie requires no number.
- **Limit kaddie's user on the git host.** It must not be able to approve,
  merge, bypass a branch rule or change settings. See
  [Access to the git host](../deployment.md#access-to-the-git-host).
- **Turn auto-merge off**, at least for kaddie's pull requests.
- **Route each pull request to the owners of the changed files**, with
  `CODEOWNERS` or what your git host has for it.
- **Limit the identity that the reconciler applies the repository with.** Use
  one identity per tenant or application, and restricted projects. Without
  that, whoever can merge to the repository has all the privileges of the
  reconciler.
- **Keep plaintext secrets out of the repository, and out of its history.**
  File contents reach the LLM and the session store without redaction. The
  rendered objects are stored in the proposal, where anyone who can read
  proposals can read them.

We also recommend these two:

- **Require a branch to be up to date before it merges.** Kaddie renders a
  change against the commit it started from. If the target branch has moved,
  the merge can have another result. kaddie-git-adapter pushes to a branch only
  once, so a stale pull request has to be closed and drafted again.
- **Cover the reconciler's identity with admission policies.** Use
  ValidatingAdmissionPolicy, Kyverno or similar. Cover Secrets and the kinds
  that deliver them, RBAC, admission configuration, and the image and
  ServiceAccount of workloads in the namespaces the agent may propose for. An
  admission policy is the last check on a change that no one noticed.

## How Kaddie knows what git deploys

Kaddie goes by the marks that a reconciler leaves on the live object. See
[Objects that a reconciler deploys](../tools.md#objects-that-a-reconciler-deploys)
for the list.

**Kaddie doesn't recognize an object that a pipeline applies, or that Argo CD
tracks by label.** The agent can then propose a change in the cluster, which
the next deploy undoes. With Argo CD, use annotation tracking: set
`application.resourceTrackingMethod: annotation` in the ConfigMap `argocd-cm`.

## What the render shows

kaddie-git-adapter renders each deploy path before and after the change. The
operator sees which objects differ. The render is a prediction of what the
reconciler will do, and it can be wrong. See
[What a render can't show](../deployment.md#what-a-render-cant-show).

A change can also edit a file outside every deploy path, such as a Kustomize
base. Kaddie then renders the deploy paths that can read such a file, and shows
those that do. If none reads it, what that edit does is unknown. The proposal
shows `Unrenderable` with the reason `UnconsumedPath` and is high risk. An
operator can approve it after confirming that.

### When a render waits

Some problems stop a render until a person fixes them. The proposal then shows
`Waiting` with a reason, in kaddie-ui and in `status.render`. It can be
dismissed but not approved. kaddie-git-adapter tries again at most a minute
later each time, and renders the change once the problem is gone. The agent
isn't told.

| Reason | What to do |
|---|---|
| `NoGitCredential` | Add a key for the host to the git credentials Secret. |
| `GitCredentialRefused` | Check the token's scopes and its user's access. A GitHub App works only on a host of the kind `github`. |
| `RepositoryNotFound` | Correct `url` in `SREConfig`, or give the token's user access to the repository. With a GitHub App, install the app on the repository. |
| `BranchNotFound` | Create the branch, or correct `targetBranch` in `SREConfig`. |
| `RepositoryURLNotSupported` | Set an `https://` address in `SREConfig`. `ssh://` isn't supported. |
| `HostNotSupported` | Add the host to `gitAdapter.hostKinds`. See [Declare the kind of a private host](../deployment.md#declare-the-kind-of-a-private-host). |
| `UnregisteredRepository` | Register the repository again, or dismiss the proposal. |

A proposal that already has a render keeps it. After any other failure, such as
a git host that doesn't answer, `status.render` doesn't change. The log line
`render not recorded, will try again` and the metric
`kaddie_git_adapter_renders_total` with the phase `Retried` give the reason.

### What a sync leaves

A sync also leaves most fields that someone added by hand. See
[What a sync does to a field added by hand](../deployment.md#what-a-sync-does-to-a-field-added-by-hand).

## Keep Kaddie's own chart in git

You can register the repository that holds the values of this chart, with a
deploy path for the chart. The agent can then propose changes to Kaddie's own
install.

- **Read access.** The chart turns each entry of `agentRead.extraResources`
  into `get`, `list` and `watch` rules of the ClusterRole `kaddie-agent-read`,
  and into nothing else. An entry widens only what the agent can read.
- **What the operator sees.** The render of such an entry is a patch of
  `kaddie-agent-read`. It isn't high risk when the resulting rules hold nothing
  that the agent must never read, such as Secrets. Any other patch of the role
  is high risk. The chart refuses to render a forbidden entry, so the proposal
  shows `Unrenderable`.
- **Other values.** An edit of any other value or file of the chart renders to
  objects in `kaddie-system`. kaddie-ui flags those as high risk. A change to
  `tools.sources` is one of them.
- **Edits in the cluster.** With drift correction on, the reconciler reverts a
  change to `kaddie-agent-read` made in the cluster. While the role has a reconciler's
  mark, kaddie-tools therefore refuses a proposal that patches the role and
  tells the agent to add the entry in git. For this check, the chart lets
  kaddie-tools `get` this one ClusterRole.
- **Certificates.** With `tls.mode: certManager`, the chart's certificates are
  cert-manager objects that render the same on every sync, so a sync never
  rotates a key. Install cert-manager before the first sync. The reconciler
  must render with the API versions of the cluster, or the chart's check for
  `cert-manager.io/v1` fails. Argo CD and Flux do this. If a pipeline runs
  `helm template`, pass `--api-versions cert-manager.io/v1`.

To move an existing install to git, see
[Move a hand-installed chart to Argo CD or Flux](../deployment.md#move-a-hand-installed-chart-to-argo-cd-or-flux).

## When something goes wrong

The [runbook](../runbook.md#stop-changes-through-git) has the steps that stop
proposals, pushes, pull requests and syncs. The
[audit policy](../audit-policy.md#detections-over-the-git-hosts-log) has the
queries to run on the log of your git host.
