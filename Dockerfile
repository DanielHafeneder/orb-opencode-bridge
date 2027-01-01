# Multi-stage: build Go, then a tiny static image without a shell.
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY main.go ./
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /bridge .
# Prepare the queue directory with restrictive permissions. A fresh
# named Docker volume adopts ownership/permissions from this image
# directory on first start, so UID 65534 can create the queue file
# without root and without open permissions (0700, owner only).
RUN mkdir -p /data && chown 65534:65534 /data && chmod 0700 /data

FROM scratch
COPY --from=build --chown=65534:65534 /data /data
# CA certificates for https OpenCode URLs (if ever needed)
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /bridge /bridge
# Loopback only: Compose uses host networking, the bridge listens on
# 127.0.0.1:8787 on the host and reaches OpenCode at 127.0.0.1:4096.
# Tailnet access only via Tailscale Serve (external 443), no Funnel.
ENV BRIDGE_HOST=127.0.0.1 BRIDGE_PORT=8787 BRIDGE_DB=/data/bridge-queue.jsonl
USER 65534:65534
EXPOSE 8787
HEALTHCHECK --interval=30s --timeout=5s CMD ["/bridge", "healthcheck"]
ENTRYPOINT ["/bridge", "serve"]
