# npm packages the admin dashboard embeds; they are platform-independent
FROM --platform=$BUILDPLATFORM node:26-alpine AS web
WORKDIR /web
COPY admin/package.json admin/package-lock.json ./
RUN npm ci --ignore-scripts --no-audit --no-fund

FROM golang:1.27-alpine3.24 AS builder

# Install git + SSL ca certificates.
# Git is required for fetching the dependencies.
# Ca-certificates is required to call HTTPS endpoints.
RUN apk update && apk add --no-cache git ca-certificates tzdata alpine-sdk bash && update-ca-certificates

# Create appuser
RUN adduser -D -g '' appuser
WORKDIR /app

# Copy go mod and sum files and download dependencies
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download

# Copy source code
COPY api/tumdev/campus_backend.swagger.json ./swagger/swagger.json
COPY . .
COPY --from=web /web/node_modules/maplibre-gl ./admin/node_modules/maplibre-gl

# bundle version into binary if specified in build-args, dev otherwise.
ARG version=dev
# set by buildx, so local builds (e.g. on arm64 Macs) are native instead of emulated
ARG TARGETOS=linux
ARG TARGETARCH=amd64
# Compile statically. The cache mounts keep rebuilds fast, e.g. for `docker compose up --watch`
RUN --mount=type=cache,target=/go/pkg/mod \
    --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=${TARGETOS} GOARCH=${TARGETARCH} go build -ldflags "-w -extldflags '-static' -X main.Version=${version}" -o /backend main.go
RUN chmod +x /backend

FROM alpine:latest
COPY --from=builder /backend /backend

# Import from builder - needed for running
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=builder /etc/passwd /etc/passwd
COPY --from=builder /usr/share/zoneinfo /usr/share/zoneinfo

# make sure that /Storage is mounted with the correct access permissions even in docker-compose
RUN mkdir /Storage
RUN chown appuser /Storage
VOLUME /Storage

# Use an unprivileged user
USER appuser

# metadata
EXPOSE 50051
HEALTHCHECK  --interval=5s --timeout=3s \
  CMD wget --no-verbose --tries=1 --spider http://localhost:50051/health

# Run the main binary
CMD ["/backend"]
