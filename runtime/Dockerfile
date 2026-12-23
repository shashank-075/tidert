FROM golang:1.27-bookworm AS builder
RUN apt-get update && apt-get install -y --no-install-recommends gcc g++ && rm -rf /var/lib/apt/lists/*
# Built from the repository root: the daemon also needs the harness module beside the runtime.
WORKDIR /src/runtime
COPY runtime/go.mod runtime/go.sum ./
RUN go mod download
COPY runtime/ ./
COPY harness/ ../harness/
ENV CGO_ENABLED=1
ARG BUILD_JOBS=4
# The embeddings worker loads ONNX Runtime from its own folder: tool search ranks by meaning with it.
RUN scripts/fetch-onnxruntime.sh linux "$(go env GOARCH)" /out
RUN set -e; for c in tided tide-worker tide-worker-llm tide-background; do \
      if [ -f cmd/$c/go.mod ]; then go build -C cmd/$c -p "$BUILD_JOBS" -trimpath -tags treesitter -ldflags "-s -w" -o /out/$c .; \
      else go build -p "$BUILD_JOBS" -trimpath -tags treesitter -ldflags "-s -w" -o /out/$c ./cmd/$c; fi; \
    done; \
    go build -p "$BUILD_JOBS" -trimpath -tags "treesitter onnx" -ldflags "-s -w" -o /out/tide-worker-embeddings ./cmd/tide-worker-embeddings
RUN scripts/build-channels.sh /out/channels -p "$BUILD_JOBS"
COPY LICENSE LICENSE_EE.md LICENSING.md NOTICE /out/
COPY gateway/scripts/third-party-licenses.sh /tmp/
RUN bash /tmp/third-party-licenses.sh /out/THIRD_PARTY_LICENSES.txt cmd/tided:.:treesitter .:./cmd/tide-worker:treesitter \
      .:./cmd/tide-worker-llm:treesitter .:./cmd/tide-background:treesitter .:./cmd/tide-worker-embeddings:treesitter,onnx

FROM debian:bookworm-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates tini curl git \
 && rm -rf /var/lib/apt/lists/* \
 && useradd --system --uid 1001 --home /data --shell /usr/sbin/nologin tide \
 && mkdir -p /data /opt/tide && chown tide:tide /data
COPY --from=builder /out/ /opt/tide/
USER tide
WORKDIR /data
ENV HOME=/data TIDE_SERVER__HOST=0.0.0.0 TIDE_SERVER__PORT=8000
EXPOSE 8000
ENTRYPOINT ["/usr/bin/tini", "--"]
CMD ["/opt/tide/tided", "run"]
