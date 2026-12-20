# Triggers

A trigger starts an agent session without a person asking for one. It
watches a Kubernetes kind, runs on a schedule, or listens for a webhook. When
its condition becomes true, kaddie-sessions starts a session with the
trigger's goal.

The chart installs one trigger. You apply the others yourself, from the ten
examples in [`docs/triggers`](triggers/).

For the break-glass steps that stop triggers, see the
[runbook](runbook.md#l5-pause-automatic-sessions).

## The trigger the chart installs

`proposal-outcome` is `Active`. When a proposal is executed, dismissed, fails
to render or push, or has its pull request merged or closed, it resumes the
session that made the proposal. The agent then checks whether the problem is
gone, and learns when a person declined its proposal.

Helm owns it. To leave it out, set
`sessions.triggers.proposalOutcome.enabled` to `false`:

```sh
helm upgrade kaddie oci://ghcr.io/kaddieorg/charts/kaddie --version X.Y.Z \
  --namespace default --reuse-values \
  --set sessions.triggers.proposalOutcome.enabled=false
```

## The ten examples

Each example is an `SRETrigger` in `mode: Shadow`. In `Shadow`, the trigger
records what it would have done and starts nothing. The `cooldown` is the
quiet time after an instance fires. Within it, a repeat match starts nothing.

| Example | Source | Starts a session when | `for` | `cooldown` | One instance per | Extra read access |
| --- | --- | --- | --- | --- | --- | --- |
| [`rollout-stuck`](triggers/rollout-stuck.yaml) | Deployments | A `Progressing` condition has reason `ProgressDeadlineExceeded` | 5m | 1h | Deployment | None |
| [`node-not-ready`](triggers/node-not-ready.yaml) | Nodes | `Ready` is `False` or `Unknown` | 5m | 1h | Node | None |
| [`crashloop`](triggers/crashloop.yaml) | Pods | A container is in `CrashLoopBackOff` with at least 5 restarts | None | 1h | Top owner of the pod, such as its Deployment | None |
| [`daily-digest`](triggers/daily-digest.yaml) | Schedule | 08:00 UTC, Monday to Friday | None | None | The trigger | None |
| [`alertmanager`](triggers/alertmanager.yaml) | Webhook | A group is `firing` with severity `critical` or `warning` | None | 30m | Alertmanager `groupKey` | None, but see [Alertmanager](#alertmanager) |
| [`failed-scheduling`](triggers/failed-scheduling.yaml) | Events | A `FailedScheduling` event on a pod has repeated for over 10 minutes and was seen in the last 10 | None | 1h | Top owner of the pod | None |
| [`job-failed`](triggers/job-failed.yaml) | Jobs | A `Failed` condition is `True` | None | 1h | Top owner of the Job, such as its CronJob | None |
| [`cert-manager`](triggers/cert-manager.yaml) | Certificates | `Ready` is not `True` | 10m | 6h | Certificate | `certificates` in `cert-manager.io` |
| [`argocd`](triggers/argocd.yaml) | Argo CD applications | Health is `Degraded` | 10m | 1h | Application | `applications` in `argoproj.io` |
| [`flux`](triggers/flux.yaml) | Flux Kustomizations | `Ready` is `False` | 10m | 1h | Kustomization | `kustomizations` in `kustomize.toolkit.fluxcd.io` |

Notes on the noise each one is tuned to avoid:

- `crashloop`, `failed-scheduling` and `job-failed` set `subject` to
  `owner(object)`. The function follows each controller owner to the top
  owner kaddie-sessions can read. Two hundred crashing pods of one Deployment
  are one instance and one session, and a CronJob that fails every run is one
  instance, not one per Job.
- `crashloop` has no `for`. A pod in backoff switches between waiting and
  running, which would keep resetting a `for`. The `cooldown` holds repeats
  back instead.
- `argocd` matches `Degraded` and not "anything but `Healthy`". `Progressing`
  is normal during every sync, and `Suspended` and `Missing` are often on
  purpose.
- `flux` matches `Ready: False`. `Unknown` is what Flux reports while it
  reconciles.
- `cert-manager` has a long `cooldown` because certificate problems rarely
  change within hours.
- `failed-scheduling` reads the event's `firstTimestamp` and `lastTimestamp`,
  so it ignores an event that stopped repeating.

## Apply an example

1. Create `SREConfig/default`. Without it the system is `Halted` and no
   trigger fires, whatever its mode. See [Deploy Kaddie](deployment.md).
2. If the example needs extra read access, add it first. See
   [Add read access](#add-read-access).
3. Apply the file:

   ```sh
   kubectl apply -f docs/triggers/crashloop.yaml
   ```

4. Check that the trigger is valid:

   ```sh
   kubectl get sretrigger crashloop
   ```

   The `Valid` column is `True` when kaddie-sessions can evaluate the trigger.
   When it is `False`, read the reason in
   `kubectl get sretrigger crashloop -o yaml`. `Unreadable` means the
   agent's read role lacks the kind, or the cluster doesn't serve it.

To change an example, edit your copy before you apply it. The `namespaceSelector`
field limits a `watch` to the namespaces you choose.

## Add read access

A `watch` trigger reads through the same role as the agent, `kaddie-agent-read`.
The shipped role covers every kind in the examples except three: Certificates,
Argo CD applications and Flux Kustomizations. Until you add the kind, its trigger
is `Valid: False` with reason `Unreadable`.

The chart renders the role on first install and then leaves it to you, so
upgrades keep your additions. To add a kind to an installed cluster:

```sh
kubectl patch clusterrole kaddie-agent-read --type json -p '[
  {"op": "add", "path": "/rules/-", "value": {
    "apiGroups": ["cert-manager.io"], "resources": ["certificates"],
    "verbs": ["get", "list", "watch"]}}]'
```

Use `argoproj.io` and `applications` for Argo CD, and `kustomize.toolkit.fluxcd.io`
and `kustomizations` for Flux. For a new install, set `agentRead.extraResources`
instead:

```yaml
agentRead:
  extraResources:
    - {group: cert-manager.io, resource: certificates}
```

The trigger becomes valid within a few minutes, with no restart. The agent can
read the same kinds, through kaddie-tools. Never add `secrets`.

## Alertmanager

The `alertmanager` example needs three things, in this order:

1. **Enable webhooks.** Set `sessions.webhooks.enabled` to `true`. While they
   are off, the trigger is `Valid: False` with reason `WebhooksDisabled`.
2. **Create the Secret.** The trigger names `kaddie-webhook-alertmanager` in
   `kaddie-system`. It holds the HMAC key under `hmacKey`. The chart mounts
   every Secret in `sessions.webhooks.secrets`, and this name is in the list by
   default. Without the Secret the trigger is `Valid: False` with reason
   `SecretNotMounted`.

   ```sh
   kubectl -n kaddie-system create secret generic kaddie-webhook-alertmanager \
     --from-literal=hmacKey="$(openssl rand -hex 32)"
   ```

3. **Add a route in Alertmanager.** Point a receiver at
   `/webhooks/alertmanager` on the webhook port of kaddie-sessions, and route
   the alerts you want to it. A `resolved` notification clears the instance.

HMAC means the sender signs the body with the key and sends the result in
`X-Kaddie-Signature`. Alertmanager can't sign a body. Put a small proxy that
signs between Alertmanager and kaddie-sessions, or change the trigger to
`auth.type: Bearer`. A bearer trigger reads the token from the key `token`,
and Alertmanager sends it with `http_config.authorization`.

## Promote from Shadow to Active

Leave a new trigger in `Shadow` until its instances look like the sessions you
want. Each instance shows its subject, how often it fired and when it last
fired, in the trigger workbench of kaddie-ui and in the trigger's `status`.
Tune `when`, `for`, `subject` and `cooldown` with `kubectl edit`.

When you are happy, promote it:

```sh
kubectl patch sretrigger crashloop --type merge -p '{"spec":{"mode":"Active"}}'
```

Promotion starts a session for every condition that is true at that moment,
within `sessions.budgets.global.triggered.maxRunsPerDay` and
`maxConcurrentRuns`. Check how many instances are firing first:

```sh
kubectl get sretrigger crashloop -o jsonpath='{.status.firingInstances}'
```

Shadow and Active instances are separate, so the Active trigger starts clean.
To go back, patch `mode` to `Shadow`, or set `triggersPaused` in
`SREConfig/default` to stop every trigger at once.
