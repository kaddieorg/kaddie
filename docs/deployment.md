# Deploy Kaddie

This guide is for the cluster administrator who installs Kaddie. It covers
what to create first, how to enable the system and what the chart doesn't do.

For the break-glass steps, see the [runbook](runbook.md). For the audit
policy and the detections, see the [audit policy](audit-policy.md). To give
the agent tools from outside the cluster, see [Tool sources](tools.md).

## Prerequisites

1. Kubernetes 1.28 or later. The chart refuses to install on older versions.
2. [cert-manager](https://cert-manager.io/docs/installation/) when `tls.mode: certManager`. In that mode the chart refuses to render on a cluster that doesn't serve
   `cert-manager.io/v1`.

   With `tls.mode: existing`, you don't need cert-manager. You create the TLS
   Secrets yourself instead (see [TLS](#tls)).

3. An OIDC issuer that your kube-apiserver trusts, for kaddie-ui. kaddie-ui
   signs people in there and calls the Kubernetes API with their ID token.
   See [kaddie-ui and OIDC](#kaddie-ui-and-oidc).

## Install

Install the chart, create the Secrets it names, then bind your operators.

1. **Install the chart.** Install a published release. Its chart pins every
   image by digest, and every image is signed:

   ```sh
   helm install kaddie oci://ghcr.io/kaddieorg/charts/kaddie --version 0.1.0 --namespace default
   ```

   To check the signatures first, see
   [Verify a release](upgrading.md#verify-a-release).

   The chart in a git checkout has all-zero placeholder digests. They render
   but pull nothing. To install from a checkout, set each component's
   `image.digest` by hand, and `image.repository` for your own builds.

   kaddie-ui is off by default. To install it, set the values in
   [kaddie-ui and OIDC](#kaddie-ui-and-oidc).

2. **Create the Secrets.** The install notes list exactly the Secrets the Deployments
   mount, each with the command that creates it:
   - `kaddie-agent-llm`, the LLM API key (`apiKey`)
   - `kaddie-redaction-key`, the key kaddie-tools tags redacted values with
     (`hmacKey`, 32 random bytes from `openssl rand -base64 32`). kaddie-tools
     reads the key once, at startup. After you rotate it and restart
     kaddie-tools, every tag changes: a value no longer has the tag it had in
     older sessions.
   - with kaddie-ui registered as a confidential OIDC client: the Secret named
     by `ui.oidc.clientSecretName` (default `kaddie-ui-oidc`), key
     `clientSecret`. A public client needs no Secret: set
     `ui.oidc.clientSecretName` to `""`.
   - with an OIDC issuer that has a private CA: the Secret named by
     `ui.oidc.caSecretName`, key `ca.crt`
   - the Secret named by `sessions.store.custom.secretName`, with a custom
     store driver - varies per driver, can store db or cloud storage credentials
   - with `tls.mode: existing` (no cert-manager): the TLS Secret of every server (`kaddie-sessions-tls`, `kaddie-tools-tls`, `kaddie-ui-tls`) and `kaddie-ca`
   - to let the agent read git repositories and propose changes to them: the
     Secret named by `gitCredentialsSecretName` (default
     `kaddie-git-credentials`), one key per git host. It is optional (see
     [Git repositories](tools.md#git-repositories)). kaddie-tools and
     kaddie-git-adapter mount it.
   - with tool sources in `tools.sources`: each source's credential Secret,
     CA bundle and client certificate (see [Tool sources](tools.md#credentials))

   Print the notes again with `helm get notes kaddie --namespace default`.

3. **Bind your operators.** Bind your humans to the `kaddie-operator`
   ClusterRole with `rbac.operators`, or with your own ClusterRoleBinding. The
   notes warn while the list is empty. Name each user and group as the
   kube-apiserver sees them, with your OIDC prefixes, for example
   `oidc:oncall-sre`.
4. **Review RBAC.** The notes print `kubectl auth can-i --list` for each
   ServiceAccount. Run them to review what every component can do.

Kaddie is running when every pod in `kaddie-system` is `Ready`:

```sh
kubectl -n kaddie-system get pods
```

The system is still `Halted`. The next section shows how to enable it.

### Enabling the system

A fresh install is `Halted`. While halted, no component can take any action: the agent makes
no LLM calls, no session starts and kaddie-ui executes no proposal.
When you're ready, create it with the command from the install notes:

```sh
kubectl apply -f - <<'YAML'
apiVersion: kaddie.org/v1alpha1
kind: SREConfig
metadata:
  name: default
spec:
  mode: Enabled
  reason: "Fresh install"
YAML
```

SREConfig is a cluster scoped singleton. Helm doesn't own the object. `helm upgrade`, `helm uninstall`, a reinstall and any reconciler sync leave it untouched.

You can keep `SREConfig` in git and apply it with Argo CD or Flux. The manifest
can set `mode`, `reason` and `changedBy`. The manifest that creates the object
must set `mode`, or the object is created `Halted`. The identity that applies
the manifest needs write access to `sreconfigs`.

When a reconciler applies the manifest, git holds the run state. To pause, halt
or enable Kaddie, change the manifest. A `kubectl patch` of a field the manifest
sets lasts only until the next sync. To halt at once, suspend the reconciler's
sync of this object, then patch it (see [L1](runbook.md#l1-halt-kaddie)).

While the mode is `Enabled`, the agent can propose a pause or a halt as a change
to that manifest. The way back is a change you make by hand. A paused Kaddie
opens no pull request, and a halted one starts no session.

### The General page of kaddie-ui

**Settings**, then **General**, shows the run state and who set it. What the
page offers depends on the mode:

| Mode | What the page offers |
|---|---|
| `SREConfig/default` doesn't exist, as after a first install | The command that creates it, and the same object as a file for a repository that your reconciler deploys. The page can't change the run state. |
| `Halted` | The `kubectl` command that sets `Enabled`. If a reconciler deploys `SREConfig`, the lines to set in its manifest. The page can't lift a halt. |
| `ExecutionPaused` | The page sets the new mode itself, with your permissions. If a reconciler deploys `SREConfig`, it gives you the lines for the manifest. |
| `Enabled` | You give a reason, and the page writes a request to Kaddie. Kaddie drafts the change, and nothing changes until you apply it. If a reconciler deploys `SREConfig`, you send the change to a pull request, and it takes effect after the merge and the sync. |

A halt that you ask Kaddie for is therefore not immediate. To stop Kaddie at
once, use [L1](runbook.md#l1-halt-kaddie).

Lifting a halt resumes nothing by itself. Stopped runs stay stopped, and
triggers fire the next time they match.

## Who owns the agent's read role

The `kaddie-agent-read` ClusterRole is the only thing that decides what the
agent can read. Who owns its rules depends on how you install the chart:

- **By hand, with Helm.** The chart creates the role on first install, and you
  own its rules from then on. `helm upgrade` doesn't change them, and
  `helm uninstall` keeps the role. The upgrade notes list new kinds in the
  shipped list that your role lacks.
- **With Argo CD or Flux.** Git owns the rules. They are the shipped list plus
  `agentRead.extraResources`. To add a kind, add an entry to that value in git.
  The reconciler reverts changes you make in the cluster.

Each entry in `agentRead.extraResources` gives `get`, `list` and `watch` on one
resource, and nothing else.

There is no setting for this. The chart looks for the mark that a reconciler
leaves on the role: the annotation `argocd.argoproj.io/tracking-id`, or the
labels `helm.toolkit.fluxcd.io/name` and `helm.toolkit.fluxcd.io/namespace`
(for a Flux Kustomization, `kustomize.toolkit.fluxcd.io/name` and
`kustomize.toolkit.fluxcd.io/namespace`).

Flux reverts changes made in the cluster only when the HelmRelease sets
`spec.driftDetection.mode: enabled`. Argo CD does so only when the Application
has `selfHeal` on.

### Move a hand-installed chart to Argo CD or Flux

**The move replaces the rules of `kaddie-agent-read` with what your values
declare.** Copy the rules you added in the cluster first, or the agent loses
them.

1. **Copy the rules you added.** Print the role:

   ```sh
   kubectl get clusterrole kaddie-agent-read -o yaml
   ```

   Rules you or an executed read proposal added are at the end, after the
   shipped ones. Add an entry for each to the values in git:

   ```yaml
   agentRead:
     extraResources:
       - {group: cert-manager.io, resource: certificates}
   ```

2. **Copy your other values.** Print them with
   `helm get values kaddie --namespace default`, and put them in git too.

3. **Create the Argo CD Application or the Flux HelmRelease.** Keep the release
   name and namespace you installed with. This is a HelmRelease for the release
   `kaddie` in `default`, with the chart and a values file in one git
   repository:

   ```yaml
   apiVersion: helm.toolkit.fluxcd.io/v2
   kind: HelmRelease
   metadata:
     name: kaddie
     namespace: default
   spec:
     interval: 1h
     driftDetection:
       mode: enabled
     chart:
       spec:
         chart: charts/kaddie
         reconcileStrategy: Revision
         sourceRef:
           kind: GitRepository
           name: kaddie-install
         valuesFiles:
           - charts/kaddie/values.yaml
           - kaddie-values.yaml
   ```

   `reconcileStrategy: Revision` makes Flux deploy each commit. Without it, Flux
   waits for a new chart version and ignores a change to the values file.

4. **With Argo CD, sync.** Argo CD renders the chart without reading the
   cluster, so the first sync replaces the rules. You're done.

5. **With Flux, hand the role over.** Flux runs a Helm upgrade, which finds your
   unmarked role and leaves it alone. Until you hand it over,
   `agentRead.extraResources` changes nothing. Wait until the HelmRelease is
   `Ready`. Then put Flux's labels on the role, with the name and namespace of
   the HelmRelease, and force an upgrade:

   ```sh
   kubectl label clusterrole kaddie-agent-read \
     helm.toolkit.fluxcd.io/name=kaddie helm.toolkit.fluxcd.io/namespace=default
   now="$(date +%s)"
   kubectl annotate helmrelease kaddie --namespace default --overwrite \
     reconcile.fluxcd.io/requestedAt="$now" reconcile.fluxcd.io/forceAt="$now"
   ```

Check that the role has the rules you copied:

```sh
kubectl get clusterrole kaddie-agent-read -o yaml
```

## kaddie-ui and OIDC

kaddie-ui has no login and no Kubernetes permissions of its own. People sign
in through your OIDC issuer, and kaddie-ui uses each person's ID token as
their Kubernetes credential.

The browser signs in at the issuer with the authorization code flow and PKCE.
kaddie-ui then sends the ID token with every request to the kube-apiserver.
The API server authenticates the person, and your RBAC decides what they can
see, dry-run and execute. The audit log records the person, not a
ServiceAccount.

**The kube-apiserver must trust your issuer and accept kaddie-ui's client ID.**
Otherwise sign-in succeeds at the issuer, but kaddie-ui answers every request
with `401 Unauthorized`.

To set up kaddie-ui:

1. **Register a client at your issuer.** Use the redirect URI
   `https://<ui host>/auth/callback` and the post-logout redirect URI
   `https://<ui host>/`. The client can be confidential or public.
2. **Configure the kube-apiserver to trust the issuer.** Set the issuer URL,
   kaddie-ui's client ID, the username and groups claims and their prefixes.
   Use the `--oidc-*` flags on 1.28 and 1.29, or structured authentication
   configuration from 1.30. On a managed cluster, use your provider's OIDC
   identity provider setting.
3. **Set the chart values.** The chart refuses to render kaddie-ui without
   `ui.oidc.issuer` (an `https` URL) and `ui.oidc.clientID`:

   ```yaml
   ui:
     enabled: true
     oidc:
       issuer: https://idp.example.com
       clientID: kaddie-ui
       scopes: [openid, email, groups]
     ingress:
       enabled: true
       host: kaddie.example.com
   ```

   `ui.oidc.scopes` must include `openid`, and must request the claims your
   API server has been configured to read.

4. **Create the OIDC Secrets.** See [Create the Secrets](#install).
5. **Bind your operators with the prefixed names.** See
   [Bind your operators](#install).

Sign in to kaddie-ui to confirm. It shows your identity as the API server sees
it, with your prefixes, for example `oidc:alice@example.com`.

## TLS

Every in-cluster hop uses TLS. The one exception, by default, is the hop from
your ingress controller to kaddie-ui. See
[kaddie-ui behind your ingress](#kaddie-ui-behind-your-ingress).

Choose how the servers get their certificates with `tls.mode`:

**`certManager` (default):** The chart renders a self-signed CA and one
certificate per server. cert-manager issues and renews them, and the chart
generates no key material. Install cert-manager first (see
[Prerequisites](#prerequisites)).

**`existing`:** The chart mounts Secrets you create, under the same names. The
install notes list them.

### kaddie-ui behind your ingress

Your ingress controller terminates the browser's TLS connection with your own
public certificate. Set it with `ui.ingress.tlsSecretName`, or however your platform
issues public certificates. The chart doesn't support TLS passthrough.

**By default (`ui.tls.terminateAt: ingress`), the hop from the ingress
controller to the kaddie-ui pod is plain HTTP.** kaddie-ui serves HTTP on 8443,
the chart issues no `kaddie-ui-tls`, and the controller needs no backend TLS
settings.

Whoever can read traffic on your pod network can read every user's ID token and potentially act as that user in the cluster.

Keep the default only when something else encrypts the network between the
controller and the pod, such as a service mesh with mTLS.

**To encrypt the hop, set `ui.tls.terminateAt: pod`.** kaddie-ui then serves
only HTTPS, with `kaddie-ui-tls` from the chart's CA and the ingress controller opens a
second TLS connection to the pod.

Configure the ingress controller to speak HTTPS to the pod and to verify it against
the `ca.crt` of `kaddie-ca`. Without verification, the hop is encrypted but
not authenticated.

Don't point the ingress controller at `kaddie-ca` itself. With `tls.mode: certManager`
that Secret also holds the CA's private key. Copy only the certificate:

```sh
kubectl -n kaddie-system create secret generic kaddie-ui-backend-ca \
  --from-literal=ca.crt="$(kubectl -n kaddie-system get secret kaddie-ca -o jsonpath='{.data.ca\.crt}' | base64 -d)"
```

The CA keeps its key for its 10-year lifetime, so the copy stays valid. For
ingress-nginx, set these in `ui.ingress.annotations`:

```yaml
nginx.ingress.kubernetes.io/backend-protocol: HTTPS
nginx.ingress.kubernetes.io/proxy-ssl-secret: kaddie-system/kaddie-ui-backend-ca
nginx.ingress.kubernetes.io/proxy-ssl-verify: "on"
nginx.ingress.kubernetes.io/proxy-ssl-name: kaddie-ui.kaddie-system.svc
```

Other controllers and Gateway API implementations have an equivalent backend
TLS setting. Give it the same CA and server name.

## kaddie-sessions

kaddie-sessions stores session transcripts and runs the session API. Plan for
it as a single pod.

### One writer

kaddie-sessions is a single logical writer. It runs as one replica, and the
chart refuses more. While its pod is down, no new session or run starts, human
or automatic, until the pod restarts or is rescheduled.

Proposals already created are unaffected. The kill switch doesn't depend on
kaddie-sessions. Several replicas are not supported.

### Sizing

Trigger evaluation runs in the kaddie-sessions process, so it shares CPU and
memory with the session API that people use. kaddie-sessions keeps the objects
of every watched kind in memory and evaluates a `when` expression each time one
changes. Both costs grow with the size of the cluster.

The chart's defaults suit a small cluster. `sessions.resources` requests 100m
CPU and 128Mi of memory, with a 512Mi memory limit. Raise them for a large
cluster, or when you watch a kind with many objects, such as pods.
`kaddie_sessions_trigger_evaluations_total` shows which triggers do the work.
Follow streams also use memory (`sessions.api.follow.maxStreams`, default
1000).

### What kaddie-sessions trusts

kaddie-sessions trusts kaddie-ui to say who a person is. kaddie-ui sends each
request with its own ServiceAccount token and an assertion of the person's
identity. kaddie-sessions accepts the assertion only with that token.

Whoever controls kaddie-ui, or holds a valid token for its ServiceAccount, can
assert any user. They can read the sessions that user can read, and start
sessions in that user's name. They can't act on the cluster as that user,
because that takes the user's own ID token. Getting a ServiceAccount token
takes `create` on `serviceaccounts/token` for `kaddie-ui`, or a pod that runs
as it in `kaddie-system`. The `UD5` detection reports token requests and new
bindings for that ServiceAccount.

### Exposing the webhook port

Webhooks are off by default. With `sessions.webhooks.enabled: true`,
kaddie-sessions listens on a second port (`sessions.webhooks.port`, default
9443) behind the `kaddie-sessions-webhooks` Service. The port serves only
`POST /webhooks/<path>`, never the session API. The chart creates no Ingress
for it. The NetworkPolicy admits the namespace of your ingress controller
(`sessions.networkPolicy.ingressNamespaceSelector`) and kaddie-sessions pods.
The port uses the API's TLS certificate, so an ingress that verifies it must
expect the name `kaddie-sessions.kaddie-system.svc`.

When your ingress exposes the port, anyone who can reach the ingress can send
requests to the process that holds the session store and the agent's read
role:

- Each request must carry the trigger's bearer token or HMAC signature. A body
  over 64 KiB is refused, and each path has a rate limit
  (`sessions.webhooks.rateLimitPerMinute`, default 60).
- The rate limit applies before authentication. Someone who knows a path can
  use it up and block your real sender.
- Whoever holds a token or key can start sessions, within your budgets, and put
  their own text in front of the model.
- A signature covers only the body and carries no timestamp, so a captured
  request can be sent again. The instance and its cooldown limit what a repeat
  starts.

Leave webhooks disabled if you don't use a webhook trigger.

### Store drivers

kaddie-sessions supports pluggable _storage drivers_:
sidecar containers in the kaddie-sessions pod that persist transcripts to a data store.
The two containers talk gRPC over a Unix socket they share
(`sessions.store.socket`).

Choose the driver with `sessions.store.driver`:

**`filesystem` (default):** The first-party `kaddie-store-fs` driver, which
writes to a PersistentVolumeClaim. See [Filesystem driver](#filesystem-driver).

**`custom`:** Your own driver image, set with `sessions.store.custom.image`. It
reads its credentials from the Secret named by
`sessions.store.custom.secretName`, mounted only into the driver container.
Declare the network access it needs in `sessions.store.custom.egress` (see
[Driver egress](#driver-egress)).

A driver treats transcripts as opaque bytes: it never parses, rewrites or logs
them. Each driver reports what it supports to kaddie-sessions, such as size
limits and whether the backend handles retention (`NativeRetention`).

### Filesystem driver

The default store is the first-party filesystem driver on a
PersistentVolumeClaim:

- A `ReadWriteOnce` volume attaches to one node, which ties kaddie-sessions to
  that node. The chart renders the Deployment with the `Recreate` strategy and
  one replica, because a second pod couldn't attach the volume. If the node is
  lost, the pod can't start elsewhere until the volume is released.
- Use block storage, not a network filesystem such as NFS. A network filesystem
  can lose a write the driver already reported as stored, for example when its
  server crashes.
- kaddie-sessions applies `sessions.retentionDays` itself with the filesystem
  driver. A driver that declares `NativeRetention` leaves expiry to you, in the
  backend. S3 and PostgreSQL drivers are not supported.

### Driver egress

A custom store driver runs as a sidecar in the kaddie-sessions pod, so it shares
the pod's network identity. The egress you declare in
`sessions.store.custom.egress` is added to the pod's NetworkPolicy, and
kaddie-sessions can reach it too. Declare only what the driver needs.

## kaddie-git-adapter

kaddie-git-adapter renders each Git proposal before and after its change, and
records in the proposal what would change in the cluster. Once an operator
approves the proposal in kaddie-ui, it pushes the change as one commit to a new
branch, `kaddie/<proposal UID>`, and opens a pull request. It never merges, and
never pushes to a branch that exists. It does nothing until a repository is
registered in `SREConfig/default` and the git credentials Secret has a key for
its host. A host other than `github.com` and `gitlab.com` also needs
[a kind](#declare-the-kind-of-a-private-host).

The pod has two containers. `controller` talks to the Kubernetes API and to
your git hosts. `render-sandbox` runs Helm and Kustomize on what the repository
contains. It gets no ServiceAccount token, no git credential and no
configuration. Two replicas run by default: one leads and the other takes over
when it goes away.

### Network access

The pod's NetworkPolicy admits cluster DNS and two sets of addresses, which
default to any address on the usual ports. Narrow both at install time:

```yaml
gitAdapter:
  networkPolicy:
    kubeAPIServer:
      cidrs: [192.0.2.10/32]
      ports: [6443]
    gitHosts:
      cidrs: [203.0.113.20/32]
      ports: [443]
```

For `kubeAPIServer`, use the addresses and port of
`kubectl get endpoints kubernetes`. Most network plugins check the address
behind the Service, not the Service's own. The same holds for a git host that
runs in the cluster: use the addresses and port of its pods.

For `github.com`, admit the addresses of `api.github.com` too.
kaddie-git-adapter calls GitHub's API there.

### Access to the git host

kaddie-git-adapter opens pull requests on GitHub, GitLab, Gitea and Forgejo.
Each git host has a *kind*, which names the API that kaddie-git-adapter uses
for it:

| Kind | Hosts |
|---|---|
| `github` | github.com and GitHub Enterprise Server |
| `gitlab` | gitlab.com and GitLab 16.7 or later on your own host |
| `gitea` | Gitea and Forgejo |

GitLab calls a pull request a merge request. These docs say pull request for
every host.

Two setups are not supported:

- A GitLab that is served below a path of its host, such as
  `https://example.com/gitlab`
- GitHub Enterprise Cloud with data residency

#### Declare the kind of a private host

`github.com` and `gitlab.com` are built in. Declare every other host in
`gitAdapter.hostKinds`:

```yaml
gitAdapter:
  hostKinds:
    git.example.com: gitea
    github.example.com: github
    gitlab.example.com: gitlab
```

The key is the host name in lower case, without a port, as in the git
credentials Secret. `helm upgrade` rolls the kaddie-git-adapter pods, and the
new kinds count when they are `Ready`.

**A host with no kind gets no pull request.** kaddie-git-adapter sends it
nothing, and a proposal for it shows `Waiting` with the reason
`HostNotSupported`. This holds for a Gitea or Forgejo host too.

kaddie-git-adapter doesn't start when a kind is unknown, or when `github.com`
or `gitlab.com` has another kind than its own. Its log names the key.

kaddie-tools needs no kind. It reads every host over git.

#### Create the credential

Give kaddie a user of its own on the git host, with write access to the
registered repositories and no administrator rights. Its credential goes into
the git credentials Secret, under the host's key. kaddie-tools reads with the
same credential.

| Kind | Credential |
|---|---|
| `github` | A GitHub App, or a token of kaddie's user |
| `gitlab` | A token with the scopes `api` and `write_repository`. Its user needs the Developer role. |
| `gitea` | A token of kaddie's user with the scopes `write:repository` and `write:issue` |

On GitHub, a GitHub App or a fine-grained token needs these repository
permissions:

- Contents: read and write
- Pull requests: read and write
- Commit statuses: read and write
- Issues: read
- Metadata: read

A classic token needs the scope `repo`.

With a GitHub App, the app is kaddie's user. Install it on the registered
repositories only. See [Use a GitHub App](tools.md#use-a-github-app) for what
goes into the Secret.

#### Protect the other branches

The credential could also push to other branches, so protect them on the host:

- Allow no direct push to the target branch, and require an approval by
  someone other than kaddie's user to merge.
- Allow kaddie's user to push only to `kaddie/**`.

In Gitea, add a branch protection rule for the target branch:

- Leave direct pushes and force pushes off.
- Turn on the merge whitelist and the approvals whitelist, and leave kaddie's
  user out of both.

Branch rules don't cover everything that write access allows. kaddie's user can
also edit and close the pull requests of other people, and push tags. Protect
the tags of the repository if something deploys from them. The detection
[GD3](audit-policy.md#gd3-the-credential-did-something-that-kaddie-git-adapter-doesnt)
finds such use in the log of the git host.

[Change git through Kaddie](gitops/README.md#what-you-must-set-up) has the
full list of what to set up for a repository.

### What the pull request shows

Every pull request has the label `kaddie-generated`, which
kaddie-git-adapter creates in the repository when it is missing. The body names
the operator who approved the change, and lists the risks that
kaddie-git-adapter found, the affected deploy paths and the changed files. What
the agent wrote is in a code block marked untrusted.

The commit has the status `kaddie/static-checks`. It succeeds for a high-risk
change too, and its description then gives the number of risk findings.

### When an approved proposal gets no pull request

`status.pushFailure.reason` names a failure that closes the proposal:

| Reason | Meaning |
|---|---|
| `BaseTooOld` | The commit that the change starts from isn't on the target branch, or is more than 500 commits behind. |
| `EditsDontApply` | An edit doesn't apply to that commit. `details` names the edit. |
| `TreeMismatch` | The files that the edits make aren't the ones that the operator approved. |
| `TooLarge` | The repository is over `gitAdapter.limits.repoBytes` or `repoFiles`. |
| `PushRejected` | A branch rule or a hook of the git host refuses the push. Check that the rules let kaddie's user push to `kaddie/**`. |
| `ForeignBranch` | The proposal's branch holds a commit that kaddie-git-adapter didn't make. Find out who pushed it. |
| `HostNotSupported` | The git host has no kind in `gitAdapter.hostKinds`, or it doesn't answer the API of its kind. See [Declare the kind of a private host](#declare-the-kind-of-a-private-host). |

Fix the cause, then ask for a new change. A closed proposal isn't tried again.

kaddie-git-adapter tries again after any other failure, at most a minute later
each time. The log line `no pull request yet, will try again` and the metric
`kaddie_git_adapter_push_failures_total` give the reason:

| Reason | What to do |
|---|---|
| `NoGitCredential` | Add a key for the host to the git credentials Secret. |
| `GitCredentialRefused` | Check the token's scopes and its user's access. A GitHub App works only on a host of the kind `github`. |
| `BranchNotMade` | The git host didn't make the branch and named no rule against it. Read the git host's log. A branch named `kaddie` also causes this. |
| `PullRequestExists` | The branch has a pull request with another title than kaddie-git-adapter gives. Restore the title if kaddie-git-adapter opened it. |

### What happens to an open pull request

kaddie-git-adapter follows each pull request until it is merged or closed, and
records the outcome in `status.pr` of the proposal. It never reopens or merges
one.

| Event | On the git host | `status.pr` |
|---|---|---|
| Someone merges it | Nothing | `Merged`, with the merge commit, when it was merged, who merged it and who approved it |
| Someone else pushes to its branch, and it is merged before the next check | The status fails on that commit, and a comment names it and the commit that kaddie pushed | `Merged`, as for any merge |
| Someone closes it, or deletes its branch | Nothing | `Closed`, `ClosedByReviewer` |
| Someone else pushes to its branch | The status fails, a comment names the commit, and the pull request is closed | `Closed`, `ForeignCommit` |
| The proposal is older than `proposals.expirySeconds` | The pull request is closed | `Closed`, `Expired` |
| The mode is `Halted`, or `SREConfig/default` is missing | The pull request is closed | `Closed`, `Halted` |
| The mode is `ExecutionPaused` | The status fails, and one comment for each pause says why. The status recovers when the mode is `Enabled` again. | `Open` |

The approvers are those whose approval counts on the git host. An approval that
was dismissed, or that a user without write access gave, isn't recorded.

A pull request is checked again when its repository's entry in `SREConfig`
changes, when the mode returns to `Enabled`, and every
`gitAdapter.recheckIntervalMinutes` (15 by default, 60 at most). The check also
corrects the pull request's text, so an edit of the text by hand doesn't last.
A change that no longer passes gets the failing status with the reason, and the
pull request stays open.

The git host doesn't notify kaddie. A merge, a close or a foreign commit is
noticed at the next check, so up to `recheckIntervalMinutes` later.

The log lines `pull request merged` and `pull request closed` hold the
proposal, the session, the number of the pull request and the reason. The metric
`kaddie_git_adapter_prs_open` is the number of open pull requests, and
`kaddie_git_adapter_prs_total` counts those opened, merged and closed.

These settings of the git host make the lifecycle hold:

- Require the status `kaddie/static-checks` to merge into the target branch.
  Without this rule, neither a pause nor a commit by someone else stops a
  merge.
- Make new commits dismiss earlier approvals.
- Use kaddie's user for nothing else. A pull request that this user closes by
  hand is recorded as closed by kaddie-git-adapter.

The branch stays on the git host after its pull request is closed.
kaddie-git-adapter deletes no branches, not even one whose pull request
could never be opened. For that one it logs `the branch stays on the git host
without a pull request`. Delete such branches yourself.

kaddie-git-adapter acts only on the pull request that the approval leads to.
From `status.pr` it takes the number and nothing else. The branch must be
`kaddie/<UID of the proposal>` in the registered repository, and the recorded
commit must be the one that the approved files give. A proposal without an
approval gets no call to the git host. When the record doesn't match, the log
line `the recorded pull request is left alone` gives the reason, and nothing on
the git host changes:

| Reason | Meaning |
|---|---|
| `PullRequestOfAnotherCommit` | `status.pr.headSHA` is not the commit that the approval leads to |
| `PullRequestNotFound` | The registered repository shows no pull request with that number from the proposal's branch, for example because someone deleted it |
| `UnregisteredRepository` | No entry of `SREConfig` says where the pull request is |

Each reason counts once in `kaddie_git_adapter_push_failures_total` while it
lasts, and the pull request is looked at again every `recheckIntervalMinutes`.
Check who wrote the proposal's status (GD1). Delete the proposal if the pull
request is gone for good. Deleting a proposal whose pull request is open leaves
that pull request open, and kaddie no longer closes it.

If you remove a repository's entry while it has open pull requests,
kaddie-git-adapter still closes them on `Halted` or expiry, but only until it
restarts. After a restart it no longer knows where they are. Close them yourself
before you remove the entry.

When an open pull request can't be read or changed for another reason, such as
a git host that is down, the log line `the pull request is not up to date, will
try again` gives the reason, and the same metric counts each attempt.

### Limits

`gitAdapter.limits` bounds one render. `memory` is also the memory limit of the
`render-sandbox` container, which keeps 64 MiB of it for itself. A render over
a limit is cut off, and the proposal shows `SandboxLimit`.

### What a render can't show

A render is a prediction. It can differ from what your deploy tool applies, and
nothing tells you when it does. Give each deploy path the flags that your deploy
tool uses, in `extraArgs`. Update the deploy path when the tool's settings
change. These differences remain:

- kaddie-git-adapter uses the Helm and Kustomize versions built into it, which
  `status.render.rendererVersion` names. Your deploy tool may use others. Keep
  them close to these versions.
- A render has no network and no plugins. A chart dependency that isn't
  committed to the repository, a remote Kustomize base, `--enable-helm` and
  `--post-renderer` make the deploy path `Unrenderable`.
- `lookup` returns nothing, as with `helm template`.
- A chart that generates random values or uses the time renders differently
  each time.
- Flux post-build substitution and Argo CD config management plugins don't run.
  The render shows the text as it is in the repository.
- The render starts from the commit that the agent read. If the target branch
  has moved since then, the merge can have another result.
- An edit under a registered deploy path renders only the deploy paths it lies
  under. Another registered path that reads the same file isn't rendered, and
  the proposal doesn't name it. Don't register a Kustomize base next to its
  overlays.
- A Kustomize base or a values file can also feed a deployment that isn't
  registered here, such as the overlay of another cluster. The proposal shows
  only what changes in the registered deploy paths.
- Kaddie doesn't notice that a Helm chart reads an edited file through a symlink
  that leads out of the chart. If another deploy path shows the edit, the
  proposal doesn't name the chart.
- A proposal can render at most 50 deploy paths. An edit outside every deploy
  path needs a render of each Kustomize path and of each Helm path with
  `extraArgs`. Above 50, the proposal shows `TooLarge`.
- Rendered objects are never sent to the API server, not even as a dry run.
  Defaults, mutating webhooks, validation errors and admission refusals show up
  only at the sync.

### What a sync does to a field added by hand

Someone can add a field to a live Deployment that git deploys, for example with
`kubectl patch`. **A sync leaves most of these fields in place, and no
setting in this table removes them all:**

| Reconciler and setting | Extra env var, volume with its mount, pod template annotation, or `args` where git sets none | Extra entry in `args` that git sets |
|---|---|---|
| Argo CD, before a sync | Stays. The Deployment is `Synced`. | Stays. The Deployment is `OutOfSync`. |
| Argo CD, manual sync | Stays | Removed |
| Argo CD, automated sync, `selfHeal` off | Stays | Stays until git changes, then removed |
| Argo CD, automated sync, `selfHeal` on | Stays | Removed without a change in git |
| Flux HelmRelease, drift detection off (default) | Stays, also after an upgrade | Stays until the next upgrade, then removed |
| Flux HelmRelease, `driftDetection.mode: warn` | Stays, not reported | Reported in a `DriftDetected` event. Stays until the next upgrade, then removed. |
| Flux HelmRelease, `driftDetection.mode: enabled` | Stays, not reported | Reported and removed at the next reconcile |

Argo CD gave the same results with and without `ServerSideApply=true`. A value
that git sets and someone changed by hand behaved like the last column.

We observed this on Kubernetes 1.28.15 with Argo CD 3.6.7 and Flux 2.10.2
(helm-controller 1.7.3), with one chart from a Helm repository. We didn't test
a Flux Kustomization, which kustomize-controller applies.

When you review a Git proposal, kaddie-ui can note that the cluster has an entry
and git doesn't, and that the sync may remove it. The note covers lists that the
change sets and that Kubernetes doesn't merge by key, such as `args` and the
lists of a custom resource. It leaves out lists merged by key, such as
containers, env vars, volumes and ports, where a sync keeps an entry added by
hand. If an entry shouldn't be there, remove it from the live object yourself. If
the workload needs it, add it to git. No note doesn't mean that the live object
matches git.

## Network policies

The kaddie-agent and kaddie-ui NetworkPolicies limit ingress only. Neither has
an egress policy, so the network doesn't stop either pod from connecting out.
The agent is built to call only the LLM endpoint, kaddie-sessions and
kaddie-tools, but no policy enforces that. kaddie-tools has no egress policy
either (see [Risks you accept](tools.md#risks-you-accept)). Only
kaddie-sessions and kaddie-git-adapter have one (see
[Network access](#network-access)). To restrict the others, apply your own
egress NetworkPolicies outside the chart.

## Where to look for audit

Kaddie components write audit events as JSON log lines with `audit: true`. We recommend forwarding such
events to your SIEM as described in [Audit policy](audit-policy.md).
