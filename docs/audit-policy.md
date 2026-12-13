# Audit policy

Install `deploy/audit/policy.yaml` as your kube-apiserver audit policy. The
chart can't install it, because the kube-apiserver reads the policy at startup
from `--audit-policy-file`. Only whoever runs the control plane can set that
flag.

Kaddie keeps no audit trail of its own for cluster writes, so the Kubernetes
audit log is the record. It shows who changed what, and as which identity. For
a proposal execution, it also shows the proposal that caused the write.

## The policy

The kube-apiserver checks the rules in order, and the first match wins. It
doesn't record a request that matches no rule.

| Rule | Level | Records | Why |
| --- | --- | --- | --- |
| 1 | `RequestResponse` | `sreproposals`, `sreproposals/status`, `sreconfigs`, `sretriggers`, `sretriggers/status` (group `kaddie.org`), every verb | Proposal outcomes, kill-switch changes, settings changes and triggers, in full. [D1](#what-each-detection-needs), D11 and D12 read these. |
| 2 | `RequestResponse` | Writes to anything in `rbac.authorization.k8s.io` and `admissionregistration.k8s.io`, and to CustomResourceDefinitions | Changes to what governs the security model, including the agent's read role. D3 and D5 read these. UD5 reads a binding's subjects from the request body. |
| 3 | `Metadata` | Every request by the `kaddie-tools` and `kaddie-agent` ServiceAccounts | Reads kaddie-tools makes for the agent. A request as `kaddie-agent` should never appear, and D1 alerts on one. The identities assume the chart's default namespace, `kaddie-system`. |

Add these rules ahead of the rules you already have. Your own policy then
covers the rest, described below.

### Writes to workload resources

Record writes to workload resources in your own policy. We call this rule your
*baseline write rule*.

We recommend `Request` level or higher. Then you can join a proposal-driven
change to its proposal, by the acting user and the `User-Agent` suffix
`kaddie-proposal/<uid>`. D2, D4 and UD4 read these events, and need at least
`Metadata` level.

`test/infra/audit-policy-tail.yaml` is the simplest version. It records every
write at `Metadata`, then ends with `level: None`. The kind cluster the e2e
tests use runs the deploy policy followed by exactly that file.

### Token requests

UD5's second rule catches a token requested for kaddie-ui's ServiceAccount by
anything but a kubelet. It needs `create` on `serviceaccounts/token` recorded.
Your baseline write rule covers that.

### Access and token reviews

Your baseline write rule also records the `SubjectAccessReview` and
`TokenReview` creates that kaddie-sessions and kaddie-tools make, at
`Metadata`. Add your own rule if you want them at a higher level.

## What each detection needs

`deploy/detections/sigma` holds the rules that read the audit log.
`deploy/detections/prometheus` holds the rules that read metrics.

`go test ./test/detections/...` runs every Sigma rule against events captured
from kind under the deploy policy and the baseline. It checks which rules see
what.

| Detection | Reads | Needs |
| --- | --- | --- |
| D1 | `kaddie.org` events, any request as `kaddie-agent` | Rules 1 and 3 |
| D2 | Writes with the `kaddie-proposal/` suffix from a client other than kaddie-ui, or from a ServiceAccount | Baseline write rule |
| D3, D5 | RBAC, CRD events | Rule 2 |
| D4, UD4 | Writes with the `kaddie-proposal/` suffix or the `kaddie-ui/` User-Agent | Baseline write rule |
| D11, D12 | `sreconfigs` events; D11 reads `requestObject` | Rule 1 at `RequestResponse` |
| UD5 | Binding subjects in the request body; token requests | Rule 2 at `RequestResponse`; baseline write rule |
| HD1 | [kaddie-sessions' JSON audit log lines](#kaddie-sessions-logs) (`audit: true`) | Shipping the pod logs to your SIEM |

The full D2 check compares an executed proposal's requests with the writes under
its uid. That joins two events, which Sigma can't express. Run the join in your
SIEM, from the `sreproposals/status` event (rule 1) and the writes.

D6 has two halves. The retention half is the `KaddieProposalRetentionStale`
Prometheus rule. The proposal-quota half has no rule in this repository.

The quota is a ResourceQuota on `sreproposals` in `kaddie-system`. If you run
kube-state-metrics, alert on `kube_resourcequota`.

## Managed control planes

EKS, GKE and AKS don't take `--audit-policy-file`. Each records its own audit
log, at levels the provider chooses. Check each item below on your cluster
before you rely on a rule, with a real write to an `SREConfig` and a real
proposal outcome.

### EKS

- **Turn the log on:** Enable the `audit` control plane log type (cluster
  logging). Events go to the CloudWatch log group `/aws/eks/<cluster>/cluster`,
  in streams named `kube-apiserver-audit-*`.
- **Request bodies for rules 1 and 2:** Present at the level AWS sets for the
  resource. Check that a `sreconfigs` patch carries `requestObject.spec.mode`.
  D11 and D12 need it.
- **Rule 3's ServiceAccount requests:** Filter the log by `user.username`. You
  can't change the policy.
- **Where `userAgent` comes from:** `userAgent`.

### GKE

- **Turn the log on:** Admin Activity audit logs for the Kubernetes Engine API
  are always on. Enable Data Access audit logs (`DATA_READ`, `DATA_WRITE`) for
  `container.googleapis.com`. They record reads, and the writes Admin Activity
  leaves out.
- **Request bodies for rules 1 and 2:** GKE records the request in
  `protoPayload.request` for admin writes. Map `requestObject.*` to that field
  when you convert the Sigma rules.
- **Rule 3's ServiceAccount requests:** Use the Data Access logs. Filter by the
  Kubernetes identity in `protoPayload.authenticationInfo.principalEmail`.
- **Where `userAgent` comes from:**
  `protoPayload.requestMetadata.callerSuppliedUserAgent`.

### AKS

- **Turn the log on:** Add a diagnostic setting on the cluster for the
  `kube-audit` category (all verbs). `kube-audit-admin` leaves out `get` and
  `list`, so it hides rule 3's reads.
- **Request bodies for rules 1 and 2:** The `kube-audit` log holds the
  Kubernetes audit event as is, at the levels AKS sets.
- **Rule 3's ServiceAccount requests:** Use the `kube-audit` category. Filter
  by `user.username`.
- **Where `userAgent` comes from:** `userAgent`.

## Converting the Sigma rules

Convert the Sigma rules to your SIEM's query language with the SIEM's own
backend. For example, use `sigma-cli` with the Splunk, Elasticsearch, Loki or
Azure Sentinel pipelines.

In the pipeline that matches your log's field names, map these fields:

- `objectRef.*`
- `user.username`
- `verb`
- `userAgent`
- `requestURI`
- `requestObject.*`

GKE and EKS wrap the Kubernetes event in their own envelope. This field list is
the only thing you adapt.

## kaddie-sessions logs

kaddie-sessions writes its audit events as JSON log lines with `audit: true`.
The events are:

- `session.started`
- `session.message`
- `session.deleted`
- `run.claimed`
- `run.ended`
- `access.denied`
- `auth.rejected`
- `leader.acquired`
- `leader.lost`

They carry identifiers, usernames, reason codes and sizes, never content. Ship
them to the same SIEM as the cluster audit log.

The kube-apiserver audit log doesn't hold session actions, because
kaddie-sessions isn't the API server.
