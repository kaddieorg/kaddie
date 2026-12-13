#!/usr/bin/env bash
# Installs cert-manager into the e2e kind cluster and waits until its webhook
# admits cert-manager.io objects. The chart's default tls.mode needs it
# (implementation plan T0.2, T6.13). Safe to run again on a cluster that has it.
#
#   cert-manager-up.sh [cluster-name]
#
# kind-up.sh sets CERT_MANAGER_VERSION for the cluster's Kubernetes version.
set -euo pipefail

CLUSTER="${1:-kaddie-e2e}"
CERT_MANAGER_VERSION="${CERT_MANAGER_VERSION:-v1.21.3}"
KUBECTL=(kubectl --context "kind-$CLUSTER")

echo "cert-manager-up: installing cert-manager $CERT_MANAGER_VERSION"
"${KUBECTL[@]}" apply --server-side --force-conflicts \
  -f "https://github.com/cert-manager/cert-manager/releases/download/$CERT_MANAGER_VERSION/cert-manager.yaml" >/dev/null
"${KUBECTL[@]}" -n cert-manager rollout status deploy/cert-manager deploy/cert-manager-cainjector deploy/cert-manager-webhook --timeout 180s

# The webhook Deployment is ready before cainjector has given its
# configuration a CA bundle; until then the API server refuses Issuers.
probe='{"apiVersion":"cert-manager.io/v1","kind":"Issuer","metadata":{"name":"cert-manager-up-probe","namespace":"default"},"spec":{"selfSigned":{}}}'
for _ in $(seq 60); do
  if echo "$probe" | "${KUBECTL[@]}" apply --dry-run=server -f - >/dev/null 2>&1; then
    echo "cert-manager-up: ready"
    exit 0
  fi
  sleep 2
done
echo "cert-manager-up: the cert-manager webhook still refuses Issuers after 120s" >&2
exit 1
