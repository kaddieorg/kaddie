# e2e infrastructure

`make kind-up K8S=<1.28|latest>` creates a kind cluster for the e2e tests with:

- the API server's audit log at `/var/log/kubernetes/audit/audit.log` in the
  control-plane container, written with `deploy/audit/policy.yaml` (base
  §9.3's suggested policy) followed by `audit-policy-tail.yaml`, which also
  records every other write at Metadata for the tests;
- a mock OIDC issuer (`test/mocks/oidc`) running as a container on the
  `kind` Docker network under the alias `kaddie-oidc`, trusted by the API
  server, with a host port the tests use to mint tokens. Its details are in
  `.generated/<cluster>/oidc.json`.
- cert-manager, which the chart's default `tls.mode` needs
  (`cert-manager-up.sh`): v1.19.6 on 1.28, the last release whose CRDs 1.28
  accepts, and v1.21.3 on `latest`. Run `cert-manager-up.sh` on a cluster made
  before cert-manager joined `kind-up`; `CERT_MANAGER_VERSION` picks the
  release.
- Flux's source-controller and helm-controller in `flux-system`, which the test
  that deploys the chart from git needs (`flux-up.sh`, from the release
  `flux/kustomization.yaml` pins). Run `flux-up.sh` on a cluster made before
  Flux joined `kind-up`.

`gitea/gitea.yaml` is the git host of the repository tests: one Gitea pod in a
namespace of its own, with an image pinned by digest. The tests apply it and
delete it, and `e2e-images.sh` loads its image.

## Findings from the OIDC spike (implementation plan T0.3)

- **1.28** has no structured authentication config, so `kind-1.28.yaml` sets
  the `--oidc-*` flags: issuer `https://kaddie-oidc:8443`, client ID
  `kaddie-ui`, username claim `email` with prefix `oidc:`, groups claim
  `groups` with prefix `oidc:`, and `--oidc-ca-file` for the issuer's CA.
  kubeadm v1beta3 takes `extraArgs` as a map.
- **1.34 and later** (the `latest` config runs 1.37) use
  `--authentication-config` with an `AuthenticationConfiguration` of
  `apiserver.config.k8s.io/v1`, the CA inlined as PEM. kubeadm v1beta4 takes
  `extraArgs` as a list of name/value pairs. 1.30 to 1.33 would need `v1beta1`.
- The API server needs the issuer only when it validates a token, so the
  issuer can start after the cluster. The issuer URL must be HTTPS and must
  resolve from inside the control-plane container; a Docker network alias does
  that.
- The prefixes appear in `SelfSubjectReview`: a token for
  `alice@example.com` in group `devs` authenticates as `oidc:alice@example.com`
  with groups `oidc:devs` and `system:authenticated` (`TestOIDC_Spike`).
- An admin kubeconfig with client certificates ignores `--token`: client
  certificates win. Test with a kubeconfig whose user holds only the token.
- kind v0.33 boots `kindest/node:v1.28.15`, the last 1.28 image.

What the chart docs must say: the API server must trust the identity provider
kaddie-ui signs users in with, using the flags on 1.28 to 1.29 or structured
authentication config from 1.30. Whatever username and group prefixes the
deployer configures are what `rbac.operators` subjects must use.
