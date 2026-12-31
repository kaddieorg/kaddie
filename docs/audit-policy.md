# Set Up the Audit Policy and Detections

For your benefit Kaddie ships a recommended audit policy and a set of detections for your SIEM. Together
they show who changed what, as which identity, and which proposal caused it.

This setup is optional. Kaddie enforces its own limits without it. The audit
trail shows you when someone, or the agent, tries to get around them.

**We recommend it for any cluster where Kaddie can execute proposals.**

The `deploy` folder holds everything you need:

- `deploy/audit/policy.yaml` - Audit policy rules for Kaddie's resources and identities
- `deploy/detections/sigma` - Sigma rules that read the audit log and Kaddie's own logs
- `deploy/detections/prometheus/kaddie-rules.yaml` - Prometheus alerting rules that read Kaddie's metrics

The chart doesn't install any of these.

## Prerequisites

1. Access to your cluster's audit policy, or to your provider's audit log settings
2. A SIEM that takes Kubernetes audit events and pod logs
3. Prometheus, for the metric rules

## Step 1. Add the Kaddie Rules to Your Policy

Copy the three rules in `deploy/audit/policy.yaml` to the top of your audit
policy. Put them first, so your own rules don't record these requests at a
lower level.

| Rule | Level             | Records                                                                             | What it gives you                                                                           |
| ---- | ----------------- | ----------------------------------------------------------------------------------- | ------------------------------------------------------------------------------------------- |
| 1    | `RequestResponse` | Every request to `sreproposals`, `sreconfigs` and `sretriggers`, and their `status` | The full history of proposals, kill-switch changes, settings changes and triggers           |
| 2    | `RequestResponse` | Writes to RBAC, `admissionregistration.k8s.io` and CustomResourceDefinitions        | Every change to what governs Kaddie's security model, including the agent's read role       |
| 3    | `Metadata`        | Every request by the `kaddie-tools` and `kaddie-agent` ServiceAccounts              | The reads kaddie-tools makes for the agent. A request as `kaddie-agent` should never appear |

Rule 3 names the ServiceAccounts in the chart's default namespace,
`kaddie-system`. If you install Kaddie elsewhere, change the namespace in both
usernames.

## Step 2. Record Writes to Your Workloads

Add a rule that records every other write. We call it your _baseline write
rule_. D2, D4, UD4 and UD5 read it.

Use `Metadata` level at least. We recommend `Request`, so you can see what each
proposal changed.

If you don't have a policy yet, end the file with these two rules:

```yaml
- level: Metadata
  verbs: [create, update, patch, delete, deletecollection]
- level: None
```

This is `test/infra/audit-policy-tail.yaml`. The e2e tests run the deploy policy
followed by exactly this file.

The baseline write rule also records:

- Token requests for kaddie-ui's ServiceAccount, which UD5 reads
- The `SubjectAccessReview` and `TokenReview` creates from kaddie-sessions and kaddie-tools
- Every write made for a proposal

Each write made for a proposal carries the `User-Agent` suffix
`kaddie-proposal/<uid>`. Search for the suffix and the acting user to see
everything one proposal changed.

## Step 3. Apply the Policy

On a cluster you run, pass the file to the kube-apiserver with
`--audit-policy-file`. See [Kubernetes auditing](https://kubernetes.io/docs/tasks/debug/debug-cluster/audit/)
for the flags.

EKS, GKE and AKS don't take a policy file. They record at levels the provider
chooses. Turn on the audit log for your provider below, then run the checks in
[Step 7](#step-7-check-it-works).

### EKS

- **Turn on the log:** Enable the `audit` control plane log type. Events go to
  the CloudWatch log group `/aws/eks/<cluster>/cluster`, in streams named
  `kube-apiserver-audit-*`.
- **Request bodies:** AWS sets the level per resource. Check that an
  `sreconfigs` patch carries `requestObject.spec.mode`. D11 and D12 need it.
- **ServiceAccount requests (rule 3):** Filter by `user.username`.
- **User-Agent field:** `userAgent`

### GKE

- **Turn on the log:** Admin Activity logs are always on. Also enable Data
  Access logs (`DATA_READ`, `DATA_WRITE`) for `container.googleapis.com`. They
  add the reads, and the writes Admin Activity leaves out.
- **Request bodies:** GKE puts the request in `protoPayload.request`. Map
  `requestObject.*` to it when you convert the Sigma rules.
- **ServiceAccount requests (rule 3):** Use the Data Access logs. Filter by
  `protoPayload.authenticationInfo.principalEmail`.
- **User-Agent field:** `protoPayload.requestMetadata.callerSuppliedUserAgent`

### AKS

- **Turn on the log:** Add a diagnostic setting for the `kube-audit` category.
  Don't use `kube-audit-admin`. It leaves out `get` and `list`, which hides
  rule 3's reads.
- **Request bodies:** `kube-audit` holds the Kubernetes audit event as is.
- **ServiceAccount requests (rule 3):** Filter by `user.username`.
- **User-Agent field:** `userAgent`

## Step 4. Ship Kaddie's Logs to Your SIEM

Ship the kaddie-sessions, kaddie-tools and kaddie-git-adapter pod logs to the
same SIEM as the cluster audit log. The audit events of kaddie-sessions and
kaddie-tools are JSON lines with `audit: true`.

Session actions appear only in these logs. HD1 reads them.

If you register git repositories, ship the audit log of your git host too. The
kaddie-git-adapter log says what kaddie did with its credential. The log of the
git host says what was done with it. GD3 to GD6 compare the two.

The events carry identifiers, usernames, reason codes and sizes, never content.
See [Log Events](#log-events) for the full list.

## Step 5. Convert the Sigma Rules

Convert `deploy/detections/sigma` to your SIEM's query language with
`sigma-cli`. Use your SIEM's backend, such as Splunk, Elasticsearch, Loki or
Microsoft Sentinel.

```sh
sigma convert -t <backend> -p <pipeline> deploy/detections/sigma
```

In your pipeline, map these fields to your log's field names:

- `objectRef.*`
- `user.username`
- `verb`
- `userAgent`
- `requestURI`
- `requestObject.*`

These are the only fields to adapt, including for the EKS and GKE log formats.

The full D2 check joins two events, which Sigma can't express. Run it in your
SIEM. Match each `sreproposals/status` event from rule 1 to the writes that
carry its `kaddie-proposal/<uid>`.

One part of GD1 compares two fields of one event, which Sigma can't express
either. Search the writes to `sreproposals/status` that set
`requestObject.status.approval`. Alert when `requestObject.status.approval.actedBy`
isn't the same as `user.username`. That event is an approval in another person's
name.

## Step 6. Load the Prometheus Rules

`deploy/detections/prometheus/kaddie-rules.yaml` is a standard Prometheus rule
file. Add it to `rule_files`. With the Prometheus Operator, put its `groups` in
the `spec` of a `PrometheusRule`.

The trigger and tool-source rules (HD3, HD4, HD7 and TD1 to TD5) need
kaddie-sessions and kaddie-tools to be scraped. The git rules (GD2, GD8, GD9
and GD10) need kaddie-ui and kaddie-git-adapter.

The "above baseline" rules fire when the last hour holds at least `floor`
events and more than three times the hourly average of the last 7 days. Hours
before the first event count as zero, so for about two days after an install a
rule fires as soon as an hour reaches its floor. Tune
the floor and the factor to your traffic.

D6 has two halves. `KaddieProposalRetentionStale` covers retention. The
proposal quota has no rule here. If you run kube-state-metrics, alert on
`kube_resourcequota` for the `sreproposals` quota in `kaddie-system`.

## Step 7. Check It Works

Make real events, then find each one in your SIEM:

1. Change a setting on your `SREConfig`, then change it back. D12 fires, and
   the event carries `requestObject`.
2. Approve and execute a proposal. The `sreproposals/status` event appears,
   with the writes that carry `kaddie-proposal/<uid>`.
3. Ask the agent about a workload. The reads by the `kaddie-tools`
   ServiceAccount appear at `Metadata`.

When all three pass, every detection has the events it needs.

## What Each Detection Needs

| Detection | Reads                                                                                                  | Needs                                   |
| --------- | ------------------------------------------------------------------------------------------------------ | --------------------------------------- |
| D1        | `kaddie.org` events, any request as `kaddie-agent`                                                     | Rules 1 and 3                           |
| D2        | Writes with the `kaddie-proposal/` suffix from a client other than kaddie-ui, or from a ServiceAccount | Baseline write rule                     |
| D3, D5    | RBAC and CRD events                                                                                    | Rule 2                                  |
| D4, UD4   | Writes with the `kaddie-proposal/` suffix or the `kaddie-ui/` User-Agent                               | Baseline write rule                     |
| D6        | Proposal retention and the proposal quota                                                              | Prometheus rules and kube-state-metrics |
| D11, D12  | `sreconfigs` events. D11 reads `requestObject`                                                         | Rule 1                                  |
| UD5       | Binding subjects in the request body, and token requests                                               | Rule 2 and the baseline write rule      |
| HD1       | [kaddie-sessions events](#kaddie-sessions)                                                             | Shipping the kaddie-sessions logs       |
| HD9       | `sretriggers` events, without kaddie-sessions' status writes                                           | Rule 1                                  |
| HD3       | `kaddie_tools_definition_changed_total`                                                                | Prometheus rules                        |
| HD4       | `kaddie_tools_rejected_total{reason="Destination"}`                                                    | Prometheus rules                        |
| HD7       | `kaddie_sessions_trigger_fired_total`, `kaddie_sessions_trigger_suppressed_total`                      | Prometheus rules                        |
| TD1       | `kaddie_tools_mcp_server_requests_refused_total`                                                       | Prometheus rules                        |
| TD2       | `kaddie_tools_rejected_total{reason="SourceAuthFailed"}`                                               | Prometheus rules                        |
| TD3       | `kaddie_tools_source_up`, `kaddie_tools_tool_available`                                                | Prometheus rules                        |
| TD4       | `kaddie_tools_results_truncated_total`                                                                 | Prometheus rules                        |
| TD5       | `kaddie_tools_config_reload_failed`                                                                    | Prometheus rules                        |
| GD1       | `sreproposals/status` events with a Git block. Reads `requestObject`                                   | Rule 1                                  |
| GD2       | `kaddie_ui_high_risk_total{type="Git"}`, `kaddie_git_adapter_renders_total`, `kaddie_git_adapter_push_failures_total` | Prometheus rules        |
| GD3 to GD6 | [The log of the git host](#detections-over-the-git-hosts-log)                                         | Shipping it, and the kaddie-git-adapter logs |
| GD8       | `sreproposals/status` events with a `ReadyForPR`, and `kaddie_ui_git_approvals_total{risk="high"}`     | Rule 1 and Prometheus rules             |
| GD9       | `kaddie_git_adapter_push_failures_total{reason="TreeMismatch"}`                                        | Prometheus rules                        |
| GD10      | `kaddie_git_adapter_sandbox_limit_total`                                                               | Prometheus rules                        |

To test a change to the Sigma rules, run `go test ./test/detections/...`. It
runs the D, UD and HD rules against events captured from kind under the deploy
policy and the baseline write rule, and the GD rules against events written by
hand.

## Trigger and Tool-Source Detections

| Detection | Fires when                                                       | Severity      | What to do                                                                                      |
| --------- | ---------------------------------------------------------------- | ------------- | ----------------------------------------------------------------------------------------------- |
| HD3       | An MCP server changed one of its tools                           | Info          | Review the diff in the `tool definition changed` log line                                        |
| HD4       | kaddie-tools refused a destination                               | High          | Read the `destination refused` log line. The alert stays until the pod restarts                  |
| HD7       | One trigger fires or is suppressed above its baseline            | Medium        | Find the namespaces in the trigger's instances. A tenant may be causing a storm                  |
| HD9       | Someone created, changed or deleted an `SRETrigger`              | Informational | Check that the change was intended, a switch to `Active` above all                               |
| TD1       | An MCP server tried to sample the model or ask a question        | Medium        | Check that you still trust the server                                                            |
| TD2       | A source refuses its credential above baseline                   | Low           | Check whether the credential expired or was revoked                                              |
| TD3       | A source or tool is unavailable for 15 minutes                   | Low           | Read the `source unavailable` or `tool unavailable` log line. A disabled source also fires this  |
| TD4       | A tool's results are cut above baseline                          | Low           | Narrow its queries, or raise `maxResultBytes`                                                    |
| TD5       | A rejected config edit leaves the previous config for 10 minutes | Low           | Fix the edit that the reload log line names                                                      |

## Trigger and Tool-Source Metrics

kaddie-sessions exports these for triggers:

| Metric                                      | Labels                       | What it counts or shows                                                             |
| ------------------------------------------- | ---------------------------- | ----------------------------------------------------------------------------------- |
| `kaddie_sessions_trigger_evaluations_total` | `trigger`, `outcome`         | Evaluations: `matched`, `not_matched` or `error`                                    |
| `kaddie_sessions_trigger_fired_total`       | `trigger`, `mode`            | Fires                                                                               |
| `kaddie_sessions_trigger_suppressed_total`  | `trigger`, `reason`          | Matches that started nothing                                                        |
| `kaddie_sessions_trigger_instances`         | `trigger`, `mode`, `firing`  | Stored instances                                                                    |
| `kaddie_sessions_trigger_invalid`           | `trigger`                    | `1` while the trigger is invalid                                                    |
| `kaddie_sessions_triggers_paused`           | None                         | `1` while `triggersPaused` is `true`                                                |
| `kaddie_sessions_webhook_requests_total`    | `path`, `outcome`            | Webhook requests. `path` is empty unless a valid trigger serves it                  |

kaddie-tools exports these for tool sources:

| Metric                                            | Labels                      |
| ------------------------------------------------- | --------------------------- |
| `kaddie_tools_calls_total`                        | `source`, `tool`, `outcome` |
| `kaddie_tools_rejected_total`                     | `source`, `reason`          |
| `kaddie_tools_call_duration_seconds`              | `source`                    |
| `kaddie_tools_results_truncated_total`            | `source`, `tool`            |
| `kaddie_tools_definition_changed_total`           | `source`, `tool`            |
| `kaddie_tools_mcp_server_requests_refused_total`  | `source`, `method`          |
| `kaddie_tools_token_refresh_total`                | `source`, `outcome`         |
| `kaddie_tools_source_up`                          | `source`                    |
| `kaddie_tools_tool_available`                     | `source`, `tool`            |
| `kaddie_tools_config_reloads_total`               | `outcome`                   |
| `kaddie_tools_config_reload_failed`               | None                        |

## Git Detections

GD1 to GD6 and GD8 to GD10 cover the changes that Kaddie makes through git.
There is no GD7.

| Detection | Fires when | Severity | What to do |
| --------- | ---------- | -------- | ---------- |
| GD1 | Someone other than kaddie-git-adapter wrote `status.render`, `status.pr` or `status.pushFailure`, or an approval didn't come from a person through kaddie-ui | High | Find the author in the event. An operator who approves with `kubectl` also fires this. If you don't know why, [halt Kaddie](runbook.md#l1-halt-kaddie) |
| GD2 | High-risk Git proposals or failed renders above baseline, or any `TreeMismatch` | Medium | Read the proposals' sessions. An injected instruction may be steering the agent |
| GD3 | kaddie's credential did something that kaddie-git-adapter doesn't do | High | [Revoke the credential](runbook.md#gl3-revoke-the-git-credential) |
| GD4 | Someone changed the rules that protect a target branch | High | Check that the change was intended |
| GD5 | A merged pull request isn't the change that was approved | Medium | Compare the merge with the proposal, and [revert it](runbook.md#gl6-revert-a-merged-commit) if needed |
| GD6 | A pull request was merged while its status was failing or pending | Medium | Require the status `kaddie/static-checks` on the target branch |
| GD8 | A `ReadyForPR` didn't come through kaddie-ui, or an operator approved a high-risk proposal | High | Review the pull request before anyone merges it |
| GD9 | The files of an approved proposal aren't the files that kaddie-git-adapter computed | High | Nothing was pushed, or the open pull request now fails its status: close that one. Find who wrote the proposal's status in the audit log |
| GD10 | Renders hit a limit of the sandbox above baseline | Medium | Read the proposals. A chart may be built to use up the sandbox |

A new or changed repository entry in `SREConfig` fires D12.

## Detections Over the Git Host's Log

Every git host has its own log format, so Kaddie ships no rules for GD3 to GD6.
Write a query for each one. Join the logs on the commit SHA.

### GD3 The credential did something that kaddie-git-adapter doesn't

Filter the log for kaddie's user. Alert on:

- A push to a branch outside `kaddie/`, or to a tag.
- A push to `kaddie/` that has no `branch pushed` line in the kaddie-git-adapter
  log. The line has the `branch` and the `headSHA`. If the push came before
  kaddie-git-adapter's own, the proposal closes with `ForeignBranch`.
- A merge or an approval of any pull request.

kaddie-tools reads with the same credential, so expect fetches.

### GD4 The rules of a target branch changed

For each registered repository, alert on a change to:

- The protection of the target branch.
- The required checks, `kaddie/static-checks` above all.
- The reviewer rules and the merge permissions.

Changes to a `CODEOWNERS` file are commits. The branch protection covers them.

### GD5 A merged pull request isn't what was approved

Start from each `pull request merged` line in the kaddie-git-adapter log. It has
the `headSHA` that kaddie pushed and the `mergeCommitSHA`. Alert when one of
these is true:

- The commit that carries the change has no `Kaddie-Proposal`, `Kaddie-Session`,
  `Kaddie-Base` and `Kaddie-Approved-By` trailers. With a merge commit, that is
  its second parent. With a squash or a rebase, it is the merged commit itself.
- The change isn't the one in `status.pr.headTreeSHA`. With a merge commit, the
  second parent must have that tree:

  ```sh
  git rev-parse '<mergeCommitSHA>^2^{tree}'
  ```

  With a squash or a rebase, compare the diff of the merged commit with the diff
  of the pull request.

The log line `merged with a commit that kaddie-git-adapter didn't push` reports
one case of this by itself. Someone pushed to the branch, and the pull request
was merged before kaddie-git-adapter could close it. The pull request then has a
comment that names both commits, and the commit that was merged has a failing
status. `status.pr` says `Merged` as for any merge.

### GD6 A pull request was merged without a passing status

For each merge of a pull request with the label `kaddie-generated`, look up the
last `kaddie/static-checks` status of its head commit before the merge. Alert
when it is failing, pending or missing. The kaddie-git-adapter log has a `commit
status set` line with the `sha` and the `state`.

## Git Metrics

| Component | Metric | Labels |
| --------- | ------ | ------ |
| kaddie-agent | `kaddie_agent_git_proposals_total` | `outcome` |
| kaddie-agent | `kaddie_agent_repo_reads_total` | `outcome` |
| kaddie-ui | `kaddie_ui_git_approvals_total` | `decision`, `risk`: `normal`, `high` or `unrenderable` |
| kaddie-git-adapter | `kaddie_git_adapter_renders_total` | `phase`, `reason` |
| kaddie-git-adapter | `kaddie_git_adapter_render_duration_seconds` | `tool` |
| kaddie-git-adapter | `kaddie_git_adapter_sandbox_limit_total` | `limit` |
| kaddie-git-adapter | `kaddie_git_adapter_requests_per_render` | None |
| kaddie-git-adapter | `kaddie_git_adapter_prs_total` | `action`: `opened`, `merged` or `closed` |
| kaddie-git-adapter | `kaddie_git_adapter_prs_open` | None |
| kaddie-git-adapter | `kaddie_git_adapter_push_failures_total` | `reason` |
| kaddie-git-adapter | `kaddie_git_adapter_risk_findings_total` | `check` |
| kaddie-git-adapter | `kaddie_git_adapter_check_duration_seconds` | None |

`deploy/dashboards/kaddie-git-adapter.json` shows the kaddie-git-adapter
metrics in Grafana.

## Log Events

### kaddie-sessions

- `session.started`
- `session.message`
- `session.deleted`
- `run.claimed`
- `run.ended`
- `access.denied`
- `auth.rejected`
- `leader.acquired`
- `leader.lost`

### kaddie-tools

- **`read.forbidden`:** The agent asked for a read outside its
  `kaddie-agent-read` role, or the API server refused it. The line names the
  `tool`, the `namespaces` or `clusterWide`, and the `sessionId` and `runId`.
- **`auth.rejected`:** kaddie-tools refused a caller's token or identity
  assertion. The line gives the `method` and a `reason` code, such as
  `assertion_invalid` or `token_review_failed`.

A tool call's arguments appear only as `argsLength` and `argsSha256`. Its result
never appears.

### kaddie-git-adapter

Each line names the proposal and its session. No line holds the edits, file
contents or rendered objects.

- `rendered` and `not rendered`, with the `reason`
- `branch pushed`, with the `branch` and the `headSHA`
- `not pushed`, with the `reason`
- `pull request opened`, `pull request merged` and `pull request closed`
- `merged with a commit that kaddie-git-adapter didn't push`
- `commit status set`, with the `sha` and the `state`

**Alert on repeated `read.forbidden` from one session.** The agent is reaching
for data its role excludes, from a confused prompt or an injected instruction.
`KaddieAgentReadsForbiddenAboveBaseline` covers the same signal from metrics.
