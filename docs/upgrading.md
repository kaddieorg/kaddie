# Upgrade Kaddie

Kaddie releases every component and the chart together, under one version.
You verify a release with cosign, upgrade with `helm upgrade` and roll back
with `helm rollback`.

## Versions

Each tag `vX.Y.Z` publishes:

- `ghcr.io/kaddieorg/<component>:vX.Y.Z` for kaddie-agent,
  kaddie-git-adapter, kaddie-sessions, kaddie-store-fs, kaddie-tools and
  kaddie-ui, each for `linux/amd64` and `linux/arm64`
- The chart `oci://ghcr.io/kaddieorg/charts/kaddie` at version `X.Y.Z`, with
  `appVersion` `X.Y.Z`

We test the components only together. They share the session store protocol,
the CRD types and the proposal rules.

The chart is the release manifest. It pins every image by digest, never by
tag. Every release changes every digest, because each binary carries its
version.

Releases stay below 1.0 while the CRDs are `v1alpha1`. Below 1.0:

- **Minor release (0.2.0):** Can break things, such as a values change, a CRD
  change or removed behavior
- **Patch release (0.1.1):** Fixes bugs only

[CHANGELOG.md](../CHANGELOG.md) and the GitHub release list every breaking
change first.

A patch for an older minor, like 0.1.1 after 0.2.0, comes from a `release-0.1`
branch. You get its fixes without the new features.

## Verify a Release

Every image and the chart are signed with cosign keyless signing. Each GitHub
release carries:

- The packaged chart
- The CRDs, in `kaddie-crds.yaml`
- An SBOM per image
- `digests.txt`, which lists every image and the chart by digest

Copy a digest from `digests.txt`, then verify it. Replace `v0.1.0` with the
release's tag:

```sh
cosign verify ghcr.io/kaddieorg/kaddie-agent@sha256:<digest> \
  --certificate-identity https://github.com/kaddieorg/kaddie/.github/workflows/release.yaml@refs/tags/v0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

cosign verify ghcr.io/kaddieorg/charts/kaddie@sha256:<digest> \
  --certificate-identity https://github.com/kaddieorg/kaddie/.github/workflows/release.yaml@refs/tags/v0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

`cosign verify` exits 0 only when the signature comes from Kaddie's release
workflow.

Each image also carries SBOM and provenance attestations. Print the SBOM with:

```sh
docker buildx imagetools inspect <image>@<digest> --format '{{ json .SBOM }}'
```

## Upgrade

### Step 1. Read the Breaking Changes

**Read the release's breaking changes before you upgrade.** They're listed
first in the GitHub release.

If your values need editing, `helm upgrade` fails before it changes anything.
`values.schema.json` rejects a removed or renamed value.

### Step 2. Adopt CRDs Installed Before 0.1.0

_Skip this step if you installed 0.1.0 or later._

Before 0.1.0, the CRDs came from the chart's `crds/` directory or from
`kubectl apply`. Helm doesn't own them, so it refuses to upgrade them. Add
Helm's ownership metadata:

```sh
for crd in sreproposals.kaddie.org sretriggers.kaddie.org sreconfigs.kaddie.org; do
  kubectl label crd "$crd" app.kubernetes.io/managed-by=Helm --overwrite
  kubectl annotate crd "$crd" meta.helm.sh/release-name=kaddie meta.helm.sh/release-namespace=default --overwrite
done
```

Use your own release name and namespace if they differ.

### Step 3. Run the Upgrade

Upgrade the release:

```sh
helm upgrade kaddie oci://ghcr.io/kaddieorg/charts/kaddie --version X.Y.Z --namespace default
```

With Argo CD or Flux, change the chart version instead.

During the upgrade:

- Helm applies the new CRD schemas first. Your stored objects stay as they are.
- Every Deployment rolls, because every digest changed.
- kaddie-sessions restarts, and is unavailable while it rebuilds its state from
  the store.
- The other components roll one pod at a time.
- Old and new pods work together while they roll.

The upgrade is done when every pod in `kaddie-system` is `Ready`:

```sh
kubectl -n kaddie-system get pods
```

You can override one component's `image.digest` for a hotfix. We don't test
that combination, so move back to a whole release soon.

## Roll Back

Roll back to the previous release:

```sh
helm rollback kaddie --namespace default
```

This restores the previous release's digests and CRD schemas. Your data stays.

Every CRD change within `v1alpha1` is additive: new optional fields, new enum
values or looser validation. No release removes, renames or retypes a field.
So fields the newer release added stop showing up after a rollback. Their
stored values come back when you upgrade again.

## Uninstall

`helm uninstall` removes the components and the `kaddie-system` namespace. It
keeps:

- The CRDs, and with them every SREProposal, SRETrigger and SREConfig
- The `kaddie-agent-read` ClusterRole

A later `helm install` with the same release name and namespace adopts them
again.

The kaddie-sessions volume lives in `kaddie-system`, so the uninstall deletes
it. Back it up first if you want to keep your sessions.

To remove the CRDs and every object in them, delete the CRDs after you
uninstall.

***This deletes every proposal, trigger and config. It cannot be undone.***

```sh
kubectl delete crd sreproposals.kaddie.org sretriggers.kaddie.org sreconfigs.kaddie.org
```
