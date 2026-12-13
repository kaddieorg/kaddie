#!/usr/bin/env bash
# Verifies a published release from the outside, as an adopter would:
# - every image and the chart carry a cosign keyless signature from this
#   repository's release workflow;
# - every image is a linux/amd64 + linux/arm64 index, and its version tag
#   resolves to the digest the chart pins;
# - the chart pulled from the registry has the release version as version and
#   appVersion, and renders exactly the pushed images.
# Reads digests.txt and chart-digest.txt from the current directory.
#
#   hack/release/verify.sh <registry> <version> <certificate identity>
set -euo pipefail

registry="$1"
version="$2"
identity="$3"
issuer=https://token.actions.githubusercontent.com
here="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"

verify_sig() {
  cosign verify --certificate-identity "$identity" --certificate-oidc-issuer "$issuer" "$1" > /dev/null
  echo "verify: signature ok: $1"
}

while read -r ref; do
  [ -n "$ref" ] || continue
  verify_sig "$ref"
  repo="${ref%@*}"
  digest="${ref#*@}"
  tagged="$(docker buildx imagetools inspect "$repo:v$version" --format '{{ json .Manifest }}' | jq -r .digest)"
  if [ "$tagged" != "$digest" ]; then
    echo "verify: $repo:v$version is $tagged, the chart pins $digest" >&2
    exit 1
  fi
  platforms="$(docker buildx imagetools inspect "$ref" --raw \
    | jq -r '[.manifests[] | select(.platform.os != "unknown") | "\(.platform.os)/\(.platform.architecture)"] | sort | join(" ")')"
  if [ "$platforms" != "linux/amd64 linux/arm64" ]; then
    echo "verify: $ref has platforms [$platforms], want linux/amd64 linux/arm64" >&2
    exit 1
  fi
done < digests.txt

chart_ref="$(cat chart-digest.txt)"
verify_sig "$chart_ref"

pulled="$(mktemp -d)"
helm pull "oci://$registry/charts/kaddie" --version "$version" --destination "$pulled"
tgz="$pulled/kaddie-$version.tgz"
for key in version appVersion; do
  got="$(helm show chart "$tgz" | sed -n "s/^$key: *\"\{0,1\}\([^\" ]*\)\"\{0,1\}.*/\1/p")"
  if [ "$got" != "$version" ]; then
    echo "verify: the published chart's $key is $got, want $version" >&2
    exit 1
  fi
done
bash "$here/check-rendered.sh" "$tgz" digests.txt
echo "verify: release $version ok"
