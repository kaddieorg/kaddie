# Triggers

A trigger starts an agent session without a person asking for one. It
watches a Kubernetes kind, runs on a schedule, or listens for a webhook. When
its condition becomes true, kaddie-sessions starts a session with the
trigger's goal.

kaddie-sessions installs one trigger. You apply the others yourself, from the
ten examples in [`docs/triggers`](triggers/).

For the break-glass steps that stop triggers, see the
[runbook](runbook.md#l5-pause-automatic-sessions).

## The trigger kaddie-sessions installs

`proposal-outcome` is `Active`. When a proposal is executed, dismissed, fails
to render or push, or has its pull request merged or closed, it resumes the
session that made the proposal. The agent then checks whether the problem is
gone, and learns when a person declined its proposal.

A merged change can take minutes to roll out. The agent then ends its run with
the `wait` tool, and kaddie-sessions wakes it in the same session when the time
has passed. It repeats this until it knows whether the change worked, or until
it reaches the limit. By default that is 12 waits in a row, of 5 minutes unless
the agent picks another length, and never more than 30. The Helm values are
`agent.budgets.maxWaits` and `agent.budgets.maxWait`. `maxWaits: 0` turns
waiting off. A new message or signal in the session ends the wait. Each wake
counts toward `sessions.budgets.global.triggered.maxRunsPerDay`. Once that is
spent, the wake is held until the next day (UTC).

kaddie-sessions creates it, not the chart. Each time a kaddie-sessions pod
becomes leader, it creates the `SRETrigger` if it doesn't exist, labelled
`app.kubernetes.io/managed-by: kaddie-sessions`. It never updates one that
exists, so your edits to it stay. The chart renders no `SRETrigger`, which lets
a fresh `helm install` finish before the CRDs exist.

To remove it for good, set `sessions.triggers.proposalOutcome.enabled` to
`false`. The leader then deletes it, but only when it carries that label:

```sh
helm upgrade kaddie oci://ghcr.io/kaddieorg/charts/kaddie --version X.Y.Z \
  --namespace default --reuse-values \
  --set sessions.triggers.proposalOutcome.enabled=false
```

If you delete it by hand while the value is `true`, it comes back the next time
a kaddie-sessions pod becomes leader (a restart or a failover). If creating or
deleting it fails, kaddie-sessions logs the error and retries in the
background. Serving doesn't wait for it.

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
| [`failed-scheduling`](triggers/failed-scheduling.yaml) | Pods | `PodScheduled` is `False` with reason `Unschedulable` | 10m | 1h | Top owner of the pod | None |
| [`job-failed`](triggers/job-failed.yaml) | Jobs | A `Failed` condition is `True` | None | 1h | Top owner of the Job, such as its CronJob | None |
| [`cert-manager`](triggers/cert-manager.yaml) | Certificates | `Ready` is not `True` | 10m | 6h | Certificate | `certificates` in `cert-manager.io` |
| [`argocd`](triggers/argocd.yaml) | Argo CD applications | Health is `Degraded` | 10m | 1h | Application | `applications` in `argoproj.io` |
| [`flux`](triggers/flux.yaml) | Flux Kustomizations | `Ready` is not `True` | 10m | 1h | Kustomization | `kustomizations` in `kustomize.toolkit.fluxcd.io` |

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
- `flux` matches anything but `Ready: True`. Flux sets `Ready` to `Unknown` at
  the start of every retry, so a condition on `False` would restart the `for`
  each time. If a healthy Kustomization can take more than 10 minutes to
  reconcile, raise the `for`.
- `cert-manager` has a long `cooldown` because certificate problems rarely
  change within hours.
- `failed-scheduling` watches pods, not `FailedScheduling` events. The
  scheduler leaves the events' `firstTimestamp` and `lastTimestamp` empty (it
  sets only `eventTime`), so a condition on them never matches. The pod's
  `PodScheduled` condition is reliable, and the `for` of 10m holds back pods
  that only wait a moment for a node.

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

If Argo CD or Flux applies the chart, add the kind to `agentRead.extraResources`
in git (see [Who owns the agent's read role](deployment.md#who-owns-the-agents-read-role)).

If you installed the chart by hand, it renders the role on first install and
then leaves it to you, so upgrades keep your additions. To add a kind to an
installed cluster:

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

To remove a kind from a role you own, delete its rule:

```sh
kubectl edit clusterrole kaddie-agent-read
```

A trigger that watches the kind becomes `Valid: False` with reason `Unreadable`.

## Alertmanager

The `alertmanager` example needs three things, in this order:

1. **Enable webhooks.** Set `sessions.webhooks.enabled` to `true`. While they
   are off, the trigger is `Valid: False` with reason `WebhooksDisabled`.
2. **Create the Secret.** The trigger names `kaddie-webhook-alertmanager` in
   `kaddie-system`. It holds the bearer token under `token`. The chart mounts
   every Secret in `sessions.webhooks.secrets`, and this name is in the list by
   default. Without the Secret the trigger is `Valid: False` with reason
   `SecretNotMounted`.

   ```sh
   kubectl -n kaddie-system create secret generic kaddie-webhook-alertmanager \
     --from-literal=token="$(openssl rand -base64 32)"
   ```

3. **Add a receiver in Alertmanager.** Alertmanager sends the token in an
   `Authorization: Bearer` header, which the trigger checks. Point the receiver
   at `/webhooks/alertmanager` on the webhook port of kaddie-sessions, which
   your ingress exposes (see
   [Exposing the webhook port](deployment.md#exposing-the-webhook-port)), and
   route the alerts you want to it:

   ```yaml
   receivers:
     - name: kaddie
       webhook_configs:
         - url: https://<ingress>/webhooks/alertmanager
           send_resolved: true
           http_config:
             authorization:
               type: Bearer
               credentials_file: /etc/alertmanager/secrets/kaddie-webhook-token
   ```

   Use `credentials` with the token inline if you can't mount a file. Set
   `send_resolved: true`: a `resolved` notification clears the instance.

Triggers can instead use `auth.type: HMAC` for senders that can sign the body.
The sender puts the signature in `X-Kaddie-Signature`, and the Secret holds the
key under `hmacKey`. Alertmanager can't sign, so the example uses Bearer.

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
