#!/usr/bin/env bash
# Installs Flux's source-controller and helm-controller (test/infra/flux) into
# the e2e kind cluster, for the tests that have a reconciler apply the chart.
# Safe to run again on a cluster that has them.
#
#   flux-up.sh [cluster-name]
set -euo pipefail

CLUSTER="${1:-kaddie-e2e}"
INFRA="$(cd "$(dirname "${BASH_SOURCE[0]}")" && pwd)"
KUBECTL=(kubectl --context "kind-$CLUSTER")

echo "flux-up: installing source-controller and helm-controller"
"${KUBECTL[@]}" apply --server-side --force-conflicts -k "$INFRA/flux" >/dev/null
"${KUBECTL[@]}" -n flux-system rollout status deploy/source-controller deploy/helm-controller --timeout 300s
echo "flux-up: ready"
