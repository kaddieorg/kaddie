# Upgrading

This page covers how Kaddie releases are versioned, how to verify one, and
how to upgrade, roll back or uninstall. How a release is cut is in
[releasing.md](releasing.md).

## Versions

Every release ships every component image and the chart under one version,
from one tag. The components share the session store protocol, the CRD types
and the proposal rules, so we only test them together.

Tag `vX.Y.Z` publishes:

- `ghcr.io/kaddieorg/<component>:vX.Y.Z` for kaddie-agent, kaddie-sessions,
  kaddie-store-fs, kaddie-tools and kaddie-ui, each for linux/amd64 and
  linux/arm64
- The chart `oci://ghcr.io/kaddieorg/charts/kaddie` at version `X.Y.Z`, with
  appVersion `X.Y.Z`

The chart is the release manifest. It pins every image by digest, never by
tag. Every binary is stamped with the version, so every release changes every
digest.

Releases stay below 1.0 while the CRDs are `v1alpha1`. Below 1.0, a minor
release (0.2.0) can break things: a values change, a CRD change or removed
behavior. A patch release (0.1.1) only fixes bugs.

[CHANGELOG.md](../CHANGELOG.md) and the GitHub release say which kind a
release is. Both list every breaking change first.

A patch release for an older minor (0.1.1 after 0.2.0 exists) comes from a
`release-0.1` branch. You can take its fixes without taking new features.

## Verifying a release

Each GitHub release carries:

- The packaged chart
- The CRDs, in `kaddie-crds.yaml`
- An SBOM per image
- `digests.txt`, which lists every image and the chart by digest

The release workflow signs the images and the chart with cosign keyless
signing. Each line of `digests.txt` is a full `<image>@sha256:<digest>`
reference. Copy the digest from there, and replace `v0.1.0` with the
release's tag:

```sh
cosign verify ghcr.io/kaddieorg/kaddie-agent@sha256:<digest> \
  --certificate-identity https://github.com/kaddieorg/kaddie/.github/workflows/release.yaml@refs/tags/v0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

cosign verify ghcr.io/kaddieorg/charts/kaddie@sha256:<digest> \
  --certificate-identity https://github.com/kaddieorg/kaddie/.github/workflows/release.yaml@refs/tags/v0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

`cosign verify` exits 0 only when a signature matches that workflow identity
and issuer.

Each image also carries SBOM and provenance attestations. Print the SBOM
with:

```sh
docker buildx imagetools inspect <image>@<digest> --format '{{ json .SBOM }}'
```

## Upgrading

**Read the release's breaking changes before you upgrade.** If your values
need editing, `helm upgrade` fails before it changes anything.
`values.schema.json` rejects a removed or renamed value.

If you installed the CRDs before 0.1.0, adopt them into Helm first. See
[CRDs applied outside Helm](#crds-applied-outside-helm).

Then upgrade:

```sh
helm upgrade kaddie oci://ghcr.io/kaddieorg/charts/kaddie --version X.Y.Z --namespace default
```

With Argo CD or Flux, change the chart version instead.

During the upgrade:

- Helm applies the new CRD schemas before it rolls the components, because
  the CRDs are chart templates. It does not rewrite stored objects.
- Every Deployment rolls, because every digest changed.
- kaddie-sessions uses the `Recreate` strategy. It is unavailable for a short
  time while it restarts and rebuilds its state from the store.
- The other components roll one pod at a time.
- Old and new pods work together while they roll. The session store protocol
  stays compatible with the previous release.

You can override one component's `image.digest` for a hotfix. That
combination is outside the tested set, so move back to a whole release soon.

### CRDs applied outside Helm

Before 0.1.0, the CRDs were installed from the chart's `crds/` directory or
applied with `kubectl`, so Helm doesn't own them. The first `helm upgrade` or
`helm install` that includes them refuses to run until they carry Helm's
ownership metadata.

Add the metadata with:

```sh
for crd in sreproposals.kaddie.org sretriggers.kaddie.org sreconfigs.kaddie.org; do
  kubectl label crd "$crd" app.kubernetes.io/managed-by=Helm --overwrite
  kubectl annotate crd "$crd" meta.helm.sh/release-name=kaddie meta.helm.sh/release-namespace=default --overwrite
done
```

Use your release name and namespace if they differ.

## CRD changes

Within `v1alpha1`, every CRD change is additive: new optional fields, new
enum values or looser validation. No release removes, renames or retypes a
field, or tightens validation. So old pods ignore new fields during an
upgrade, and a rollback keeps your stored data.

## Rolling back

Roll back to the previous release with:

```sh
helm rollback kaddie --namespace default
```

This restores the previous release's digests and CRD schemas. Fields the
newer release added stop showing up. Their stored values remain and come back
if you upgrade again.

The older components never depend on those fields, because CRD changes are
additive.

## Uninstalling

`helm uninstall` removes the components. It keeps these, because each carries
`helm.sh/resource-policy: keep`:

- The CRDs, and with them every SREProposal, SRETrigger and SREConfig
- The `kaddie-agent-read` ClusterRole
- The kaddie-sessions volume

A later `helm install` with the same release name and namespace adopts them
again.

To remove the CRDs and every object in them, delete the CRDs after you
uninstall.

***This deletes every proposal, trigger and config. It cannot be undone.***

```sh
kubectl delete crd sreproposals.kaddie.org sretriggers.kaddie.org sreconfigs.kaddie.org
```
