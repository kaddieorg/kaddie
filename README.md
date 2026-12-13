<h1 align="center">
  <picture>
    <source media="(prefers-color-scheme: dark)" srcset="docs/images/kaddie-logo-horizontal-color-on-dark.svg">
    <img alt="Kaddie" src="docs/images/kaddie-logo-horizontal-color.svg" width="360">
  </picture>
</h1>

<p align="center">
  An agentic SRE operator for Kubernetes that fixes what's broken and helps you
  build what's next, but never changes your cluster itself.
</p>

An LLM can help you fix a broken cluster or build something new in it. An LLM
with write access can also break it.

Kaddie lets an LLM investigate your cluster and draft changes, called
*proposals*. A proposal can fix a problem or create the new resources you ask
for. **The LLM never holds a credential that can change the cluster.**
It reads the cluster through a broker that redacts Secret data before anything
reaches the model.

A human reviews every proposal. They dry-run it as themselves, then execute it
with their own credentials.

Kaddie 0.1.0 ships these components:

- `kaddie-agent` - the LLM harness that investigates and writes proposals
- `kaddie-tools` - the read-only broker the agent uses for cluster reads
- `kaddie-sessions` - records every investigation in an append-only session
  store, with `kaddie-store-fs` as the default filesystem store
- `kaddie-ui` - where you review, dry-run and execute proposals, signed in
  through OIDC
- The `kaddie` Helm chart - the `SREProposal`, `SREConfig` and `SRETrigger`
  CRDs, RBAC, NetworkPolicies and TLS

The GitOps write path (`kaddie-git-writer` and `kaddie-renderer`) is coming in a
later release. Releases stay below 1.0 while the CRDs are `v1alpha1`. Read what
each release changes in the [changelog](CHANGELOG.md).

## Install

Prerequisites:

1. Kubernetes 1.28 or later
2. [cert-manager](docs/deployment.md#tls), installed before Kaddie
3. A namespace for the Helm release record other than `kaddie-system`

The default TLS mode needs cert-manager. The chart refuses to render on a
cluster that doesn't serve `cert-manager.io/v1`. On Kubernetes 1.28 and 1.29,
use cert-manager v1.19, because v1.20 and later don't install there.

The chart creates and owns the `kaddie-system` namespace. Put the Helm release
in another namespace, such as `default` below.

```sh
helm install kaddie oci://ghcr.io/kaddieorg/charts/kaddie --version 0.1.0 --namespace default
```

**The system starts Halted.** The chart never creates `SREConfig/default`. The
install notes print the command that enables Kaddie and the Secrets to create.

The published chart pins every image by digest. A chart from a git checkout has
all-zero placeholder digests instead, which render but pull nothing.

Read more about [installing and configuring Kaddie](docs/deployment.md#install).

## Documentation

- [Install and configure Kaddie](docs/deployment.md#install)
- [Upgrade Kaddie and verify a release](docs/upgrading.md)
- [Stop Kaddie in an emergency](docs/runbook.md)
- [Set up the audit policy and detections](docs/audit-policy.md)

## Layout

| Path | What |
| --- | --- |
| `cmd/` | One binary per component: kaddie-agent, kaddie-sessions, kaddie-store-fs, kaddie-tools, kaddie-ui, kaddie-git-writer, kaddie-renderer |
| `pkg/apis/v1alpha1` | API types for `kaddie.org/v1alpha1`; the CRDs are generated from them |
| `charts/kaddie` | The Helm chart; `templates/crds/` is generated, RBAC comes only from `templates/_rbac_rules.tpl` |
| `hack/` | Developer tools: CRD post-processing, the traceability checker, release scripts |
| `test/envtest` | CRD and CEL tests against a real 1.28 kube-apiserver |
| `test/chart` | Render tests for the chart, GitOps on and off |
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

Read more about [cutting a release](docs/releasing.md).

## License

Apache-2.0. See [`LICENSE`](LICENSE).
