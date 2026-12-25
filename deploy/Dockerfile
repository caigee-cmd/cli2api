# ---- frontend ----
FROM --platform=$BUILDPLATFORM node:22-alpine AS frontend
WORKDIR /web
COPY frontend/package.json frontend/package-lock.json ./
RUN npm ci --cache /tmp/npm-cache
COPY frontend/ ./
RUN npm run build

# ---- go control plane ----
FROM --platform=$BUILDPLATFORM golang:1.26.12-alpine AS build
ARG APP_VERSION=dev
ARG APP_COMMIT=unknown
ARG APP_BUILD_TIME=unknown
ARG TARGETOS
ARG TARGETARCH
ARG GOPROXY=https://proxy.golang.org,direct
ENV GOPROXY=${GOPROXY}
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=frontend /web/dist/ ./internal/webui/static/
RUN case "${APP_BUILD_TIME}" in ""|unknown) APP_BUILD_TIME="$(date -u +%Y-%m-%dT%H:%M:%SZ)" ;; esac; \
  CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" go build -trimpath -ldflags "-s -w -X github.com/caigee-cmd/cli2api/internal/buildinfo.Version=${APP_VERSION} -X github.com/caigee-cmd/cli2api/internal/buildinfo.Commit=${APP_COMMIT} -X github.com/caigee-cmd/cli2api/internal/buildinfo.BuildTime=${APP_BUILD_TIME}" -o /out/qoder-api-proxy ./cmd/server \
  && CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" go build -trimpath -ldflags "-s -w -X github.com/caigee-cmd/cli2api/internal/buildinfo.Version=${APP_VERSION} -X github.com/caigee-cmd/cli2api/internal/buildinfo.Commit=${APP_COMMIT} -X github.com/caigee-cmd/cli2api/internal/buildinfo.BuildTime=${APP_BUILD_TIME}" -o /out/cli2api-updater ./cmd/updater

# ---- extract only the pinned CLI JS bundles (drop npm package trees from runtime) ----
FROM node:22-alpine AS qoder-cli
RUN npm install -g @qoder-ai/qodercli@1.1.32 @qodercn-ai/qoderclicn@1.1.32 \
  && mkdir -p /opt/cli \
  && cp /usr/local/lib/node_modules/@qoder-ai/qodercli/bundle/qodercli.js /opt/cli/qodercli.js \
  && cp /usr/local/lib/node_modules/@qodercn-ai/qoderclicn/bundle/qoderclicn.js /opt/cli/qoderclicn.js \
  && test -s /opt/cli/qodercli.js \
  && test -s /opt/cli/qoderclicn.js

# ---- worker npm deps only (undici); keep npm out of the final image ----
FROM node:22-alpine AS worker-deps
WORKDIR /worker
COPY worker/package.json worker/package-lock.json ./
RUN npm ci --omit=dev --cache /tmp/npm-cache \
  && npm cache clean --force \
  && rm -rf /tmp/npm-cache /root/.npm \
  && test -d /worker/node_modules/undici

# ---- runtime: alpine + node binary (no npm/corepack layers) ----
FROM alpine:3.22
RUN apk add --no-cache ca-certificates curl tini tzdata libstdc++ \
  && rm -rf /var/cache/apk/*
COPY --from=node:22-alpine /usr/local/bin/node /usr/local/bin/node
WORKDIR /app
COPY --from=build /out/qoder-api-proxy /app/qoder-api-proxy
COPY --from=build /out/cli2api-updater /app/cli2api-updater
COPY --from=qoder-cli /opt/cli/qodercli.js /opt/qodercli.js
COPY --from=qoder-cli /opt/cli/qoderclicn.js /opt/qoderclicn.js
COPY worker/package.json worker/package-lock.json /app/worker/
COPY --from=worker-deps /worker/node_modules /app/worker/node_modules
COPY worker/src /app/worker
COPY worker/NOTICE /app/worker/NOTICE
COPY worker/last-plain.sample.json /app/worker/last-plain.sample.json
RUN test -x /usr/local/bin/node \
  && test -f /app/worker/daemon.mjs \
  && test -f /app/worker/compat.mjs \
  && test -d /app/worker/node_modules/undici \
  && test -s /opt/qodercli.js \
  && test -s /opt/qoderclicn.js \
  && test ! -e /usr/local/bin/npm \
  && test ! -e /usr/local/bin/npx \
  && test ! -e /usr/local/bin/yarn
RUN mkdir -p /data && chmod 700 /data
ENV TZ=Asia/Shanghai \
    HOST=0.0.0.0 \
    PORT=3010 \
    QODER_DATA_DIR=/data \
    QODER_RUNTIME_DIR=/run/cli2api \
    QODER_NODE_BINARY=/usr/local/bin/node \
    QODER_WORKER_DAEMON=/app/worker/daemon.mjs \
    QODERCLI_JS=/opt/qodercli.js \
    QODERCNCLI_JS=/opt/qoderclicn.js \
    PLAIN_TEMPLATE_PATH=/app/worker/last-plain.sample.json \
    QODER_WORKER_BASE_PORT=32100
EXPOSE 3010
HEALTHCHECK --interval=30s --timeout=3s --start-period=15s --retries=3 \
  CMD curl -fsS http://127.0.0.1:3010/health >/dev/null || exit 1
ENTRYPOINT ["/sbin/tini","--"]
CMD ["/app/qoder-api-proxy"]
