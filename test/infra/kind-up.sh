#!/usr/bin/env bash
# Creates the e2e kind cluster with audit logging, a mock OIDC issuer the
# kube-apiserver trusts, cert-manager and two of Flux's controllers
# (implementation plan T0.2, T0.3, T6.13).
#
#   kind-up.sh <1.28|latest> [cluster-name]
#
# Writes test/infra/.generated/<cluster>/oidc.json, which the e2e tests read
# to mint tokens. Works under Git Bash on Windows and bash on Linux.
set -euo pipefail

K8S="${1:-1.28}"
CLUSTER="${2:-kaddie-e2e}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
INFRA="$ROOT/test/infra"
GEN="$INFRA/.generated/$CLUSTER"

case "$K8S" in
  # cert-manager v1.20 and later declare CRD selectableFields, which 1.28
  # rejects, so 1.28 gets the last release without them.
  1.28) TEMPLATE="$INFRA/kind-1.28.yaml"; CERT_MANAGER_VERSION=v1.19.6 ;;
  latest) TEMPLATE="$INFRA/kind-latest.yaml"; CERT_MANAGER_VERSION=v1.21.3 ;;
  *) echo "kind-up: K8S must be 1.28 or latest, got '$K8S'" >&2; exit 2 ;;
esac

# Docker Desktop on Windows wants C:/... paths in bind mounts.
hostpath() { if command -v cygpath >/dev/null 2>&1; then cygpath -m "$1"; else echo "$1"; fi; }

if kind get clusters 2>/dev/null | grep -qx "$CLUSTER"; then
  echo "kind-up: cluster $CLUSTER already exists; run kind-down first to recreate it" >&2
  exit 0
fi

rm -rf "$GEN" && mkdir -p "$GEN/image"
echo "kind-up: generating issuer certificates"
go run "$ROOT/test/mocks/oidc/cmd/certgen" -out "$GEN"
# The deploy policy plus the extra rules the tests need (audit-policy-tail.yaml).
cat "$ROOT/deploy/audit/policy.yaml" "$INFRA/audit-policy-tail.yaml" > "$GEN/audit-policy.yaml"
CA_PEM="$(sed 's/^/        /' "$GEN/ca.crt")"
export CA_PEM
awk -v ca="$CA_PEM" '{ if ($0 == "${CA_PEM}") print ca; else print }' "$INFRA/auth-config.yaml" > "$GEN/auth-config.yaml"
GEN_DIR="$(hostpath "$GEN")"
sed "s#\${GEN_DIR}#$GEN_DIR#g" "$TEMPLATE" > "$GEN/kind.yaml"

echo "kind-up: creating cluster $CLUSTER ($K8S)"
kind create cluster --name "$CLUSTER" --config "$(hostpath "$GEN/kind.yaml")" --wait 120s

bash "$INFRA/issuer-up.sh" "$CLUSTER"
CERT_MANAGER_VERSION="$CERT_MANAGER_VERSION" bash "$INFRA/cert-manager-up.sh" "$CLUSTER"
bash "$INFRA/flux-up.sh" "$CLUSTER"
echo "kind-up: ready. kubectl context kind-$CLUSTER"
