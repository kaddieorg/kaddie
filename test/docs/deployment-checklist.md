# Deployment docs checklist

This file maps every statement the specs require of the deployment docs, the
docs in general or the install notes to where it is covered. A tick means this
release covers it. Otherwise the row names the release and task that will.

`deployment_test.go` checks every row, path and link below.

## Later releases

Some statements concern features v1 doesn't ship. They are written when the
feature lands:

- Tool sources and their credentials (T9.1–T9.3, T11.9, T11.10)
- Triggers and webhooks (T8.x)
- Drivers with native retention (T11.2)
- Several kaddie-sessions replicas (T11.8)
- The GitOps components (T12.x)

## Checklist

| # | Spec | Statement | Status | Where |
| --- | --- | --- | --- | --- |
| 1 | base §4.3, architecture §4.2 | The install notes print the command that creates `SREConfig/default`; Helm does not own it | [x] | `charts/kaddie/templates/NOTES.txt`; [Enabling the system](../../docs/deployment.md#enabling-the-system) |
| 2 | base §4.3 | Declarative `SREConfig` manifests omit `mode`, `reason`, `changedBy`; the reconciler ignores them; the applier needs write on `sreconfigs` | [x] | [Enabling the system](../../docs/deployment.md#enabling-the-system) |
| 3 | base §5.4.2 | Which ownership mode an installation uses, and why mixing them loses edits | [x] cluster mode; git mode: later release T7.2 | [Which ownership mode](../../docs/deployment.md#which-ownership-mode-the-installation-uses) |
| 4 | base §13 | The install notes print `kubectl auth can-i --list` for every ServiceAccount | [x] | `charts/kaddie/templates/NOTES.txt`; [Install](../../docs/deployment.md#install) step 4 |
| 5 | base §8.2, architecture | The break-glass runbook is in the repository | [x] | [runbook.md](../../docs/runbook.md); T31 in `test/e2e/breakglass_test.go` |
| 6 | base §9.3 | On managed control planes, the rules are mapped onto the provider's audit-log configuration | [x] | [audit-policy.md](../../docs/audit-policy.md#managed-control-planes) |
| 7 | harness §2.4 | Query text reaches tool sources | [ ] later release, T9.1–T9.3 | [Session and agent risks](../../docs/deployment.md#session-and-agent-risks) states it; v1 ships no source |
| 8 | harness §2.4, session-store §15.7 | kaddie-sessions is a single logical writer; the chart sizes it and the docs say so | [x] | [One writer](../../docs/deployment.md#one-writer), [Sizing](../../docs/deployment.md#sizing) |
| 9 | harness §2.4 | kaddie-sessions holds two kinds of asset; leave webhook triggers disabled if unneeded | [x] first half; webhooks: later release T8.4 | [What the pod holds](../../docs/deployment.md#what-the-pod-holds) |
| 10 | harness §2.4 | The accepted residual risks (transcripts aggregate data; trigger denial of attention; trust in the UI for identity) | [x] | [Session and agent risks](../../docs/deployment.md#session-and-agent-risks) |
| 11 | harness §2.4, kaddie-tools §16 | The kaddie-tools accepted risks R1, R2, R4, R7 | [x] stated; R1, R4, R7 apply from T9.x | [kaddie-tools risks](../../docs/deployment.md#kaddie-tools-risks) |
| 12 | kaddie-tools §16 | Each of the risks R1–R8 stated | [x] | [kaddie-tools risks](../../docs/deployment.md#kaddie-tools-risks) |
| 13 | harness §6.5 | The sidecar shares the pod's network identity, so declared driver egress is reachable by kaddie-sessions | [x] | [Driver egress](../../docs/deployment.md#driver-egress) |
| 14 | harness §6.5, session-store C10 | A filesystem driver on a `ReadWriteOnce` volume ties kaddie-sessions to one node; network filesystems may not meet guarantee 2 | [x] | [Filesystem driver](../../docs/deployment.md#filesystem-driver); chart refuses `replicas != 1` |
| 15 | harness §6.7 | With `NativeRetention` the installer configures the backend | [ ] later release, T11.2 | [Filesystem driver](../../docs/deployment.md#filesystem-driver) says so |
| 16 | harness §8.7 | A declared `http` tool is only as read-only as the API: a `GET` with side effects is the deployer's responsibility | [ ] later release, T11.9 | none in v1 |
| 17 | harness §9.1 | Trust consequence: kaddie-sessions trusts the UI for human identity | [x] | [Session and agent risks](../../docs/deployment.md#session-and-agent-risks) |
| 18 | ui §3.3 | TLS terminated at the ingress means a plain HTTP hop from the controller to the pod | [x] | [kaddie-ui behind your ingress](../../docs/deployment.md#kaddie-ui-behind-your-ingress); `charts/kaddie/templates/NOTES.txt` |
| 19 | ui §10.3 | Where to look for audit | [x] | [Where to look for audit](../../docs/deployment.md#where-to-look-for-audit) |
| 20 | kaddie-tools D15, §10.3 | The effective rate limit is replicas × limit | [ ] later release, T9.1 | [kaddie-tools risks](../../docs/deployment.md#kaddie-tools-risks) R5 |
| 21 | kaddie-tools §5.2, §8 | Each source's credential is least-privilege (for Grafana, Viewer); its Secret, keys and creation command are in the install notes | [ ] later release, T9.1, T9.2 | the notes list the redaction key now |
| 22 | kaddie-tools §8.3 | Plain `http://` to an in-cluster host crosses the pod network unencrypted | [ ] later release, T9.2 | none in v1 |
| 23 | kaddie-tools §12.3 | Rotating the redaction HMAC key changes every tag from then on | [x] | [Install](../../docs/deployment.md#install) step 2 |
| 24 | kaddie-tools §6 | The installer's guide to adding a source goes into the docs | [ ] later release, T9.1 | none in v1 |
| 25 | plan decision 14 | The notes list the Secrets the Deployments mount, with creation commands | [x] | `charts/kaddie/templates/NOTES.txt`; `test/chart/notes_test.go`; [Install](../../docs/deployment.md#install) step 2 |
| 26 | owner decision 1 (2026-12-07) | No egress NetworkPolicy for kaddie-agent and kaddie-ui; destinations enforced in code; an accepted risk | [x] | [Network policy and egress](../../docs/deployment.md#network-policy-and-egress), [Session and agent risks](../../docs/deployment.md#session-and-agent-risks) |
