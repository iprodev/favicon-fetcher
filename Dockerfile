# syntax=docker/dockerfile:1

# The build always runs on the machine's own platform and Go cross-compiles.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine3.25 AS builder
ARG TARGETOS TARGETARCH VERSION=dev
WORKDIR /build

COPY go.mod go.sum ./
RUN go mod download

COPY . .
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build \
    -tags wasm2go,nodynamic -trimpath \
    -ldflags="-s -w -X main.Version=$VERSION" \
    -o favicon-server ./cmd/server

FROM alpine:3.25
RUN apk add --no-cache ca-certificates tzdata && \
    addgroup -g 1000 favicon && \
    adduser -D -u 1000 -G favicon favicon && \
    install -d -o favicon -g favicon /app /app/cache
WORKDIR /app
COPY --from=builder /build/favicon-server /app/favicon-server

USER favicon
EXPOSE 9090
HEALTHCHECK --interval=30s --timeout=3s --start-period=5s --retries=3 \
    CMD wget --quiet --tries=1 --spider http://localhost:9090/health || exit 1

ENTRYPOINT ["/app/favicon-server"]
CMD ["-addr", ":9090", "-cache-dir", "/app/cache"]
