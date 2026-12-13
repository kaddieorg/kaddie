# Releasing

How a Kaddie release is cut. What a release contains, and how adopters
verify and upgrade, is in [upgrading.md](upgrading.md).

## Pull request titles

Every PR merges by squash, and the squash commit takes the PR title. The
release tooling reads those titles, so each title is a
[Conventional Commit](https://www.conventionalcommits.org/), with the task ID
in the title or body:

```text
feat(ui): execution view (T6.8)
fix(tools): retry a refused watch
feat(chart)!: rename sessions.store to sessions.storage
```

The `pr-title` check fails any other title. A scope is optional; when given it
is one of `agent`, `sessions`, `store`, `tools`, `ui`, `chart`, `proposal`,
`redact`, `api`, `e2e`, `ci`, `docs` or `deps`.

The type decides the next version. Below 1.0, `fix` bumps the patch version,
and `feat` or a breaking change (`!`, or a `BREAKING CHANGE:` footer) bumps
the minor version. `docs`, `chore`, `test`, `ci`, `refactor` and similar types
don't trigger a release or appear in the changelog.

## The release PR

On every push to main, the `release-please` workflow updates one open PR
titled `chore: release X.Y.Z`. It contains the CHANGELOG.md entry and the new
`version` and `appVersion` in `charts/kaddie/Chart.yaml`. Nothing is released
until a maintainer merges it.

To release:

1. Read the release PR. Check the version and that the breaking changes are
   listed.
2. Approve and merge it. The ruleset dismisses approvals on every push, and
   release-please pushes to this PR whenever main moves, so approve it just
   before merging. The release bot is its last pusher, so any maintainer may
   approve it.
3. Merging tags `vX.Y.Z` and creates the GitHub release. The tag starts the
   `release` workflow:
   - **Gate:** the tag is semver, it is on main (or a `release-*` branch), and
     it matches Chart.yaml. The full CI suite then runs on the tagged commit.
     Nothing is published unless all of it passes.
   - **Images:** each component is built for linux/amd64 and linux/arm64 with
     SBOM and provenance attestations, pushed as `:vX.Y.Z`, and signed with
     cosign.
   - **Chart:** `hack/release/stamp` writes the pushed digests into the
     chart, which is checked, packaged, pushed to
     `oci://ghcr.io/kaddieorg/charts` and signed.
   - **Verify:** `hack/release/verify.sh` checks every signature, both
     platforms, the tags against the digests, and the published chart's
     version and images.
   - **Release:** the chart package, CRDs, SBOMs and digest list are attached
     to the GitHub release.

If the workflow fails after the tag exists and the cause is outside the code
(a registry outage, a flaky test), choose "Re-run all jobs". Each step
overwrites what an earlier attempt pushed for the same version. If the fix
needs a code change, merge it as a `fix:` PR and release the next patch
version; the failed version stays unpublished.

Main keeps all-zero placeholder digests in `values.yaml`. Only the published
chart has real digests, because digests exist only after the build.

### Release notes

release-please writes the notes from the PR titles. To put a hand-written
summary above them, add `hack/release/notes/vX.Y.Z.md` before merging the
release PR. The release workflow puts it at the top of the GitHub release.

## Dry run

The `release` workflow can rehearse a release without touching the real
packages: Actions → release → Run workflow (or
`gh workflow run release.yaml --ref main`). It publishes, signs and verifies
everything under `ghcr.io/kaddieorg/dryrun` at version `0.0.0-dryrun.<sha>`,
and creates no GitHub release. Untick "Run the full CI suite first" for a
faster run.

A PR that changes `build/`, `hack/release/`, the chart's `Chart.yaml` or
`values.yaml`, or the release workflow builds every image without pushing and
checks the stamped chart.

## Special versions

- **The first release** is pinned to 0.1.0 by `release-as` in
  `release-please-config.json`. Remove that line once 0.1.0 is out, so later
  releases follow the commit types.
- **1.0.0** is deliberate: set `release-as: 1.0.0` for one release, then
  remove it. From 1.0, a breaking change bumps the major version.
- **Patch releases for an older minor** come from a `release-X.Y` branch cut
  from that minor's tag. Give it its own release-please run, with
  `target-branch: release-X.Y`, when the first such patch is needed.

## One-time setup

These are in place; they are listed so they can be rebuilt.

- The `kaddie-release` GitHub App (contents, pull requests and issues: read
  and write) is installed on the repository. Its numeric App ID is the
  `RELEASE_APP_ID` Actions variable, and its private key is the
  `RELEASE_APP_PRIVATE_KEY` Actions secret. release-please uses its token,
  because a PR or tag created with `GITHUB_TOKEN` starts no workflows.
- The repository allows squash merges only, with the PR title as the commit
  title. The `main` ruleset requires `pr-title`, `buf-breaking` and every CI
  job.
- ghcr creates each package private on its first push. Make
  `kaddie-agent`, `kaddie-sessions`, `kaddie-store-fs`, `kaddie-tools`,
  `kaddie-ui` and `charts/kaddie` public after the first release (Package
  settings → Change visibility).
