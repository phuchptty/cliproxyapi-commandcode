ARG PLUGIN_VERSION=0.1.0
FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/
ARG PLUGIN_VERSION
RUN CGO_ENABLED=1 go test ./... && CGO_ENABLED=1 go build -ldflags="-X main.buildVersion=${PLUGIN_VERSION}" -trimpath -buildmode=c-shared -o /out/commandcode.so ./cmd/commandcode

FROM node:24-bookworm-slim AS commandcode
RUN npm install --prefix /opt/commandcode --ignore-scripts --no-audit --no-fund command-code@1.93.3

FROM eceasy/cli-proxy-api:v8.1.4 AS cpa-with-cli
COPY --from=commandcode /usr/local/bin/node /usr/local/bin/node
COPY --from=commandcode /opt/commandcode /opt/commandcode
RUN node /opt/commandcode/node_modules/command-code/dist/index.mjs --version

FROM scratch AS plugin
COPY --from=builder /out/commandcode.so /commandcode.so
