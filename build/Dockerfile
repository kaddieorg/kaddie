# syntax=docker/dockerfile:1
# Builds any cmd/ binary into a distroless static image:
#   docker build -f build/Dockerfile --build-arg COMPONENT=kaddie-sessions .
ARG GO_VERSION=1.27

# The build stage runs on the builder's platform and cross-compiles for the
# target, so a multi-arch build (--platform linux/amd64,linux/arm64) needs no
# emulation. BuildKit sets TARGETOS and TARGETARCH.
FROM --platform=$BUILDPLATFORM golang:${GO_VERSION} AS build
ARG TARGETOS
ARG TARGETARCH
ARG COMPONENT
ARG VERSION=dev
ARG COMMIT=unknown
# GO_TAGS is empty in every release build. Only the e2e agent image sets it
# (adversarialprompts, HT37).
ARG GO_TAGS=
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY cmd ./cmd
COPY pkg ./pkg
COPY prompts ./prompts
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    test -d "cmd/${COMPONENT}" \
    && CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" go build -trimpath ${GO_TAGS:+-tags "${GO_TAGS}"} \
      -ldflags "-X github.com/kaddieorg/kaddie/pkg/version.Version=${VERSION} -X github.com/kaddieorg/kaddie/pkg/version.Commit=${COMMIT}" \
      -o /out/component "./cmd/${COMPONENT}"

FROM gcr.io/distroless/static:nonroot
LABEL org.opencontainers.image.licenses="Apache-2.0" \
      org.opencontainers.image.source="https://github.com/kaddieorg/kaddie"
COPY --from=build /out/component /component
USER 65532:65532
ENTRYPOINT ["/component"]
