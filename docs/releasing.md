# Releasing

This page shows maintainers how to cut a Kaddie release. To learn what a
release contains, and how adopters verify and upgrade, read
[upgrading.md](upgrading.md).

## Pull request titles

Every PR merges by squash, with the PR title as the commit title. The release
tooling reads those titles, so each title is a
[Conventional Commit](https://www.conventionalcommits.org/). Put the task ID
in the title or the body.

```text
feat(ui): execution view (T6.8)
fix(tools): retry a refused watch
feat(chart)!: rename sessions.store to sessions.storage
```

The `pr-title` check fails any other title. The scope is optional and can be
any word.

The type decides the next version. Below 1.0:

- `fix` bumps the patch version
- `feat` bumps the minor version
- A breaking change (`!`, or a `BREAKING CHANGE:` footer) bumps the minor
  version

`docs`, `chore`, `test`, `ci`, `refactor` and similar types don't trigger a
release. They don't appear in the changelog either.

## The release PR

On every push to `main`, the `release-please` workflow updates one open PR
titled `chore: release X.Y.Z`. The PR holds the `CHANGELOG.md` entry and the
new `version` and `appVersion` in `charts/kaddie/Chart.yaml`. **Nothing is
released until a maintainer merges it.**

To release:

1. Read the release PR. Check the version, and check that it lists the
   breaking changes.
2. Approve the PR right before you merge it. release-please pushes to the PR
   whenever `main` moves, and the ruleset dismisses approvals on every push.
   Any maintainer can approve, because the release bot is the last pusher.
3. Merge the PR.

The merge tags `vX.Y.Z` and creates the GitHub release. The tag starts the
`release` workflow, which runs these stages in order:

- **Gate:** Checks that the tag is semver, sits on `main` or a `release-*`
  branch, and matches `Chart.yaml`. Then runs the full CI suite on the tagged
  commit. Nothing is published unless all of it passes.
- **Images:** Builds each component for `linux/amd64` and `linux/arm64`, with
  SBOM and provenance attestations. Pushes each image as `:vX.Y.Z` and signs
  it with cosign.
- **Chart:** `hack/release/stamp` writes the pushed digests into the chart.
  The workflow then checks and packages the chart, pushes it to
  `oci://ghcr.io/kaddieorg/charts`, and signs it.
- **Verify:** `hack/release/verify.sh` checks every signature, both platforms,
  the tags against the digests, and the published chart's version and images.
- **Release:** Attaches the chart package, CRDs, SBOMs and digest list to the
  GitHub release.

The workflow can fail after the tag exists for a reason outside the code,
such as a registry outage or a flaky test. In that case, open the failed run
and click the `Re-run all jobs` button. Each stage overwrites what an earlier
attempt pushed for the same version.

If the fix needs a code change, merge it as a `fix:` PR and release the next
patch version. The failed version stays unpublished.

`main` keeps all-zero placeholder digests in `values.yaml`. Only the
published chart has real digests, because digests exist only after the build.

### Release notes

release-please writes the notes from the PR titles. To add a hand-written
summary above them, add `hack/release/notes/vX.Y.Z.md` before you merge the
release PR. The release workflow puts it at the top of the GitHub release.

## Dry run

The `release` workflow can rehearse a release without touching the real
packages. From the `Actions` tab, open the `release` workflow and click the
`Run workflow` button. You can also run
`gh workflow run release.yaml --ref main`.

A dry run publishes, signs and verifies everything under
`ghcr.io/kaddieorg/dryrun` at version `0.0.0-dryrun.<sha>`. It creates no
GitHub release. For a faster run, untick the
`Run the full CI suite first, as a tagged release does` checkbox.

A PR that changes any of these files builds every image without pushing, then
checks the stamped chart:

- `build/`
- `hack/release/`
- `charts/kaddie/Chart.yaml` or `charts/kaddie/values.yaml`
- `.github/workflows/release.yaml`
- `release-please-config.json`

## Special versions

- **The first release:** `release-as` in `release-please-config.json` pins it
  to 0.1.0. Remove that line after 0.1.0 is released, so later releases follow
  the commit types.
- **1.0.0:** Cut it on purpose. Set `release-as: 1.0.0` for one release, then
  remove it. From 1.0, a breaking change bumps the major version.
- **Patch releases for an older minor:** Cut a `release-X.Y` branch from that
  minor's tag. When the first such patch is needed, give the branch its own
  release-please run with `target-branch: release-X.Y`.

## One-time setup

The repository already has this setup. We list it here so you can rebuild it.

- The repository has the `kaddie-release` GitHub App installed, with read and
  write access to contents, pull requests and issues. The `release-please`
  workflow uses the app's token, because a PR or tag created with
  `GITHUB_TOKEN` starts no workflows.
- The `RELEASE_APP_ID` Actions variable holds the app's numeric App ID. The
  `RELEASE_APP_PRIVATE_KEY` Actions secret holds its private key.
- The repository allows squash merges only, with the PR title as the commit
  title.
- The `main` ruleset requires `pr-title`, `buf-breaking` and every CI job. It
  also dismisses approvals on every push.

ghcr creates each package as private on its first push. After the first
release, make these packages public:

- `kaddie-agent`
- `kaddie-sessions`
- `kaddie-store-fs`
- `kaddie-tools`
- `kaddie-ui`
- `charts/kaddie`

For each package, open its page, click the `Package settings` link, then click
the `Change visibility` button.
