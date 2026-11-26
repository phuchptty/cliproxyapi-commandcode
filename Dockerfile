ARG PLUGIN_VERSION=0.1.0
FROM golang:1.26-bookworm AS builder
WORKDIR /src
COPY go.mod ./
COPY cmd/ ./cmd/
COPY internal/ ./internal/
ARG PLUGIN_VERSION
RUN CGO_ENABLED=1 go test ./... && CGO_ENABLED=1 go build -ldflags="-X main.buildVersion=${PLUGIN_VERSION}" -trimpath -buildmode=c-shared -o /out/commandcode.so ./cmd/commandcode

FROM scratch AS plugin
COPY --from=builder /out/commandcode.so /commandcode.so
