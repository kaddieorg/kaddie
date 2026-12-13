#!/usr/bin/env bash
# Checks that a stamped chart renders exactly the pushed images: every image
# in the digests file, each by digest, and nothing else. The UI is off by
# default, so it renders with the UI on and a placeholder OIDC issuer.
#
#   hack/release/check-rendered.sh <chart dir or .tgz> <digests.txt>
set -euo pipefail

chart="$1"
digests="$2"

rendered="$(helm template kaddie "$chart" --set tls.mode=existing \
  --set ui.enabled=true --set ui.oidc.issuer=https://issuer.example.com --set ui.oidc.clientID=kaddie \
  | sed -n 's/^[[:space:]]*image:[[:space:]]*"\{0,1\}\([^"]*\)"\{0,1\}[[:space:]]*$/\1/p' | sort -u)"
want="$(grep -v '^[[:space:]]*$' "$digests" | sort -u)"

if [ "$rendered" != "$want" ]; then
  echo "check-rendered: the chart's images differ from the pushed digests" >&2
  diff <(echo "$want") <(echo "$rendered") >&2 || true
  exit 1
fi
echo "check-rendered: $(echo "$rendered" | wc -l | tr -d ' ') images, all pinned to the pushed digests"
