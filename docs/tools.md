# Tool sources

A tool source gives the agent read-only tools from outside the cluster. You
declare each source in the chart's values under `tools.sources`. kaddie-tools
calls the source for the agent, with the credential you give it and the
limits you set.

There are two source types:

- `mcp`: an MCP server that speaks Streamable HTTP. Every tool the server
  offers is available. The agent finds them with its `search_tools` tool and
  loads the ones it needs.
- `http`: a JSON or text API that answers `GET` requests. You declare each
  tool, its inputs and the request it sends. The agent sees these tools from
  the start of every run.

A third type, `git`, is built in. It reads the git repositories registered
in SREConfig. See [Git repositories](#git-repositories).

Only a person can add a source, with a change to the chart's values. No field
of `SREConfig` and no custom resource adds a source or a tool. The agent can
draft the change when you ask it to, and nothing happens until a person applies
or merges it. The agent can't create the source's Secret. A repository
registered in `SREConfig` can be read only when you have added a credential for
its host.

When you reconcile the chart from git, a source change is a reviewed commit to
your values. If the repository with those values is registered, the agent can
propose that commit. kaddie-ui flags it as high risk, because it changes
objects in `kaddie-system`.

Adding a source takes a Secret, a values entry and one `helm upgrade`. You
then confirm the result from kaddie-tools' log lines and metrics. There is no
check command to run before you deploy.

## Answer three questions first

Answer these before you write any YAML. If the answer to any of them is no, do
not add the source.

1. **Can the source only read?** For `http`, list only `GET` endpoints that
   change nothing. kaddie-tools can't tell whether a `GET` has side effects, so
   that is your responsibility. For `mcp`, the agent can reach every tool the server
   offers, and kaddie-tools never trusts a server's `readOnlyHint`. The
   credential must be one that can only read, such as a Grafana service
   account with the Viewer role. A server whose credential can write fails
   this test.
2. **Can a response never contain a credential?** External results reach the
   LLM and the session store without redaction. A secrets manager, a CI system
   that echoes environment variables, or a log store that holds unscrubbed
   auth headers fails this test.
3. **Can LLM-written query text reach this system?** Queries and parameters
   leave the cluster as the model wrote them. A compromised agent could hide
   data in them. This matters most for a SaaS source.

## Add a source

1. **Pick a name.** Use lowercase letters, digits and `-`, up to 24
   characters, starting with a letter and not ending in `-`, unique across
   sources. The name prefixes every tool name the
   LLM sees, such as `grafana__query_loki_logs`, so keep it short.
2. **Create the credential Secret** in `kaddie-system`. Give it every key that
   `auth.keys` and `headers` name (see [Credentials](#credentials)). Skip this
   step for an in-cluster source that needs no credential.
3. **Add the entry** to `tools.sources`. For `http`, list each tool under
   `tools`. A tool you don't list doesn't exist. For `mcp`, every tool the
   server offers is available, and `tools` holds only overrides.
4. **Upgrade the chart.** A new source with a Secret rolls the kaddie-tools
   pods. A change to an existing source reloads in place within about a
   minute (see [What a change does](#what-a-change-does)).
5. **Read the result** in the log lines and metrics (see
   [Read the result](#read-the-result)).
   `kaddie_tools_source_up{source="<name>"}` must be 1, and so must each
   `kaddie_tools_tool_available` for the source. For an `mcp` source this
   means the server answered. For an `http` source it means only that the
   configuration and the credential are good: kaddie-tools doesn't contact
   the backend until a call. With `oauth2`, it also means that the token
   endpoint issued a token.
6. **Try it.** Start a session and ask the agent to use one of the new tools.
   The call is counted in
   `kaddie_tools_calls_total{source="<name>",outcome="Ok"}`. A call that
   fails is counted with `outcome="Error"`, its reason is in
   `kaddie_tools_rejected_total{source="<name>"}`, and the `source request
   failed` log line gives the cause.

The install notes list each source's Secret, the keys it must hold and the
command that creates it. Print them again with
`helm get notes kaddie --namespace default`.

## Add a source from kaddie-ui

**Settings**, then **Tools**, lists the sources and says why one isn't served.
**Add a source** writes the values entry from a form. The page holds no
credential and changes nothing itself.

1. Fill in the name, the kind of source, the address and how Kaddie signs in.
   The form covers a bearer token, a user name and password, or no credential.
   For headers, `oauth2`, a private CA or limits, write the entry by hand.
2. For an HTTP API, fill in each tool: its name, its path and what it returns.
   Put an input in braces in the path, as in `/services/{service}`. Those
   inputs are required. List the query inputs, separated by commas. Those are
   optional.
3. Describe each input. The agent sees the name of an input and this
   description, and nothing else about it.
4. If an input takes only a few values, list them. They become the `enum` of
   the input, and kaddie-tools refuses every other value. An input without a
   list takes any text up to 253 characters.
5. Create the Secret with the command that the page shows.
6. Select **Ask Kaddie**, and send the message. Kaddie looks at how it is
   installed and drafts the change, or tells you what to add by hand.
7. Review the change, and apply it or merge its pull request. Then
   [read the result](#read-the-result).

**Edit source**, **Fix source** and **Remove source** ask Kaddie in the same
way. They are off while Kaddie is halted.

## Example: a Grafana MCP server

The Grafana MCP server runs in the `monitoring` namespace. It authenticates
with a token from a Grafana service account that has the Viewer role. The
values also tighten two inputs of `query_loki_logs`.

Create the Secret:

```sh
kubectl -n kaddie-system create secret generic tools-grafana \
  --from-literal=token="$GRAFANA_SA_TOKEN"
```

Add the source:

```yaml
tools:
  sources:
    - name: grafana
      type: mcp
      url: http://grafana-mcp.monitoring.svc:8000/mcp
      secret: tools-grafana
      auth: { type: bearer, keys: { token: token } }
      tools:                         # optional overrides of named tools
        - name: query_loki_logs
          inputs:
            logql: { maxLength: 2000 }      # the server declares no limit
            limit: { maximum: 500 }
        - name: search_dashboards
          description: Search Grafana dashboards by title. Returns titles and UIDs only.
```

After the upgrade, kaddie-tools logs lines like these (shortened):

```json
{"msg":"source ready","source":"grafana","type":"mcp","protocol":"2025-06-18","offered":41,"indexed":41,"overrides":2}
{"msg":"tool overridden","tool":"grafana.query_loki_logs","wire":"grafana__query_loki_logs","params":"logql string<=2000 (overlay), namespace string, limit integer 1..500 (overlay)","definitionHash":"sha256:9c1f…"}
{"msg":"tool overridden","tool":"grafana.search_dashboards","wire":"grafana__search_dashboards","params":"query string","definitionHash":"sha256:4e7a…"}
```

All 41 tools are reachable through `search_tools`. Some of them write, such
as `create_alert_rule` and `update_dashboard`. The Viewer-role token is what
keeps this source read-only.

## Example: an internal service catalog over http

The catalog answers `GET /api/services/{name}?view=owners` with JSON. It
takes an API key in the `X-API-Key` header and uses a certificate from a
private CA.

Create the Secret and the CA ConfigMap:

```sh
kubectl -n kaddie-system create secret generic tools-catalog --from-literal=apiKey="$CATALOG_API_KEY"
kubectl -n kaddie-system create configmap internal-ca --from-file=ca.crt=internal-ca.pem
```

Add the source:

```yaml
tools:
  sources:
    - name: catalog
      type: http
      url: https://catalog.internal/api
      secret: tools-catalog
      auth: { type: none }
      headers:
        X-API-Key: { secretKey: apiKey }    # key apiKey in tools-catalog
        X-Client: { value: kaddie }
      tls:
        caConfigMap: internal-ca
      limits:
        timeout: 15s
      tools:
        - name: get_service_owner
          description: Find the owning team, on-call rotation and runbook URL for a service.
          inputs:
            service: { type: string, maxLength: 63, pattern: "^[a-z0-9-]+$", description: Service name }
            env: { type: string, enum: [prod, staging], default: prod }
          required: [service]
          request:
            path: /services/{service}
            pathParams:
              service: { input: service }
            queryParams:
              view: { value: owners }
              env: { input: env }
```

The agent sends `GET https://catalog.internal/api/services/<service>?view=owners&env=<env>`.

You write the description the LLM sees, because an http API has none of its
own. The description goes into the prompt as a trusted tool description. Say
what the tool returns and nothing else.

## Example: Prometheus over http

kaddie-tools has no Prometheus source type. Add a Prometheus-compatible
server, such as Prometheus, Thanos, Mimir, VictoriaMetrics or Cortex, as an
`http` source. This one gives the agent instant queries, range queries and
label values:

```yaml
tools:
  sources:
    - name: prometheus
      type: http
      url: https://prometheus.monitoring.svc:9090
      secret: tools-prometheus
      auth: { type: bearer, keys: { token: token } }
      headers:
        X-Scope-OrgID: { value: platform }   # Mimir or Cortex tenant; leave out for plain Prometheus
      tools:
        - name: query_metrics
          description: Evaluate a PromQL expression at one instant. Returns at most 500 series as JSON.
          inputs:
            promqlExpr: { type: string, maxLength: 4096, description: PromQL expression }
            time: { type: string, maxLength: 40, description: "RFC 3339 timestamp; leave out for now" }
          required: [promqlExpr]
          request:
            path: /api/v1/query
            queryParams:
              query: { input: promqlExpr }  # the URL parameter is query; the input is promqlExpr
              time: { input: time }         # not sent when the model leaves time out
              limit: { value: "500" }
              timeout: { value: "10s" }
        - name: query_metrics_range
          description: Evaluate a PromQL expression over a time range. Returns at most 500 series as JSON.
          inputs:
            promqlExpr: { type: string, maxLength: 4096, description: PromQL expression }
            start: { type: string, maxLength: 40, description: RFC 3339 timestamp }
            end: { type: string, maxLength: 40, description: RFC 3339 timestamp }
            step: { type: string, maxLength: 10, pattern: "^[0-9]+[smh]$", description: "Resolution, such as 60s" }
          required: [promqlExpr, start, end, step]
          request:
            path: /api/v1/query_range
            queryParams:
              query: { input: promqlExpr }
              start: { input: start }
              end: { input: end }
              step: { input: step }
              limit: { value: "500" }
              timeout: { value: "10s" }
        - name: list_label_values
          description: List the values of one label, such as __name__ for metric names. Returns at most 1000 values.
          inputs:
            label: { type: string, maxLength: 128, pattern: "^[a-zA-Z_][a-zA-Z0-9_]*$" }
            match: { type: string, maxLength: 1024, description: Optional series selector }
          required: [label]
          request:
            path: /api/v1/label/{label}/values
            pathParams:
              label: { input: label }
            queryParams:
              "match[]": { input: match }   # the wire name differs from the input's
              limit: { value: "1000" }
```

What this example relies on, and what it doesn't cover:

- **The server sets the limits.** `limit` caps the series returned, and
  `timeout` caps the query. The request fixes both as constant values, so the
  model can't raise them. Prometheus also refuses a range query over 11,000
  points per series, and `--query.max-samples` caps samples. The whole
  response body comes back, so the agent also sees Prometheus's warnings,
  such as a result that `limit` cut short.
- **Plain Prometheus has no time-range cap.** A 30-day query runs, bounded
  only by samples and the timeout. Thanos and Mimir can cap query length on
  the server.
- **Times are timestamps.** The API takes RFC 3339 or Unix times. The model
  writes them from the current time in its prompt.
- **Visibility.** Like every external tool, these calls add nothing to
  session visibility (see [Risks you accept](#risks-you-accept)).

The same pattern fits any read-only JSON API. The example is for the docs. It
is not a supported integration.

## Example: a SaaS API with OAuth 2

The API at `api.example-saas.com` issues access tokens for the OAuth 2 client
credentials grant. Register a client with the provider and give it read-only
scopes.

Create the Secret with the client id and the client secret:

```sh
kubectl -n kaddie-system create secret generic tools-saas-metrics \
  --from-literal=clientId="$CLIENT_ID" --from-literal=clientSecret="$CLIENT_SECRET"
```

Add the source:

```yaml
tools:
  sources:
    - name: saas-metrics
      type: http
      url: https://api.example-saas.com
      secret: tools-saas-metrics
      auth:
        type: oauth2
        keys: { clientId: clientId, clientSecret: clientSecret }
        oauth2:
          tokenUrl: https://api.example-saas.com/oauth2/token
          scopes: [metrics_read, logs_read]
      tools:
        - name: list_monitors
          description: List the monitors and their current state as JSON.
          request:
            path: /v1/monitors
```

An `mcp` source takes the same `auth` block.
[OAuth 2 client credentials](#oauth-2-client-credentials) describes each field
and what happens when the token endpoint fails.

## Git repositories

The `git` source is built in. It lets the agent read the repositories
registered in `SREConfig`, at the tip of each one's target branch. It needs no
entry in `tools.sources`.

The agent can read a repository when all of these are true:

1. **The repository is registered** in `spec.repositories` of
   `SREConfig/default`. An operator adds the entry, or the agent proposes it
   with `propose` and an operator executes the proposal. See
   [Register a git repository](gitops/repositories.md).
2. **The repository's host has a credential** in the Secret named by
   `gitCredentialsSecretName` (default `kaddie-git-credentials`).
3. **kaddie-tools has a network route to the git host.** The chart's
   NetworkPolicy doesn't limit egress. If you apply your own, allow each git
   host.

### Create the credentials Secret

The Secret has one key per git host. The key is the host name in lower case,
without a port. The value is a token for that host, or
[the credential of a GitHub App](#use-a-github-app):

```sh
kubectl -n kaddie-system create secret generic kaddie-git-credentials \
  --from-literal=git.example.com="$GIT_TOKEN"
```

The Secret is optional. Without it kaddie-tools starts and runs, and
`list_repositories` reports `NoGitCredential` for each repository. You can
add, change or remove a key at any time. The change counts within about 2
minutes, with no restart.

Limit each token on the git host to the repositories you register.
kaddie-tools only fetches, so a token that can only read is enough. It sends
the token over HTTP basic authentication, as the password of the user
`x-access-token`.

kaddie-git-adapter uses the same Secret, and it needs write access. Read
[Create the credential](deployment.md#create-the-credential) before you make a
token for both.

### Use a GitHub App

On GitHub, the value of a host's key can be the credential of a GitHub App
instead of a token. kaddie-tools and kaddie-git-adapter trade it for a token of
the app's installation, which lasts an hour. They get a new one before it
expires.

1. Create the app with the permissions in
   [Create the credential](deployment.md#create-the-credential). Install it on
   the repositories you register.
2. Generate a private key for the app, and note the app's ID.
3. Write the credential as a JSON document, and put it in the Secret:

   ```sh
   jq -n --arg id "$APP_ID" --rawfile key app.private-key.pem \
     '{appID: $id, privateKey: $key}' > github-app.json
   kubectl -n kaddie-system create secret generic kaddie-git-credentials \
     --from-file=github.com=github-app.json
   ```

4. Delete `github-app.json`.

The private key stays in kaddie-tools and kaddie-git-adapter. GitHub gets a
short-lived proof that is signed with it, and then the token.

`appID` is the app's ID or its client ID, as a string or a number.

*Only a host of the kind `github` takes this credential.* On any other host,
kaddie-git-adapter reports `GitCredentialRefused`.

kaddie-tools asks GitHub's API for the token. If you apply your own egress
NetworkPolicy, allow `api.github.com` as well as `github.com`.

### What the tools return

| Tool | Returns |
| --- | --- |
| `list_repositories` | Each registered repository, whether its host has a credential and whether the tip can be read |
| `get_resource` | For `SREConfig/default`: each repository's deploy paths, with secret-like values in `extraArgs` redacted |
| `git__list_repo_files` | The files at and below a path, up to 1000, and the commit they were read from |
| `git__read_repo_file` | The text of one file, up to 64 KiB |
| `propose` | For a patch of `spec.repositories`: a proposal that registers a repository or replaces its deploy paths |
| `propose_git` | A proposal of file edits to a registered repository, checked against the tip of its target branch |

The tools read only the tip of the target branch. They can't read another
branch or an older commit. kaddie-tools asks for the tip at most every 30
seconds, so a new commit can take that long to show.

File contents reach the LLM and the session store without redaction. Don't
register a repository that holds credentials in plain text.

kaddie-tools refuses to return:

- **Encrypted files.** These are files with a SOPS `sops` key and files that
  git-crypt encrypted. The agent sees that they exist.
- **Binary files.** These hold a NUL byte or aren't UTF-8.
- **Files over `maxFileBytes`.**

Symlinks and submodules are listed and never followed.

### Objects that a reconciler deploys

Argo CD and Flux undo a direct change to an object that they deploy from git.
kaddie-tools finds such an object by the marks they leave:

- **Argo CD.** The annotation `argocd.argoproj.io/tracking-id`, when it names
  the object itself. Argo CD must use annotation tracking.
- **Flux.** Both labels of `kustomize.toolkit.fluxcd.io/` or
  `helm.toolkit.fluxcd.io/`: `name` and `namespace`.

It checks the object and then its controller owners, so a pod counts as
deployed when its Deployment is. The label `app.kubernetes.io/instance` is not
a mark. An object that a pipeline applies has no mark either, so kaddie-tools
treats it as one that nothing deploys.

- `list_resources` and `get_resource` add `managedBy` to each object they
  return, with the `reconciler` and the `application`.
- `propose` refuses to patch or delete such an object, with the reason
  `ReconcilerManaged`. The agent then uses `propose_git`. A request for read
  access is refused in the same way when a reconciler deploys the ClusterRole
  `kaddie-agent-read`.
- kaddie-ui flags a proposal for such an object as high risk in its preview.
  An operator can still execute it.

An object or owner that kaddie-tools can't read isn't checked. The chart lets
it read the ClusterRole `kaddie-agent-read` for this check.

### Limits on a repository

- **Size.** kaddie-tools fetches all the files of one commit at once. One
  fetch can take up to 256 MiB, compressed, and 60 seconds.
- **Large files.** One file over 64 MiB makes the whole repository unreadable.
- **URLs.** The URL must be `https://`. `http://` is allowed only for a host in
  the cluster, as for every source. SSH URLs can't be read.
- **Private CAs.** A git host with a certificate from a private CA can't be
  read yet.
- **Shared host names.** Two git servers on one host name with different ports
  use the same credential.

Each replica keeps fetched files on a volume of `tools.gitCache.sizeLimit`,
1 GiB by default. When the volume fills up, kaddie-tools deletes the
repositories it used least recently. One fetch can take at most 40% of the
volume, so a limit under 640 MiB also lowers the 256 MiB.

### Change the git source

Add an entry only to change a default. This one lowers three limits and lets
the agent read only files under `deploy/`:

```yaml
tools:
  sources:
    - name: git
      type: git
      limits: { callsPerMinute: 30 }
      options:
        maxFileBytes: 32768          # default 65536
        maxEntries: 500              # default 1000
      tools:                         # optional overrides, as for mcp
        - name: read_repo_file
          inputs:
            path: { pattern: "^deploy/" }
```

- The name and the type are both `git`. No other source can use either.
- `options` is only for this source. `maxFileBytes` can't be over the source's
  `maxResultBytes`.
- `url`, `secret`, `auth`, `headers` and `tls` are not allowed.
- `tools` takes the [mcp overrides](#mcp-overrides), for `list_repo_files` and
  `read_repo_file`. A tool you leave out stays as it is.
- `enabled: false` turns off both of these tools.

## Source fields

Every field means the same thing in both source types. The entry of the
built-in `git` source is described in
[Change the git source](#change-the-git-source). kaddie-tools checks
each source, not Helm: a field a type doesn't take makes that source
`ConfigInvalid`, and the log line names its path. See
[A misconfigured source](#a-misconfigured-source).

| Field | Meaning |
| --- | --- |
| `name` | `^[a-z]([a-z0-9-]{0,22}[a-z0-9])?$`, unique. The prefix of every tool name. |
| `type` | `mcp` or `http`. |
| `enabled` | Default `true`. `false` keeps the entry and serves no tools. |
| `url` | An origin plus an optional base path. No user, query or fragment. `http://` only for an in-cluster host. |
| `secret` | The source's one Secret in `kaddie-system`. Leave it out for no credential. |
| `auth` | `none` (the default), `bearer`, `basic` or `oauth2`. See [Credentials](#credentials). |
| `headers` | Extra headers. Each is `{ value: <text> }` or `{ secretKey: <key in secret> }`. |
| `tls` | `caConfigMap` or `caSecret` for a private CA, and `clientCertSecret` for mTLS. |
| `limits` | Overrides `tools.defaults.limits` for this source. See [Limits](#limits). |
| `tools` | For `http`, the tools that exist. For `mcp`, optional overrides. |

The two types differ only in `tools`:

| Tool field | `mcp` | `http` |
| --- | --- | --- |
| `tools` left out | All the server's tools, found through `search_tools` | No tools |
| `name` | The server's tool name | The tool's name |
| `description` | Optional. Replaces the server's text. | Required, at least 20 characters |
| `inputs` | May only tighten the server's schema | Defines the inputs |
| `required`, `request` | Not allowed | `request` is required |

### mcp overrides

An override can tighten a tool. It can never loosen one. A tool whose
override would loosen its schema becomes unavailable with `OverlayLoosens`.
An override key the table doesn't list, an empty `description`, or a bad
value such as a negative `maxLength` or a `pattern` that isn't a regular
expression takes the whole source offline with `ConfigInvalid`.

| Override | Effect | Allowed when |
| --- | --- | --- |
| `description` | Replaces the server's description | Always. Recommended for a server you don't run. |
| `inputs.<p>.maxLength`, `minimum`, `maximum`, `maxItems` | Narrows the bound | At or inside the server's own bound |
| `inputs.<p>.pattern` | Adds a pattern | Always. kaddie-tools checks it as well as the server's pattern. |
| `inputs.<p>.enum` | Restricts the values | A subset of the server's enum, if it has one |
| `inputs.<p>.value` | Fixes the parameter. The LLM never sees it, and kaddie-tools always sends this value. | The value passes the server's schema |

An override that names a tool the server doesn't offer becomes unavailable
with `ToolNotOffered`.

### http tools

Each tool sends one `GET` to the source's `url` plus the tool's
`request.path`.

- Each `{name}` in `path` needs a `pathParams` entry, and each `pathParams`
  entry needs a `{name}` in `path`. An input used in the path must be in
  `required`. kaddie-tools percent-encodes the value, `/` included, so the
  value can't add a path segment. It refuses `.` and `..`.
- `queryParams` maps each URL query parameter, by its name in the URL, to a
  value. kaddie-tools doesn't send a parameter whose input the model left out
  and that has no `default`. An array input repeats the parameter.
- Each value in `pathParams` and `queryParams` is `{ input: <name> }` or
  `{ value: "<constant>" }`. The model never sees a constant. Every input
  must be used at least once.
- An input is a `string`, `integer`, `number` or `boolean`, or an `array` of
  `string` or `integer` with `maxItems` of 20 or less. Each input can have a
  `default`. An input may use only `type`, `description`, `enum`, `default`,
  `minLength`, `maxLength`, `pattern`, `format`, `minimum`, `maximum`,
  `exclusiveMinimum`, `exclusiveMaximum`, `multipleOf`, `items`, `minItems`
  and `maxItems`; a misspelled keyword or a bad value takes the source
  offline with `ConfigInvalid`.
- kaddie-tools returns a JSON response as compact JSON and a `text/*` response
  as text. Any other content type fails with `UnsupportedContentType`. A
  status other than 2xx fails with `HttpStatus`, the code and the first 1 KiB
  of the body. A 401 or 403 fails with `SourceAuthFailed` and no body.

The LLM sees each tool by its wire name, `<source>__<tool>`, with every
character outside `[A-Za-z0-9_-]` changed to `-`. A wire name can be at most
64 characters, and two http tools can't share one.

kaddie-tools checks every rule on this page at startup and on every reload,
for example a bad source name, two equal wire names, a wire name over 64
characters, an `http://` URL to a host outside the cluster, or a path
placeholder without a `pathParams` entry. Helm doesn't check sources, so
`helm template` and `helm upgrade` succeed with a bad one.

### A misconfigured source

A mistake anywhere in a source, even in one of its tools, takes that whole
source offline, and every other source keeps serving. kaddie-tools doesn't
stop and doesn't restart. You see:

- the log line `source unavailable` with `"reason": "ConfigInvalid"` and an
  `error` that names the key, such as
  `config key sources[1].tools[0].description: an http tool needs a description of at least 20 characters`;
- the source in the catalog's `unavailable[]` with the reason
  `ConfigInvalid`, and in each run's instructions;
- `kaddie_tools_source_up` at 0 for the source.

The LLM can't call any of its tools. The source stays offline until you fix
its values and the fixed config reloads. A reload that makes a serving
source invalid takes it offline: kaddie-tools doesn't keep the source's
previous config.

Two sources with the same name are both offline, and so are two sources
whose files would mount in the same directory, such as a source `foo` with a
CA and a source `foo-ca` with a Secret. Rename one of them.

## Credentials

Each source has at most one credential, in the one Secret that `secret`
names. Only kaddie-tools mounts it, at
`/var/run/secrets/kaddie/sources/<name>/`. The agent's pod never holds it.
The `git` source is different: it has
[one credential per git host](#create-the-credentials-secret).

The credential's scope on the far side is the real limit on what the agent
can read through a source. Give each source the least access its tools need,
such as a Grafana service account with the Viewer role.

| `auth.type` | `auth.keys` | What kaddie-tools sends |
| --- | --- | --- |
| `none`, or no `auth` | None | Nothing |
| `bearer` | `token` | `Authorization: Bearer <token>` |
| `basic` | `username`, `password` | `Authorization: Basic …` |
| `oauth2` | `clientId`, `clientSecret` | `Authorization: Bearer <access token>`, with a token that kaddie-tools requests from `auth.oauth2.tokenUrl` |

`auth.keys` maps each credential field to a key in the Secret. Write it out
even when the names match: `keys: { token: token }`.

- Put any other credential header under `headers` with `secretKey`, such as
  `DD-API-KEY: { secretKey: apiKey }`. kaddie-tools reads it from the same
  Secret.
- `headers` can't set `Authorization`, `Host`, `Content-Length`,
  `Transfer-Encoding`, `Connection` or any `Mcp-*` header.
- For mTLS, set `tls.clientCertSecret` to a `kubernetes.io/tls` Secret with
  `tls.crt` and `tls.key`. It works with any `auth.type`.
- For a private CA, set `tls.caConfigMap` or `tls.caSecret`. kaddie-tools
  reads the PEM bundle at key `ca.crt` and trusts it on top of the system
  roots. TLS 1.2 is the minimum, and certificate checks can't be turned off.
- `http://` is allowed only for a host that ends in `.svc` or
  `.svc.<clusterDomain>`. On such a host the traffic and its credential cross
  the pod network unencrypted. `tools.clusterDomain` defaults to
  `cluster.local`.

kaddie-tools never logs a credential and never puts one in a metric, a tool
result or an error. It sends a credential only to its source's origin. With
`oauth2`, the client id and secret go only to the origin of `tokenUrl`, and
the access token goes only to the source's origin.

If a Secret, or a key that `auth.keys` or `secretKey` names, is missing,
kaddie-tools still starts. That one source is unavailable, with
`SecretNotMounted` or `SecretKeyMissing`, and every other source keeps
working. The source comes back by itself once the Secret and its keys exist.

`SecretNotMounted` also covers a Secret that exists but mounts no key: an
empty Secret, or a `tls.clientCertSecret` that has neither `tls.crt` nor
`tls.key`, because only those two keys are mounted from it. The kubelet's
mount of such a Secret looks the same as the mount of a missing Secret. Any
other missing key gives `SecretKeyMissing`.

### OAuth 2 client credentials

With `auth.type: oauth2`, kaddie-tools requests an access token with the
client credentials grant (RFC 6749 section 4.4). No person logs in.
kaddie-tools doesn't support the authorization code or device code flows, or
dynamic client registration. Set the `auth.oauth2` block, which no other
`auth.type` takes:

| Field | Meaning |
| --- | --- |
| `tokenUrl` | Required. The token endpoint. It must be `https://`, also for an in-cluster host, and can't hold a user or a fragment. |
| `scopes` | Optional list. kaddie-tools sends them space-separated as `scope`. |
| `audience` | Optional. Sent as `audience` when set, for a provider that asks for it. |
| `clientAuth` | `basic` (the default) sends the client id and secret in the `Authorization` header. `post` sends them in the request body. |

The connection to `tokenUrl` follows the same rules as the connection to the
source. It refuses the same addresses, follows redirects only to the same
origin and ignores `HTTP_PROXY`. The source's `tls` settings apply to it too,
both the private CA and the mTLS client certificate, even when `tokenUrl` is
on another host. The source's `headers` go only to the source.

The token endpoint must answer 200 with a JSON body that holds an
`access_token` and a `token_type` of `Bearer`.

kaddie-tools handles the token as follows:

- Each replica requests its first token at startup and caches it until 60
  seconds before it expires. A token whose answer has no `expires_in` counts
  as valid for 5 minutes. Calls that need a new token at the same time share
  one request, which has the source's `timeout`. A token that lives 60 seconds
  or less is never cached, so every request to the source asks for a new one:
  configure a longer lifetime at the provider.
- When the source answers 401, kaddie-tools requests a new token and sends the
  request once more. A second 401, or any 403, fails the call with
  `SourceAuthFailed`.
- A rotated client id or secret drops the cached token, and the next call uses
  the new credential.

#### When the token endpoint fails

What the agent sees depends on whether this replica has had a token for the
source:

| State | Tool list | Calls |
| --- | --- | --- |
| No token yet | The source's tools are left out, and the source is listed `TokenRequestFailed`. Each run's instructions name it. | None |
| Had a token before | The tools stay in the list | Fail with `SourceUnavailable` and the detail `TokenRequestFailed` |

In the second case the agent gets this message, which it can report to the
user:

```text
kaddie-tools could not get an access token for source saas-metrics from its token endpoint, so its tools don't work until that recovers
```

In both cases `kaddie_tools_source_up` is 0. kaddie-tools retries the token
endpoint with a backoff from 5 seconds to 5 minutes, and calls fail at once
without a request to it. The source recovers by itself, with no restart.

A change to the source's values or to its CA bundle rebuilds the source, which
then has no token. If the token endpoint is down at that moment, the source's
tools leave the list until it answers.

Each failed request logs `token request failed` with an `outcome`, the HTTP
status, the `error` code if the endpoint sent a standard one, and a `cause`
for a request with no answer. The log never holds the response body. The
metric `kaddie_tools_token_refresh_total{source,outcome}` counts every request:

| `outcome` | Meaning |
| --- | --- |
| `success` | The endpoint issued a token. |
| `http_status` | The endpoint answered other than 200. An `errorCode` of `invalid_client` means a wrong client id or secret. |
| `invalid_response` | A 200 with no usable Bearer token. |
| `refused` | The address or a redirect broke the destination rules. A refused address also counts in `kaddie_tools_rejected_total{reason="Destination"}`. |
| `request_failed` | No answer: a DNS, connection, TLS or timeout error. |

### Rotate a credential

Update the Secret in place. The kubelet refreshes the mounted files, and
kaddie-tools re-reads them every 30 seconds and when they change. The new
value is in use within about 2 minutes, with no restart. To revoke a
credential at once, revoke it on the source's side.

## What a change does

kaddie-tools reloads its ConfigMap in place. The chart puts no config
checksum on the pod, so a change to `tools.sources` or `tools.defaults` alone
doesn't roll the pods.

| Change | What you do | When it takes effect |
| --- | --- | --- |
| Add, remove or change a tool. Change a source's URL, limits or overrides. | Edit values and run `helm upgrade` | Within about a minute, with no restart. Runs already going keep the tools they started with. |
| Add a source that has a credential | Create the Secret, add the entry and upgrade | The new Secret volume changes the pod spec, so the pods roll |
| Rotate a credential | Update the Secret in place | Within about 2 minutes, with no restart |
| Add, change or remove a git host's credential | Update the git credentials Secret (`gitCredentialsSecretName`) | Within about 2 minutes, with no restart |
| Create a Secret that was missing at startup | Create it | Within about 2 minutes, with no restart |
| An MCP server changes a tool's description or schema | Nothing | On the server's `tools/list_changed` notification or the next 5-minute re-list. kaddie-tools logs and counts the change. Runs that start afterwards see it. |
| Disable a source in a hurry | Set `enabled: false` and upgrade, or delete its Secret | Within about a minute either way. The break-glass steps in the [runbook](runbook.md) stop everything faster. |

Each replica reloads on its own. For about a minute, two replicas can serve
different tool lists.

A mistake inside a source takes only that source offline, at startup and
on a reload (see [A misconfigured source](#a-misconfigured-source)). A
mistake anywhere else in the config, such as `tools.clusterDomain`,
`tools.defaults.limits`, `agentRead` or `proposals`, or a config that isn't
valid YAML, is different. If a reloaded config has one, kaddie-tools keeps
serving the previous config. It logs the error and sets
`kaddie_tools_config_reload_failed` to 1 until a valid config loads. A reload
never stops the process. At startup, such a mistake stops kaddie-tools with
one log line that names the problem. Helm's schema checks these values
before anything changes.

## Read the result

At startup, on every reload and on every MCP re-list, kaddie-tools logs:

- One line per source. `source ready` gives the protocol and the tool counts.
  For `mcp`, it gives how many tools are indexed for `search_tools`.
  `source unavailable` gives the reason.
- One line per `http` tool and per overridden `mcp` tool. `tool available`
  or `tool overridden` gives the wire name, the parameters the LLM sees and a
  definition hash. `tool unavailable` gives the reason.
- One line per rejected reload, with the error. The previous config stays in
  force.

Read them with:

```sh
kubectl -n kaddie-system logs deploy/kaddie-tools | jq 'select(.msg | test("^(source|tool|tools|config)"))'
```

The same facts are in the metrics `kaddie_tools_source_up`,
`kaddie_tools_tool_available` and `kaddie_tools_config_reload_failed`. Each
run's instructions also name every unavailable source. These facts come
from the configuration, the mounted files and, for `mcp`, the server's
answers. They don't show whether an `http` backend answers: only calls do.

| Reason | Applies to | Clears when |
| --- | --- | --- |
| `Disabled` | A source with `enabled: false` | The values change |
| `ConfigInvalid` | A source with a mistake in its values, or that clashes with another source | The values are fixed and reload |
| `SecretNotMounted`, `SecretKeyMissing` | A source. `SecretNotMounted` includes a Secret that mounts no key. | The Secret or the key appears |
| `CAInvalid` | A source | The CA bundle parses |
| `TokenRequestFailed` | An `oauth2` source that has had no token. See [When the token endpoint fails](#when-the-token-endpoint-fails). | A token request succeeds |
| `Unreachable` | An `mcp` source whose `initialize` or `tools/list` failed at startup | A retry succeeds. Retries back off from 5 seconds to 5 minutes. |
| `ProtocolUnsupported` | An `mcp` source | The server changes |
| `ToolNotOffered` | An `mcp` override | The server offers the tool |
| `SchemaInvalid`, `OverlayLoosens` | A tool | The server or the values change |
| `NameInvalid` | An `mcp` tool whose wire name is invalid or collides | The server or the values change |

A tool is `SchemaInvalid` when its input schema, overrides applied, is not
an object schema, uses a `$ref` to another document, doesn't compile, or is
over 16 KiB as canonical JSON (RFC 8785). A schema is read as JSON Schema
2020-12 unless its `$schema` declares 2019-09 or draft-07, which are read
under that draft. Any other declared dialect is `SchemaInvalid`. The size
cap keeps one source from growing the tool catalog past what the agent
reads. The `tool unavailable` log line gives the exact problem.

A source that served and then goes down keeps its tools in the list. Its
calls fail with `SourceUnavailable`. For an `mcp` source,
`kaddie_tools_source_up` drops to 0, and the source keeps its last good tool
list until a re-list succeeds. For an `http` source,
`kaddie_tools_source_up` stays 1, because it tracks only the configuration
and the credential. An `http` backend that doesn't answer shows up in its
calls instead: they fail with `SourceUnavailable` and the detail
`Unreachable`, they are counted in
`kaddie_tools_calls_total{outcome="Error"}` and
`kaddie_tools_rejected_total{reason="SourceUnavailable"}`, and each one logs
`source request failed`. An HTTP error status is `HttpStatus`, and a refused
credential is `SourceAuthFailed`. An `oauth2` source of either type also
drops to 0 while its token requests fail (see
[When the token endpoint fails](#when-the-token-endpoint-fails)).
kaddie-tools' readiness never depends on a source.

## Limits

Each source inherits `tools.defaults.limits`. Its own `limits` override any
of them.

| Limit | Default | What it caps | When exceeded |
| --- | --- | --- | --- |
| `timeout` | `10s` | One call, from connect to the last byte | `Timeout` |
| `maxConcurrent` | `4` | Calls in flight to the source | Waits up to 2 seconds for a slot, then `RateLimited` |
| `callsPerMinute` | `60` | Calls to the source, as a token bucket | `RateLimited`, with the seconds until the next token |
| `maxResponseBytes` | `8388608` (8 MiB) | What kaddie-tools reads from the source | `ResponseTooLarge` |
| `maxResultBytes` | `65536` (64 KiB) | What the model receives. In `tools.defaults`, it also caps the built-in tools. | Cut with a marker that says how much was left out |
| `maxArgumentBytes` | `16384` (16 KiB) | A call's arguments as JSON | `InvalidArguments` |

Each replica keeps its own count. With the default 2 replicas, a source can
see up to twice `maxConcurrent` and twice `callsPerMinute`. Set the limits
for the number of replicas you run. The agent's own per-run budgets still
apply on top.

## Risks you accept

A tool source can't change the cluster. kaddie-tools' only write is still a
proposal, which a human reviews. A source does widen what an attacker could
read or send out. By adding one, you accept these risks:

- **No egress NetworkPolicy.** The kaddie-tools NetworkPolicy limits only
  ingress. kaddie-tools' own code keeps calls on configured origins, which are
  each source's `url` and, with `oauth2`, its `tokenUrl`, and the registered
  git repositories whose host has a credential: it
  checks each address when it connects, refuses loopback, link-local and
  cloud metadata addresses (`169.254.169.254`, `fd00:ec2::254`,
  `fd20:ce::254`, `fd00:c1::a9fe:a9fe` and `64:ff9b::a9fe:a9fe`), follows
  redirects only to the same origin and ignores `HTTP_PROXY`. Every refused
  address is logged as `destination refused` and counted in
  `kaddie_tools_rejected_total{reason="Destination"}`. Code execution in kaddie-tools, a bug in those
  checks, or a compromised dependency could reach any host. At stake are
  every tool credential, the cluster reads the agent may make, and the
  redaction key. For a network backstop, apply your own egress
  NetworkPolicy outside the chart. Allow the kube-apiserver, DNS, each source
  and each git host.
- **External results are not redacted.** Results from a source reach the LLM
  and the session store as the source sent them. A source whose responses
  can hold a credential must not be added.
- **An mcp source is read-only only as far as its credential is.** The agent
  can find and call every tool an MCP server offers, writes included. The
  base guarantee that the agent only reads holds for an `mcp` source only if
  its credential can only read.
- **Every session reader sees external results.** External calls don't count
  toward session visibility. Someone who may read only namespace `a` can open
  a session that holds metrics or logs about namespace `b`. Add only sources
  whose data every session reader may see, or scope each credential to that
  audience.
- **An MCP server can rewrite its tools.** A server, its vendor or an attacker
  who controls it can change a tool's description into an instruction, or
  widen its schema. The next run sees the change. kaddie-tools puts a fixed
  line in front of every external description, cuts descriptions at 2 KiB,
  and logs every change with a diff, or with both definition hashes when
  either side is over 32 KiB. Override the description of any tool
  from a server you don't run.
- **Free text leaves the cluster.** A string input with no `maxLength` can
  carry up to `maxArgumentBytes` of LLM-chosen text to a source in one call.
  Set `maxLength` or a `pattern` on inputs where you can. Every argument is in
  the session record.
- **Truncated results can look complete.** A cut-off list or JSON document
  carries a marker, and the prompt tells the model not to treat it as
  complete.
- **Limits are per replica.** See [Limits](#limits).
- **Revocation lags.** A credential removed from the Secret stays in use for
  up to about 2 minutes. Revoke it on the source's side to stop it at once.
- **Config changes don't roll the pods.** A ConfigMap edit changes which tools
  reach the LLM within about a minute. Only the installer can write to
  `kaddie-system`, the cluster audit log records the write, and kaddie-tools
  logs every reload.
- **Mistakes show up after the change is live.** Helm doesn't check sources.
  A source that kaddie-tools refuses, at startup, on a reload or at run
  time, affects only that source or tool, and the log lines name the reason
  and the key.

## What doesn't fit

| Need | Answer |
| --- | --- |
| Custom code, or a system with no MCP server or JSON API, such as Elasticsearch or Datadog | Put it behind an MCP server and add that. kaddie-tools has no plugins. |
| An MCP server that speaks only stdio | Run it elsewhere behind a Streamable HTTP bridge. kaddie-tools never starts processes. |
| A tool that writes, such as acknowledging a page, posting to chat or opening a ticket | Not as a tool. |
| OAuth 2 where a person logs in, such as the authorization code or device code flow | Not supported. Use [client credentials](#oauth-2-client-credentials), or a static token if the provider issues one. |
| A search or GraphQL API that takes only `POST` | Not supported. Put it behind an MCP server that offers a read-only tool. |
