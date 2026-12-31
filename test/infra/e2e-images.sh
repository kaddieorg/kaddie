#!/usr/bin/env bash
# Builds the images the agent-stack e2e tests need, loads them into the e2e
# kind cluster and prints the environment lines that point the tests at them
# (each as repository@sha256:digest, as the cluster's container runtime
# reports it, because the chart pins images by digest):
#
#   eval "$(bash test/infra/e2e-images.sh)"   # progress goes to stderr
#   make e2e FOCUS=Checkpoint5
#
# Images: kaddie-sessions, kaddie-store-fs, kaddie-tools, kaddie-agent,
# kaddie-git-adapter and kaddie-ui (build/Dockerfile through `make image`;
# kaddie-ui builds the SPA first), and the test-only mock LLM (test/e2e/mockllm/Dockerfile), mutating
# webhook (test/mocks/mutatingwebhook/Dockerfile), mock MCP server and HTTP API
# (test/mocks/mcp/Dockerfile) and recording proxy (test/e2e/capture).
# COMPONENTS narrows the set, for example COMPONENTS="kaddie-agent mockllm"
# after changing only the agent. NO_BUILD=1 skips the builds and loads what is
# already tagged. It also loads the third-party images the tests run with
# imagePullPolicy Never, when the node lacks them.
set -euo pipefail

CLUSTER="${KIND_CLUSTER:-kaddie-e2e}"
ROOT="$(cd "$(dirname "${BASH_SOURCE[0]}")/../.." && pwd)"
REPO="${IMAGE_REPO:-ghcr.io/kaddieorg}"
TAG="${IMAGE_TAG:-e2e}"
NODE="$CLUSTER-control-plane"
COMPONENTS="${COMPONENTS:-kaddie-sessions kaddie-store-fs kaddie-tools kaddie-agent kaddie-git-adapter kaddie-ui mockllm mockwebhook mockmcp capture}"

cd "$ROOT"
env_name() {
  case "$1" in
    kaddie-sessions) echo KADDIE_SESSIONS_IMAGE ;;
    kaddie-store-fs) echo KADDIE_STORE_FS_IMAGE ;;
    kaddie-tools) echo KADDIE_TOOLS_IMAGE ;;
    kaddie-agent) echo KADDIE_AGENT_IMAGE ;;
    kaddie-git-adapter) echo KADDIE_GIT_ADAPTER_IMAGE ;;
    kaddie-ui) echo KADDIE_UI_IMAGE ;;
    mockllm) echo KADDIE_MOCKLLM_IMAGE ;;
    mockwebhook) echo KADDIE_MOCKWEBHOOK_IMAGE ;;
    mockmcp) echo KADDIE_MOCKMCP_IMAGE ;;
    capture) echo KADDIE_CAPTURE_IMAGE ;;
  esac
}

# pin_digest gives repo:tag, as kind loaded it, the digest-form name the chart's
# repository@sha256 reference resolves to, and prints that digest. kind loads
# an image under its tag only, so a pod that names the digest with
# imagePullPolicy Never would otherwise find no image.
pin_digest() {
  local digest
  digest="$(docker exec "$NODE" ctr -n k8s.io images ls "name==$1:$TAG" 2>/dev/null | awk -v ref="$1:$TAG" '$1 == ref { print $3; exit }')"
  [ -n "$digest" ] || return 1
  docker exec "$NODE" ctr -n k8s.io images tag --force "$1:$TAG" "$1@$digest" >/dev/null
  echo "$digest"
}

for c in $COMPONENTS; do
  name="$c"
  [ "$c" = mockllm ] && name="kaddie-mockllm"
  [ "$c" = mockwebhook ] && name="kaddie-mockwebhook"
  [ "$c" = mockmcp ] && name="kaddie-mockmcp"
  [ "$c" = capture ] && name="kaddie-capture"
  if [ -z "${NO_BUILD:-}" ]; then
    echo "e2e-images: building $c" >&2
    if [ "$c" = mockllm ]; then
      docker build -q -f test/e2e/mockllm/Dockerfile -t "$REPO/$name:$TAG" . >&2
    elif [ "$c" = capture ]; then
      docker build -q -f test/e2e/capture/Dockerfile -t "$REPO/$name:$TAG" . >&2
    elif [ "$c" = mockwebhook ]; then
      docker build -q -f test/mocks/mutatingwebhook/Dockerfile -t "$REPO/$name:$TAG" . >&2
    elif [ "$c" = mockmcp ]; then
      docker build -q -f test/mocks/mcp/Dockerfile -t "$REPO/$name:$TAG" . >&2
    elif [ "$c" = kaddie-agent ]; then
      # The e2e agent also carries the inverted prompt set of HT37, which only
      # this tag compiles in; the HT37 test selects it in the agent ConfigMap.
      make image COMPONENT="$c" IMAGE_REPO="$REPO" IMAGE_TAG="$TAG" GO_TAGS=adversarialprompts >&2
    else
      make image COMPONENT="$c" IMAGE_REPO="$REPO" IMAGE_TAG="$TAG" >&2
    fi
  fi
  echo "e2e-images: loading $name into $CLUSTER" >&2
  kind load docker-image "$REPO/$name:$TAG" --name "$CLUSTER" >&2
  digest="$(pin_digest "$REPO/$name")" || true
  [ -n "$digest" ] || { echo "e2e-images: $NODE has no loaded image $REPO/$name:$TAG" >&2; exit 1; }
  echo "export $(env_name "$c")=$REPO/$name@$digest"
done

# Docker's containerd image store keeps every platform of a pulled image, which
# `kind load` can't import, so the fallback sends the node's platform alone.
platform="linux/$(docker exec "$NODE" uname -m | sed 's/x86_64/amd64/; s/aarch64/arm64/')"
load_pulled() {
  kind load docker-image "$1" --name "$CLUSTER" >&2 ||
    docker save --platform "$platform" "$1" | docker exec -i "$NODE" ctr -n k8s.io images import --platform "$platform" - >&2
}
for image in busybox:1.36 prom/prometheus:v3.5.0; do
  docker exec "$NODE" ctr -n k8s.io images ls -q | grep -q "/$image\$" && continue
  echo "e2e-images: loading $image into $CLUSTER" >&2
  docker pull -q --platform "$platform" "$image" >&2
  load_pulled "$image"
done

# Gitea is pinned by digest in its manifest, as docker.io/<repo>:<tag>@<digest>.
# The kubelet looks such an image up by its digest, a name the load drops.
gitea="$(sed -n 's/^ *image: *//p' test/infra/gitea/gitea.yaml)"
gitea_tag="${gitea%@*}"
gitea_pinned="${gitea_tag%:*}@${gitea#*@}"
if ! docker exec "$NODE" ctr -n k8s.io images ls -q | grep -qxF "$gitea_pinned"; then
  echo "e2e-images: loading $gitea into $CLUSTER" >&2
  docker pull -q --platform "$platform" "$gitea_pinned" >&2
  docker tag "$gitea_pinned" "$gitea_tag"
  load_pulled "$gitea_tag"
  docker exec "$NODE" ctr -n k8s.io images tag --force "$gitea_tag" "$gitea_pinned" >/dev/null
fi
