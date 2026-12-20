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
     (`hmacKey`, 32 random bytes from `openssl rand -base64 32`)
   - with kaddie-ui registered as a confidential OIDC client: the Secret named
     by `ui.oidc.clientSecretName` (default `kaddie-ui-oidc`), key
     `clientSecret`. A public client needs no Secret: set
     `ui.oidc.clientSecretName` to `""`.
   - with an OIDC issuer that has a private CA: the Secret named by
     `ui.oidc.caSecretName`, key `ca.crt`
   - the Secret named by `sessions.store.custom.secretName`, with a custom
     store driver - varies per driver, can store db or cloud storage credentials
   - with `tls.mode: existing` (no cert-manager): the TLS Secret of every server (`kaddie-sessions-tls`, `kaddie-tools-tls`, `kaddie-ui-tls`) and `kaddie-ca`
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

You can manage the settings declaratively, with server-side apply from git, Argo CD or Flux.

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
kaddie-sessions. Several replicas, with standby forwarding, are coming in a
later release.

### Sizing

The session API shares one process with trigger evaluation, once triggers
ship. Informer memory and CEL work grow with the size of the cluster.

The chart's defaults suit a small cluster. `sessions.resources` requests 100m
CPU and 128Mi of memory, with a 512Mi memory limit. This release runs no
trigger evaluator, so memory tracks the session API and the number of
concurrent follow streams (`sessions.api.follow` defaulted to 1000).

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
- kaddie-sessions applies `sessions.retentionDays` itself with the filesystem
  driver. A driver that declares `NativeRetention` leaves expiry to you, in the
  backend. The S3 and PostgreSQL drivers, which do this, are coming in a later
  release.

### Driver egress

You can optionally configure an egress policy for the store driver - which runs as a sidecar in the kaddie-sessions pod.
An egress rule you declare for the driver
with (`sessions.store.custom.egress`) applies to the primary kaddie-sessions container as well. The pod's
NetworkPolicy is the union of both.

Declare only what the driver needs.

## Where to look for audit

Kaddie components write audit events as JSON log lines with `audit: true`. We recommend forwarding such
events to your SIEM as described in [Audit policy](audit-policy.md).
