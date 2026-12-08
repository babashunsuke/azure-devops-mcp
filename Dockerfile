# syntax=docker/dockerfile:1

# ---------------------------------------------------------------------------
# Build stage
# ---------------------------------------------------------------------------
FROM golang:1.26-alpine AS build

ARG VERSION=dev
ARG TARGETOS=linux
ARG TARGETARCH

WORKDIR /src

# Dependencies first for better layer caching.
COPY go.mod go.sum ./
RUN go mod download

COPY . .

# Static binary: no cgo, no libc dependency, works on amd64 and arm64.
RUN CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" \
    -o /out/azure-devops-mcp ./cmd/azure-devops-mcp

# ---------------------------------------------------------------------------
# Runtime stage
# ---------------------------------------------------------------------------
FROM gcr.io/distroless/static-debian12:nonroot AS runtime

# distroless:nonroot runs as uid 65532 with no shell and no package manager.
COPY --from=build /out/azure-devops-mcp /usr/local/bin/azure-devops-mcp
# Optional configuration file (mounted or copied in deployments).
COPY --from=build /src/configs/config.example.yaml /etc/azure-devops-mcp/config.example.yaml

USER nonroot:nonroot

ENV MCP_TRANSPORT=http \
    MCP_LISTEN_ADDRESS=0.0.0.0:8080 \
    MCP_ENDPOINT=/mcp \
    LOG_FORMAT=json

EXPOSE 8080

ENTRYPOINT ["/usr/local/bin/azure-devops-mcp"]
