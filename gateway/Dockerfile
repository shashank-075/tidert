FROM golang:1.27-bookworm AS builder
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG TARGETOS=linux
ARG TARGETARCH
RUN CGO_ENABLED=1 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/gateway ./cmd/gateway \
 && CGO_ENABLED=1 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags="-s -w" -o /out/gateway-modal ./cmd/gateway-modal
RUN mkdir -p /out/licenses && cp LICENSE /out/licenses/ \
 && if [ -f ee/LICENSE ]; then cp ee/LICENSE /out/licenses/LICENSE_EE; fi \
 && bash scripts/third-party-licenses.sh /out/licenses/THIRD_PARTY_LICENSES.txt .:./cmd/gateway .:./cmd/gateway-modal

FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tini curl \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 1001 --home /data --shell /usr/sbin/nologin gateway \
 && mkdir -p /data && chown gateway:gateway /data
COPY --from=builder /out/gateway /out/gateway-modal /usr/local/bin/
COPY --from=builder /out/licenses /usr/share/licenses/tidert
USER gateway
WORKDIR /data
ENV TIDE_GATEWAY_ADDR=:8002
EXPOSE 8002
HEALTHCHECK --interval=10s --timeout=3s --start-period=20s --retries=3 CMD curl -fs http://127.0.0.1:8002/healthz || exit 1
ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["gateway"]
