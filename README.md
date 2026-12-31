
<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/kaddie-logo-horizontal-color-on-dark.svg">
    <img alt="Kaddie" src="docs/images/kaddie-logo-horizontal-color.svg" width="360">
  </picture>
</h1>

<p align="center">
  An agentic SRE for Kubernetes that fixes what's broken and helps you
  build what's next, but never changes your cluster itself.
</p>

An improperly permissioned agent acting against your cluster creates risk for your
organization and customers.

Kaddie ships an agentic operator that reads the live state of your cluster but cannot draft changes.
Instead, the agent introduces *proposals* - which can fix a problem or create the new resources you ask
for.

With multiple layers of security baked in, **the LLM never holds a credential that can change the cluster.** and reads the cluster through a broker that redacts Secret data before anything
reaches the model.

Kaddie is built for enterprise. It helps you manage critical infrastructure
with a human in the loop at all times. A human reviews every proposal, dry-runs
it to preview the set of changes against the live cluster, then executes it with their own credentials.

Kaddie 0.1.0 ships these components:

- `kaddie-agent` - the LLM gateway and harness responsible for investigations and proposals
- `kaddie-tools` - a configurable broker that the agent uses to access an extensible set of tools
- `kaddie-sessions` - a pluggable session store that supports chat persistence through a variety of storage options
- `kaddie-ui` - interface for the human, where you review, dry-run and execute proposals. You sign in through your OIDC provider, and kaddie-ui acts with your own Kubernetes permissions.
- The `kaddie` Helm chart - the `SREProposal`, `SREConfig` and `SRETrigger`
  CRDs, RBAC, NetworkPolicies and TLS

For teams that deploy with Argo CD or Flux, Kaddie changes git instead of the
cluster. `kaddie-git-adapter` turns an approved proposal into a pull request on
GitHub, GitLab, Gitea or Forgejo. *It is on `main` and ships with the next
release.* Read more about [changing git through Kaddie](docs/gitops/README.md).

## Install

Prerequisites:

1. Kubernetes 1.28 or later
2. [cert-manager](docs/deployment.md#tls) - recommended when you need component to component TLS
3. [An OIDC issuer your kube-apiserver trusts](docs/deployment.md#kaddie-ui-and-oidc) - required for kaddie-ui, which is off by default

The chart creates and owns the `kaddie-system` namespace. Put the Helm release
in another namespace, such as `default` below.

```sh
helm install kaddie oci://ghcr.io/kaddieorg/charts/kaddie --version 0.1.0 --namespace default
```

Read more about [installing and configuring Kaddie](docs/deployment.md#install).

## Documentation

- [Install and configure Kaddie](docs/deployment.md#install)
- [Upgrade Kaddie and verify a release](docs/upgrading.md)
- [Start sessions from triggers](docs/triggers.md)
- [Add tool sources](docs/tools.md)
- [Change git through Kaddie](docs/gitops/README.md)
- [Read the runbook](docs/runbook.md)
- [Set up the audit policy and detections](docs/audit-policy.md)

## Layout

| Path | What |
| --- | --- |
| `cmd/` | One binary per component: kaddie-agent, kaddie-sessions, kaddie-store-fs, kaddie-tools, kaddie-ui, kaddie-git-adapter |
| `pkg/apis/v1alpha1` | API types for `kaddie.org/v1alpha1`; the CRDs are generated from them |
| `charts/kaddie` | The Helm chart; `templates/crds/` is generated, RBAC comes only from `templates/_rbac_rules.tpl` |
| `hack/` | Developer tools: CRD post-processing, the traceability checker, release scripts |
| `test/envtest` | CRD and CEL tests against a real 1.28 kube-apiserver |
| `test/chart` | Render tests for the chart |
| `test/e2e` | kind tests: RBAC enumeration, quota, audit, OIDC |
| `test/fixtures/yaml-samples` | The spec's YAML samples, used as test fixtures |
| `test/mocks/oidc` | Mock OIDC issuer for e2e tests |
| `test/infra` | kind configs and scripts |
| `test/TRACEABILITY.md` | Every spec test ID, its task and its implementing test |

## Development

You need Go, Helm, GNU Make, Docker, kind and kubectl. On Windows, run make
from Git Bash. The first time a target needs a tool such as golangci-lint or
controller-gen, make installs it into `./bin` at a pinned version.

```sh
make help                     # every target
make lint test                # lint and unit tests
make generate                 # regenerate deepcopy code and CRDs after editing pkg/apis
make test-envtest             # CRD/CEL tests on a 1.28 kube-apiserver
make chart-test               # helm lint plus render tests
make kind-up K8S=1.28         # kind cluster with audit logging and a mock OIDC issuer
make e2e FOCUS=T6,T43         # e2e tests, optionally narrowed to spec test IDs
make kind-down
```

The spec test IDs that `make e2e FOCUS` takes come from the design spec, which
lives outside this repository.

## License

Apache-2.0. See [`LICENSE`](LICENSE).
