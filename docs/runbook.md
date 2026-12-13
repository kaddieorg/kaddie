# Break-glass runbook

Use this runbook to stop Kaddie in an incident. It has six levels, L1 to L6.
Each is a single command, takes effect without a deploy, and is undone with a
single command.

The levels differ in what enforces them:

- L1 and L5 are soft switches on `SREConfig`. They work only if the Kaddie
  components behave.
- The API server or scaling enforces L2, L3, L4 and L6. They need nothing from
  Kaddie.

**The kill switch never limits what a person can do with their own
permissions.** It is not a security boundary for people.

## Before you start

- Run every command as a person who is allowed to make that change.
- Use the namespace the chart is installed in. The commands below use
  `kaddie-system`.
- The `helm upgrade` undo assumes release `kaddie`, chart `charts/kaddie` (or
  the published chart) and the values you installed with. `--reuse-values`
  keeps those values.

If a GitOps controller (Argo CD, Flux) manages the release, it puts back what
you delete or scale, usually within minutes. Suspend its sync for the
Application or HelmRelease before L2, L3, L4 or L6. Resume it when you undo the
step.

L1 and L5 change an `SREConfig`, which Helm does not own, so controllers leave
them alone.

| Level | Stops | Needs | Undo |
| --- | --- | --- | --- |
| [L1](#l1-halt-the-system) | Everything that acts, softly | Components behaving | Patch `mode: Enabled` |
| [L2](#l2-stop-proposing) | New proposals | Nothing in Kaddie | `helm upgrade` |
| [L3](#l3-stop-reading-the-cluster) | The agent's reads of the cluster | Nothing in Kaddie | `helm upgrade` |
| [L4](#l4-stop-the-agent) | All agent activity and LLM traffic | Nothing | Scale back up |
| [L5](#l5-pause-automatic-sessions) | Automatic sessions | kaddie-sessions | Patch `triggersPaused: false` |
| [L6](#l6-stop-all-sessions) | All sessions, and retention | Nothing | Scale back up |

## L1: Halt the system

```sh
kubectl patch sreconfig default --type merge \
  -p '{"spec":{"mode":"Halted","reason":"<why>","changedBy":"<you>"}}'
```

**Effect.** Every component acts within 5 seconds:

- kaddie-sessions accepts no start, resume, message or claim, and aborts queued
  runs with reason `Halted`. History stays readable and export works.
- kaddie-tools refuses every tool call and creates no proposal.
- kaddie-agent aborts in-flight runs and makes no LLM calls.
- kaddie-ui shows the mode and refuses to execute proposals.

A missing `SREConfig/default` has the same effect as `Halted`.

**Depends on.** The components behaving as specified. If you cannot trust them,
use L2 and L3, which the API server enforces, or L4.

**Check.**

- `kubectl get sreconfig default -o jsonpath='{.spec.mode}'` prints `Halted`.
- `kaddie_control_mode{mode="Halted"}` is `1` in every component's metrics.
- [D11 and D12](audit-policy.md#what-each-detection-needs) record the change
  from the audit log.

**Undo.**

```sh
kubectl patch sreconfig default --type merge \
  -p '{"spec":{"mode":"Enabled","reason":"<why>","changedBy":"<you>"}}'
```

Returning to `Enabled` resumes nothing by itself. Aborted runs stay aborted, and
people start new sessions.

For a lighter step, set `mode: ExecutionPaused`. The agent still reasons and
proposes, but kaddie-ui refuses to execute.

## L2: Stop proposing

```sh
kubectl -n kaddie-system delete rolebinding kaddie-agent-propose
```

**Effect.** kaddie-tools can no longer create `SREProposal` objects for the
agent. The API server enforces this through RBAC, from the next request on. A
`propose` call comes back as a refusal.

The agent keeps investigating, kaddie-tools keeps serving reads, and people
keep using kaddie-ui.

**Depends on.** Nothing in Kaddie.

**Check.** `kubectl auth can-i create sreproposals --as=system:serviceaccount:kaddie-system:kaddie-tools -n kaddie-system` prints `no`. [D5 and D3](audit-policy.md#what-each-detection-needs) report the delete.

**Undo.** Run `helm upgrade` to render the binding again:

```sh
helm upgrade kaddie charts/kaddie --namespace <release namespace> --reuse-values
```

Helm recreates any missing object of its release, so you need no other change.
A GitOps sync does the same.

## L3: Stop reading the cluster

```sh
kubectl delete clusterrolebinding kaddie-agent-read
```

**Effect.** kaddie-tools cannot read the cluster for the agent. Every read comes
back as `Forbidden`, from the next request on. Proposing is unaffected, since a
proposal needs no read.

Triggers cannot watch the cluster either, because kaddie-sessions shares this
binding for its trigger evaluator. *Triggers arrive in a later release.*

**Depends on.** Nothing in Kaddie.

**Check.** `kubectl auth can-i list pods --as=system:serviceaccount:kaddie-system:kaddie-tools` prints `no`. `kaddie_tools_reads_forbidden_total` rises as the agent tries.

**Undo.** Run `helm upgrade` as for L2. The role `kaddie-agent-read` itself is
untouched. You deleted only its binding.

## L4: Stop the agent

```sh
kubectl -n kaddie-system scale deployment kaddie-agent --replicas=0
```

**Effect.** No kaddie-agent pod runs, so there is no agent activity and no LLM
traffic. Runs queue in kaddie-sessions and wait, because nothing claims them.
Existing proposals stay as they are, and people can still review and execute
them.

**Depends on.** Nothing.

**Check.** `kubectl -n kaddie-system get pods -l app.kubernetes.io/name=kaddie-agent` is empty.

**Undo.**

```sh
kubectl -n kaddie-system scale deployment kaddie-agent --replicas=2
```

Use your `agent.replicas` value (default 2). The agent claims a run that stayed
queued when it returns, unless you halted in the meantime.

## L5: Pause automatic sessions

*This release ships no triggers, so L5 has nothing to stop yet. Triggers
arrive in a later release.*

```sh
kubectl patch sreconfig default --type merge -p '{"spec":{"triggersPaused":true}}'
```

**Effect.** The trigger evaluator evaluates nothing, fires nothing and writes no
trigger instances, in any mode. People still start and use sessions.

**Depends on.** kaddie-sessions behaving correctly, since it runs the
evaluator. Use L6 if it does not.

**Check.** `kubectl get sreconfig default -o jsonpath='{.spec.triggersPaused}'`
prints `true`.

**Note.** `triggersPaused` is a kill-switch field. Anyone who may change `mode`
may change it. Declarative `SREConfig` manifests must omit it.

**Undo.**

```sh
kubectl patch sreconfig default --type merge -p '{"spec":{"triggersPaused":false}}'
```

Instances already firing stay firing. Conditions that turned true in the
meantime fire at their next evaluation.

## L6: Stop all sessions

```sh
kubectl -n kaddie-system scale deployment kaddie-sessions --replicas=0
```

**Effect.** No session is started, continued or read, by a person or
automatically. The agent cannot claim runs, and kaddie-ui shows no session.

Proposals and the kill switch are unaffected. kaddie-tools still answers, and
people still execute proposals in kaddie-ui's proposal pages.

Proposal retention pauses until kaddie-sessions returns. The proposal quota
bounds what accumulates in the meantime.

**Depends on.** Nothing.

**Check.** `kubectl -n kaddie-system get pods -l app.kubernetes.io/name=kaddie-sessions` is empty.

**Undo.**

```sh
kubectl -n kaddie-system scale deployment kaddie-sessions --replicas=1
```

Use your `sessions.replicas` value (1 with the filesystem driver). Wait for the
pod to be ready and elected leader. Callers get `503` until then.

Sessions kept by the store are unchanged. Runs that were in flight resume when
their attempt allows, or end with their reason.

## After a break-glass

1. Find what happened. kaddie-ui's session pages hold the transcript. The
   cluster audit log shows who changed what (see the
   [audit policy](audit-policy.md)).
2. Undo the steps in reverse order. L2 and L3 change objects the chart owns, so
   `helm upgrade` is the one place that reconciles them with your values.
3. Leave `reason` and `changedBy` on `SREConfig` describing the incident. They
   are the record.

## How this is tested

`test/e2e/breakglass_test.go` runs every level except L5 with the commands above
on a kind cluster (`make e2e FOCUS=T31`).
