#!/usr/bin/env bash
# The release gate for a pushed vX.Y.Z tag: the tag is semver, it points at a
# commit on main (or on a release-X.Y branch, for patch releases), and
# Chart.yaml's version and appVersion are X.Y.Z. Prints version=X.Y.Z for
# $GITHUB_OUTPUT. Needs the full history (actions/checkout fetch-depth: 0).
#
#   hack/release/gate.sh v0.1.0
set -euo pipefail

tag="$1"
version="${tag#v}"
if [ "$tag" = "$version" ]; then
  echo "gate: tag $tag does not start with v" >&2
  exit 1
fi

sha="$(git rev-list -n 1 "$tag")"
on_branch=""
for b in $(git for-each-ref --format='%(refname:short)' 'refs/remotes/origin/main' 'refs/remotes/origin/release-*'); do
  if git merge-base --is-ancestor "$sha" "$b"; then
    on_branch="$b"
    break
  fi
done
if [ -z "$on_branch" ]; then
  echo "gate: $tag ($sha) is not on main or a release-* branch" >&2
  exit 1
fi

# stamp checks the semver form and Chart.yaml's version and appVersion.
go run ./hack/release/stamp -chart charts/kaddie -version "$version"
echo "gate: $tag is on $on_branch and matches Chart.yaml" >&2
echo "version=$version"
