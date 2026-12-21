# syntax=docker/dockerfile:1
# The e2e mock MCP server and mock HTTP API: a test-only image, apart from build/Dockerfile.
#   docker build -f test/mocks/mcp/Dockerfile -t ghcr.io/kaddieorg/kaddie-mockmcp:e2e .
ARG GO_VERSION=1.27

FROM golang:${GO_VERSION} AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY test/mocks/mcp ./test/mocks/mcp
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 go build -trimpath -o /out/mock-mcp ./test/mocks/mcp/cmd/mock-mcp

FROM gcr.io/distroless/static:nonroot
COPY --from=build /out/mock-mcp /mock-mcp
USER 65532:65532
EXPOSE 8080 8081
ENTRYPOINT ["/mock-mcp"]
