# Stop Kaddie

Use these steps to stop all or part of Kaddie. Elsewhere in
the docs and tests they are called the _break-glass_ steps.

There are six levels, L1 to L6. Each level is one command and needs no deploy.
One command undoes it.

**These steps never limit what a person can do with their own permissions.**
They stop Kaddie's components, not people, and are not a security boundary.

## Choose a Level

The levels differ in what enforces them:

- **Soft (L1, L5):** A field on `SREConfig`. Works only if the Kaddie
  components behave correctly.
- **Hard (L2, L3, L4, L6):** The API server or scaling enforces it. Needs
  nothing from Kaddie.

The two `SREConfig` fields, `mode` and `triggersPaused`, are together called
the _kill switch_.

| Level                              | Stops                              | Needs               | Undo                          |
| ---------------------------------- | ---------------------------------- | ------------------- | ----------------------------- |
| [L1](#l1-halt-kaddie)              | All component actions              | Components behaving | Patch `mode: Enabled`         |
| [L2](#l2-stop-proposals)           | New proposals                      | Nothing in Kaddie   | `helm upgrade`                |
| [L3](#l3-stop-cluster-reads)       | The agent's cluster reads          | Nothing in Kaddie   | `helm upgrade`                |
| [L4](#l4-stop-the-agent)           | All agent activity and LLM traffic | Nothing             | Scale back up                 |
| [L5](#l5-pause-automatic-sessions) | Automatic sessions                 | kaddie-sessions     | Patch `triggersPaused: false` |
| [L6](#l6-stop-all-sessions)        | All sessions, and retention        | Nothing             | Scale back up                 |

## Before You Start

- Run each command as a person allowed to make that change.
- Use the namespace the chart is installed in. The commands below use
  `kaddie-system`.
- The `helm upgrade` undo assumes release `kaddie` in the `default` namespace,
  where the [install guide](deployment.md#install) puts it, chart
  `charts/kaddie` (or the published chart) and the values you installed with.
  `--reuse-values` keeps those values.

If a GitOps controller (Argo CD, Flux) manages the release, it restores what
you delete or scale, usually within minutes. Suspend its sync for the
`Application` or `HelmRelease` before L2, L3, L4 or L6. Resume it when you undo
the step.

L1 and L5 change `SREConfig`, which Helm doesn't own. A sync of the chart leaves
it alone. If a GitOps controller applies your `SREConfig` from git, its next
sync puts back every field the manifest sets. Suspend its sync of that object
before L1 or L5, and change the manifest before you resume it.

## L1: Halt Kaddie

Set `mode` to `Halted`:

```sh
kubectl patch sreconfig default --type merge \
  -p '{"spec":{"mode":"Halted","reason":"<why>","changedBy":"<you>"}}'
```

**Effect:** Every component reacts within 5 seconds:

- kaddie-sessions accepts no start, resume, message or claim. It aborts queued
  runs with reason `Halted`. History stays readable, and export still works.
- kaddie-tools refuses every tool call and creates no proposals.
- kaddie-agent aborts in-flight runs and makes no LLM calls.
- kaddie-ui shows the mode and refuses to execute proposals.

A missing `SREConfig/default` has the same effect as `Halted`.

**Depends on:** The components behaving as specified. If you can't rely on
them, use L2 and L3, which the API server enforces, or L4.

**Check:**

- `kubectl get sreconfig default -o jsonpath='{.spec.mode}'` prints `Halted`.
- `kaddie_control_mode{mode="Halted"}` is `1` in every component's metrics.
- [D11 and D12](audit-policy.md#what-each-detection-needs) record the change
  from the audit log.

**Undo:**

```sh
kubectl patch sreconfig default --type merge \
  -p '{"spec":{"mode":"Enabled","reason":"<why>","changedBy":"<you>"}}'
```

Setting `Enabled` doesn't resume anything. Aborted runs stay aborted, and
people start new sessions.

For a smaller step, set `mode: ExecutionPaused`. The agent still investigates
and proposes, but kaddie-ui refuses to execute proposals.

## L2: Stop Proposals

Delete the agent's propose binding:

```sh
kubectl -n kaddie-system delete rolebinding kaddie-agent-propose
```

**Effect:** kaddie-tools can no longer create `SREProposal` objects for the
agent. The API server enforces this through RBAC (role-based access control),
starting with the next request. A `propose` call returns a refusal.

Everything else keeps working. The agent investigates, kaddie-tools serves
reads, and people use kaddie-ui.

**Depends on:** Nothing in Kaddie.

**Check:**

- `kubectl auth can-i create sreproposals --as=system:serviceaccount:kaddie-system:kaddie-tools -n kaddie-system`
  prints `no`.
- [D5 and D3](audit-policy.md#what-each-detection-needs) report the delete.

**Undo:** Run `helm upgrade` to recreate the binding:

```sh
helm upgrade kaddie charts/kaddie --namespace default --reuse-values
```

Helm recreates any missing object in its release, so no other change is
needed. A GitOps sync does the same.

## L3: Stop Cluster Reads

Delete the agent's read binding:

```sh
kubectl delete clusterrolebinding kaddie-agent-read
```

**Effect:** kaddie-tools can't read the cluster for the agent. Every read
returns `Forbidden`, starting with the next request. Proposals still work,
since a proposal needs no read.

kaddie-sessions uses the same binding for its trigger evaluator, so watch
triggers can't read the cluster either.

**Depends on:** Nothing in Kaddie.

**Check:**

- `kubectl auth can-i list pods --as=system:serviceaccount:kaddie-system:kaddie-tools`
  prints `no`.
- `kaddie_agent_reads_forbidden_total` rises as the agent tries to read.

**Undo:** Run the same `helm upgrade` as for L2. The `kaddie-agent-read` role
is untouched. You deleted only its binding.

## L4: Stop the Agent

Scale kaddie-agent to zero:

```sh
kubectl -n kaddie-system scale deployment kaddie-agent --replicas=0
```

**Effect:** No kaddie-agent pod runs, so there is no agent activity and no LLM
traffic. Runs wait in the kaddie-sessions queue, since nothing claims them.

Existing proposals stay as they are. People can still review and execute them.

**Depends on:** Nothing.

**Check:**

- `kubectl -n kaddie-system get pods -l app.kubernetes.io/name=kaddie-agent`
  returns no pods.

**Undo:**

```sh
kubectl -n kaddie-system scale deployment kaddie-agent --replicas=2
```

Use your `agent.replicas` value (default `2`). When the agent returns, it
claims any run still queued, unless you set `Halted` in the meantime.

## L5: Pause Automatic Sessions

Set `triggersPaused` to `true`:

```sh
kubectl patch sreconfig default --type merge -p '{"spec":{"triggersPaused":true}}'
```

**Effect:** No trigger fires, in any mode: no session starts automatically, and
the evaluator writes no trigger instances. It keeps watching, and it still
updates each trigger's `status`. People can still start and use sessions.

**Depends on:** kaddie-sessions behaving correctly, since it runs the
evaluator. If it doesn't, use L6.

**Check:**

- `kubectl get sreconfig default -o jsonpath='{.spec.triggersPaused}'` prints
  `true`.
- `kaddie_sessions_triggers_paused` is `1` in the kaddie-sessions metrics. It
  doesn't change when `mode` is `Halted`, which also stops triggers.

Anyone who can change `mode` can change `triggersPaused`. If you keep
`SREConfig` in git, see [Enabling the system](deployment.md#enabling-the-system).

**Undo:**

```sh
kubectl patch sreconfig default --type merge -p '{"spec":{"triggersPaused":false}}'
```

Instances already firing stay firing. Conditions that became true while paused
fire at their next evaluation. Webhook deliveries and schedule times that fell
in the pause are dropped.

## L6: Stop All Sessions

Scale kaddie-sessions to zero:

```sh
kubectl -n kaddie-system scale deployment kaddie-sessions --replicas=0
```

**Effect:** No session starts, continues or is read, by a person or by a
trigger. The agent can't claim runs, and kaddie-ui shows no sessions.

Proposals and the kill switch still work. kaddie-tools still answers, and
people can still execute proposals from kaddie-ui's proposal pages.

Proposal retention pauses until kaddie-sessions returns. The proposal quota
limits how many proposals build up in the meantime.

**Depends on:** Nothing.

**Check:**

- `kubectl -n kaddie-system get pods -l app.kubernetes.io/name=kaddie-sessions`
  returns no pods.

**Undo:**

```sh
kubectl -n kaddie-system scale deployment kaddie-sessions --replicas=1
```

Use your `sessions.replicas` value (`1` with the filesystem driver). Wait for
the pod to be ready and elected leader. Until then, callers get `503`.

Stored sessions are unchanged. Runs that were in flight resume when their
attempt allows, or end with their reason.

## After an Incident

1. Find out what happened. kaddie-ui's session pages hold the transcript. The
   cluster audit log shows who changed what (see the
   [audit policy](audit-policy.md)).
2. Undo the steps in reverse order. L2 and L3 change objects the chart owns, so
   `helm upgrade` is the only step that reconciles them with your values.
3. Leave `reason` and `changedBy` on `SREConfig` describing the incident. They
   are the record.

## How This Is Tested

`test/e2e/breakglass_test.go` runs every level on a kind cluster, using the
commands above. Run it with `make e2e FOCUS=T31`.
