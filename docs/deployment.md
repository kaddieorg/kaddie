# Deploy Kaddie

This guide is for the cluster administrator who installs Kaddie. It covers
what to create first, how to enable the system, what the chart doesn't do,
and the risks Kaddie accepts.

For the break-glass steps, see the [runbook](runbook.md). For the audit
policy and the detections, see the [audit policy](audit-policy.md).

## Prerequisites

1. Kubernetes 1.28 or later. The chart refuses to install on older versions.
2. [cert-manager](https://cert-manager.io/docs/installation/), installed
   before the chart, for the default `tls.mode: certManager`. In that mode the
   chart refuses to render on a cluster that doesn't serve
   `cert-manager.io/v1`.

   The e2e tests run cert-manager v1.19.6 on Kubernetes 1.28 and v1.21.3 on
   the latest Kubernetes release. Versions v1.20 and later of cert-manager
   don't install on Kubernetes 1.28 or 1.29, because their CRDs declare
   `selectableFields`.
3. A namespace other than `kaddie-system` for the Helm release record, such as
   `default`. The chart installs everything in `kaddie-system` itself,
   whatever `--namespace` says.

## Install

Install the chart, create the Secrets it names, then bind your operators.

1. **Install the chart.** Install a published release. Its chart pins every
   image by digest, and every image is signed:

   ```sh
   helm install kaddie oci://ghcr.io/kaddieorg/charts/kaddie --version 0.1.0 --namespace default
   ```

   To check the signatures first, see
   [Verifying a release](upgrading.md#verifying-a-release).

   The chart in a git checkout has all-zero placeholder digests. They render
   but pull nothing. To install from a checkout, set each component's
   `image.digest` by hand, and `image.repository` for your own builds.
2. **Create the Secrets.** The chart never creates a Secret that holds a
   credential. The install notes list exactly the Secrets the Deployments
   mount, each with the command that creates it:

   - `kaddie-agent-llm`, the LLM API key (`apiKey`)
   - `kaddie-redaction-key`, the key kaddie-tools tags redacted values with
     (`hmacKey`, 32 random bytes from `openssl rand -base64 32`)
   - `kaddie-ui-oidc`, when kaddie-ui is on
   - the Secret named by `ui.oidc.caSecretName`, when kaddie-ui is on and your
     OIDC issuer has a private CA
   - the Secret named by `sessions.store.custom.secretName`, with a custom
     store driver
   - with `tls.mode: existing`, the TLS Secret of every server and `kaddie-ca`

   Print the notes again with `helm get notes kaddie --namespace default`.
   With the default `tls.mode: certManager`, cert-manager issues the TLS
   Secrets, so the notes don't list them.

   A missing Secret never leaves a pod stuck. The component either exits at
   startup and names the Secret it expected, or stays unready and names it.

   Rotating the redaction key changes every redaction tag from then on.
   Restart kaddie-tools after you change the Secret, because it reads the key
   only at startup.
3. **Bind your operators.** Bind your humans to the `kaddie-operator`
   ClusterRole with `rbac.operators`, or with your own ClusterRoleBinding. The
   notes warn while the list is empty.
4. **Review RBAC.** The notes print `kubectl auth can-i --list` for each
   ServiceAccount. Run them to review what every component can do.

Kaddie is running when every pod in `kaddie-system` is `Ready`:

```sh
kubectl -n kaddie-system get pods
```

The system is still `Halted`. The next section shows how to enable it.

### Enabling the system

A fresh install is `Halted`. The chart never creates `SREConfig/default`, and
a missing `SREConfig` means `Halted` for every component. When you're ready,
create it with the command from the install notes:

```sh
kubectl apply -f - <<'YAML'
apiVersion: kaddie.org/v1alpha1
kind: SREConfig
metadata:
  name: default
spec:
  mode: Enabled
  reason: "Enabled after review"
YAML
```

Helm doesn't own the object. `helm upgrade`, `helm uninstall`, a reinstall
and any reconciler sync leave it, and the kill switch, untouched.

**Declarative `SREConfig` must omit the kill-switch fields.** You can manage
the settings declaratively, with server-side apply from git, Argo CD or Flux.
Those manifests must omit `mode`, `reason`, `changedBy` and `triggersPaused`.

Configure the reconciler to ignore the same four fields. Otherwise a sync can
flip `Halted` back to `Enabled`.

In Argo CD, add the four fields to `ignoreDifferences`. In Flux, use the field
manager's ownership so the sync doesn't apply them.

If such a manifest creates the object, `mode` defaults to `Halted`. Whoever
applies it needs write access to `sreconfigs`.

### Which ownership mode the installation uses

Kaddie supports one ownership mode for the `kaddie-agent-read` ClusterRole:
`agentRead.ownership: cluster`, the default. The chart renders the role on
first install only, annotated `helm.sh/resource-policy: keep`. Rules you add
later survive upgrades and uninstall.

Extend the role in any of these ways:

- Edit the role
- Set `agentRead.extraResources` at install time
- Execute a read proposal

When a later chart adds entries to its shipped allowlist, the upgrade notes
list the ones your role lacks. Add them by hand.

**Never render the role from a second source**, such as a GitOps copy of the
chart's role. A ClusterRole's rules list has no merge key, so the later render
replaces the whole list and discards the other source's edits.

A `git` mode, which renders the role from a file in a registered repository,
is coming in a later release.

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

Each server reloads its key pair when cert-manager renews the Secret, without
a restart. The CA keeps its key when it renews (`rotationPolicy: Never`). A
client that read `ca.crt` before the renewal still trusts every certificate
issued after it.

### kaddie-ui behind your ingress

Your ingress controller terminates the browser's TLS connection with your own
certificate. Set it with `ui.ingress.tlsSecretName`, or however your platform
issues public certificates. The chart doesn't support TLS passthrough.

**By default (`ui.tls.terminateAt: ingress`), the hop from the ingress
controller to the kaddie-ui pod is plain HTTP.** kaddie-ui serves HTTP on 8443,
the chart issues no `kaddie-ui-tls`, and the controller needs no backend TLS
settings. That hop carries each user's ID token, which is their Kubernetes
credential.

The pod accepts connections only from the ingress controller's namespace. A
NetworkPolicy doesn't encrypt anything, though. Whoever can read traffic on
your pod network can read every user's ID token and act as that user in the
cluster.

Keep the default only when something else encrypts the network between the
controller and the pod, such as a service mesh with mTLS. The install notes
repeat this warning.

**To encrypt the hop, set `ui.tls.terminateAt: pod`.** kaddie-ui then serves
only HTTPS, with `kaddie-ui-tls` from the chart's CA. The controller opens a
second TLS connection to the pod.

Configure the controller to speak HTTPS to the pod and to verify it against
the `ca.crt` of `kaddie-ca`. Without verification, the hop is encrypted but
not authenticated.

Don't point the controller at `kaddie-ca` itself. With `tls.mode: certManager`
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
kaddie-sessions. Several replicas, with standby forwarding, are coming in a
later release.

### Sizing

The session API shares one process with trigger evaluation, once triggers
ship. Informer memory and CEL work grow with the size of the cluster.

The chart's defaults suit a small cluster. `sessions.resources` requests 100m
CPU and 128Mi of memory, with a 512Mi memory limit. This release runs no
trigger evaluator, so memory tracks the session API and the number of
concurrent follow streams (`sessions.api.follow`).

Watch the container's memory against its limit. Raise
`sessions.resources.limits.memory` before it gets close, and before you enable
triggers once they ship.

### Filesystem driver

The default store is the first-party filesystem driver on a
PersistentVolumeClaim:

- A `ReadWriteOnce` volume attaches to one node, which ties kaddie-sessions to
  that node. The chart renders the Deployment with the `Recreate` strategy and
  one replica, because a second pod couldn't attach the volume. If the node is
  lost, the pod can't start elsewhere until the volume is released.
- Network filesystems (NFS, SMB and similar) don't always keep a returned
  write through a crash. Prefer block storage.
- kaddie-sessions applies `sessions.retentionDays` itself with the filesystem
  driver. A driver that declares `NativeRetention` leaves expiry to you, in the
  backend. The S3 and PostgreSQL drivers, which do this, are coming in a later
  release.

### Driver egress

The store driver runs as a sidecar in the kaddie-sessions pod, and a pod has
one network identity. An egress rule you declare for the driver
(`sessions.store.custom.egress`) is open to kaddie-sessions as well. The pod's
NetworkPolicy is the union of both.

Declare only what the driver needs. The filesystem driver needs none.

### What the pod holds

The transcript store and the agent's cluster-wide read role live in one pod. A
compromise there exposes transcripts and raw cluster reads together. It still
can't change the cluster or make a proposal actionable.

kaddie-sessions also trusts kaddie-ui for human identity. See
[Accepted risks](#accepted-risks).

## Network policy and egress

kaddie-agent, kaddie-ui and kaddie-tools get ingress-only NetworkPolicies.
Their own code enforces where they connect: kaddie-agent to its LLM endpoint,
kaddie-ui to the OIDC issuer. A compromised process can reach any host the pod
network allows.

For a network backstop, apply your own egress NetworkPolicy outside the chart.
It must allow:

- The API server
- DNS
- The Services of the other Kaddie components
- The LLM endpoint, for kaddie-agent
- The OIDC issuer, for kaddie-ui

kaddie-sessions keeps its own ingress and egress policy.

## Where to look for audit

Kaddie keeps no audit trail of its own. Look in the kube-apiserver audit log
and in the kaddie-sessions log.

The kube-apiserver audit log records every cluster write kaddie-ui makes as
the viewer. Each write carries `User-Agent: kaddie-ui/<version>`, and an
execution adds the suffix `kaddie-proposal/<uid>`. The log also records
changes to `sreproposals`, `sreconfigs` and RBAC.

Install the policy in `deploy/audit/policy.yaml`. On EKS, GKE and AKS, follow
the mapping in [Managed control planes](audit-policy.md#managed-control-planes).

kaddie-sessions writes session actions to its own log, as JSON lines with
`audit: true`. They aren't in the API server's log, so ship the pod's log to
your SIEM. [kaddie-sessions logs](audit-policy.md#kaddie-sessions-logs) lists
each event.

The detections that read both logs are in `deploy/detections`. The dashboards
are in `deploy/dashboards`. Correlate across them with `sessionId`, `runId` and
`proposalUID`.

## Accepted risks

The design accepts the residual risks below. Read them before you install, so
you accept them knowingly.

Several of them apply only once external tool sources ship, in a later
release. This release has none. Those risks say *with tool sources*.

### Session and agent risks

- *Transcripts aggregate data.* A session can combine logs and objects from
  many namespaces in one readable record. Only someone who may read the
  underlying objects can read it, but the record is as sensitive as all of
  them together.
- *Triggers can deny attention* (once triggers ship, in a later release). A
  tenant can make a trigger fire. Cooldowns and budgets bound the cost, but
  not one namespace's share of it.
- *Trust in the UI for human identity.* A compromised kaddie-ui can tell
  kaddie-sessions it is any user. So can anyone with a valid token for the
  `kaddie-ui` ServiceAccount.

  Either can read the sessions that user may read, and start sessions
  attributed to them. Neither can act on the cluster as anyone whose kube
  token it doesn't hold.

  Getting such a token takes `create` on `serviceaccounts/token` for
  `kaddie-ui`, or a pod running as it in `kaddie-system`. Only the installer
  has either, and detection [UD5](audit-policy.md#what-each-detection-needs) watches both.

  A projected token expires within an hour and stops working when its pod is
  deleted.
- *kaddie-sessions is a single writer and holds two kinds of asset.* See
  [One writer](#one-writer) and [What the pod holds](#what-the-pod-holds).
- *Query text reaches tool sources* (with tool sources). LLM-written queries
  and tool parameters leave the agent and reach the configured source, which
  can be a SaaS backend. A compromised agent could encode data in them.

  Only allowlisted destinations are reachable, and parameters are size-capped.
- *No egress NetworkPolicy for kaddie-agent, kaddie-ui or kaddie-tools.* A
  compromise of those processes can reach any host the pod network allows.
  Their code enforces the destinations. See
  [Network policy and egress](#network-policy-and-egress).

### kaddie-tools risks

None of these lets anything change the cluster.

| Risk | Meaning | Applies |
| --- | --- | --- |
| R1 no definition pinning | An MCP server can rewrite a tool's description into an instruction the model trusts, or widen its schema. | With tool sources |
| R2 no egress policy | A bug in the egress checks, or a compromised dependency, can reach any host. At stake: every tool credential, raw reads within `kaddie-agent-read`, and the redaction key. The checks are enforced in code and tested. For a backstop, apply your own egress NetworkPolicy that allows the API server, DNS and each source. | This release |
| R3 truncated results can mislead | A cut-off list can look complete. kaddie-tools marks and flags truncated results. | This release |
| R4 free text to sources | A string with no `maxLength` carries up to 16 KiB of model-chosen text to a source in one call. Set `maxLength` or a pattern in the overlay. | With tool sources |
| R5 per-replica limits | Rate limits apply per replica, so a source sees replicas × `callsPerMinute`. | With tool sources |
| R6 revocation lag | A revoked credential stays in use for up to about 2 minutes. Revoke it on the source's side. | With tool sources |
| R7 config changes without a rollout | An edit to the kaddie-tools ConfigMap changes which tools reach the model within about a minute. Only the installer writes to `kaddie-system`, and the audit log records the write. | With tool sources |
| R8 no pre-deploy check | You find out kaddie-tools refuses a source only after the change is live. | With tool sources |
