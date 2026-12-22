# Mehrstufig: Go bauen, dann winziges statisches Image ohne Shell.
FROM golang:1.24-alpine AS build
WORKDIR /src
COPY go.mod ./
COPY main.go ./
COPY internal ./internal
RUN CGO_ENABLED=0 go build -trimpath -ldflags="-s -w" -o /bridge .

FROM scratch
# CA-Zertifikate fuer https-OpenCode-URLs (falls je noetig)
COPY --from=build /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/
COPY --from=build /bridge /bridge
# Im Container auf 0.0.0.0 lauschen; docker-compose publiziert den Port
# nur auf 127.0.0.1 des Hosts, Zugriff dann via Tailscale Serve.
ENV BRIDGE_HOST=0.0.0.0 BRIDGE_ALLOW_ANY_BIND=1 BRIDGE_DB=/data/bridge-queue.jsonl
USER 65534:65534
EXPOSE 8787
HEALTHCHECK --interval=30s --timeout=5s CMD ["/bridge", "healthcheck"]
ENTRYPOINT ["/bridge", "serve"]
