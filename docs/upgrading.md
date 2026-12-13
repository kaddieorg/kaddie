# Upgrading

How Kaddie releases are versioned, how to verify one, and what happens when
you upgrade, roll back or uninstall. How a release is cut is in
[releasing.md](releasing.md).

## Versions

Every release ships every component image and the chart under one version,
from one tag. The components share the session store protocol, the CRD types
and the proposal rules, so they are only tested together. Tag `vX.Y.Z`
publishes:

- `ghcr.io/kaddieorg/<component>:vX.Y.Z` for kaddie-agent, kaddie-sessions,
  kaddie-store-fs, kaddie-tools and kaddie-ui, each for linux/amd64 and
  linux/arm64;
- the chart `oci://ghcr.io/kaddieorg/charts/kaddie` at version `X.Y.Z`, with
  appVersion `X.Y.Z`.

The chart is the release manifest: it pins every image by digest, never by
tag. Every binary is stamped with the version, so every release changes every
digest.

Releases stay below 1.0 while the CRDs are `v1alpha1`. Below 1.0, a minor
release (0.2.0) may break something: a values change, a CRD change or removed
behaviour. A patch release (0.1.1) only fixes. [CHANGELOG.md](../CHANGELOG.md)
and the GitHub release say which applies, and every breaking change is listed
first.

## Verifying a release

Each GitHub release carries the packaged chart, the CRDs (`kaddie-crds.yaml`),
an SBOM per image and `digests.txt`, which lists every image and the chart by
digest. Images and the chart are signed with cosign keyless signing by the
release workflow:

```sh
cosign verify ghcr.io/kaddieorg/kaddie-agent@sha256:<digest> \
  --certificate-identity https://github.com/kaddieorg/kaddie/.github/workflows/release.yaml@refs/tags/v0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com

cosign verify ghcr.io/kaddieorg/charts/kaddie@sha256:<digest> \
  --certificate-identity https://github.com/kaddieorg/kaddie/.github/workflows/release.yaml@refs/tags/v0.1.0 \
  --certificate-oidc-issuer https://token.actions.githubusercontent.com
```

Each image also carries SBOM and provenance attestations:
`docker buildx imagetools inspect <image>@<digest> --format '{{ json .SBOM }}'`.

## Upgrading

```sh
helm upgrade kaddie oci://ghcr.io/kaddieorg/charts/kaddie --version X.Y.Z --namespace default
```

With Argo CD or Flux, change the chart version instead. Read the release's
breaking changes first: `values.schema.json` rejects a removed or renamed
value, so `helm upgrade` fails before it changes anything if your values need
editing.

What the upgrade does:

1. **CRDs.** The CRDs are chart templates, so Helm applies the new schemas
   before anything else. Stored objects are not rewritten.
2. **Components.** Every Deployment rolls, because every digest changed.
   kaddie-sessions uses the `Recreate` strategy, so it is unavailable for a
   short time while it restarts and rebuilds its state from the store. The
   other components roll one pod at a time.
3. **Mixed versions.** While pods roll, components from the old and new
   release talk to each other. The session store protocol stays compatible
   with the previous release; CI runs `buf breaking` against the last release
   tag on every change.

A patch release for an older minor (0.1.1 after 0.2.0 exists) comes from a
`release-0.1` branch, so you can take fixes without taking features.

You can override one component's `image.digest` for a hotfix, but that
combination is outside the tested set: move back to a whole release soon.

## CRD changes

Within `v1alpha1`, CRD changes stay additive. That is a rule for Kaddie's own
releases, and the reason is how the API server treats stored objects:

- **Safe in any release:** new optional fields, new enum values, looser
  validation. Old pods that are still running during the upgrade ignore the
  new fields.
- **Never within v1alpha1:** removing, renaming or retyping a field, or
  tightening validation (a new required field, a narrower enum, a new CEL
  rule). The API server would drop a removed field from every stored object,
  and an object that no longer passes validation can't be updated at all,
  including its status and finalizers. Changes like these need a new API
  version with a conversion path.

## Rolling back

```sh
helm rollback kaddie --namespace default
```

A rollback restores the previous release's digests and the previous CRD
schemas. Fields the newer release added stop showing up, but their stored
values remain and come back if you upgrade again. Because CRD changes are
additive, the older components never depend on those fields.

## Uninstalling

`helm uninstall` removes the components but keeps the CRDs, and so every
SREProposal, SRETrigger and SREConfig (`helm.sh/resource-policy: keep`). It
also keeps the `kaddie-agent-read` ClusterRole and the kaddie-sessions volume.
A later `helm install` with the same release name and namespace adopts them
again.

To remove everything, delete the CRDs after uninstalling. This deletes every
proposal and cannot be undone:

```sh
kubectl delete crd sreproposals.kaddie.org sretriggers.kaddie.org sreconfigs.kaddie.org
```

### CRDs applied outside Helm

Before 0.1.0, the CRDs were installed from the chart's `crds/` directory, or
applied with `kubectl`, so Helm doesn't own them. The first `helm upgrade`
or `helm install` that includes them refuses to proceed until they carry
Helm's ownership metadata:

```sh
for crd in sreproposals.kaddie.org sretriggers.kaddie.org sreconfigs.kaddie.org; do
  kubectl label crd "$crd" app.kubernetes.io/managed-by=Helm --overwrite
  kubectl annotate crd "$crd" meta.helm.sh/release-name=kaddie meta.helm.sh/release-namespace=default --overwrite
done
```

Use your release name and namespace if they differ.
