FROM --platform=$BUILDPLATFORM golang:1.24-bookworm AS builder

WORKDIR /src
COPY lajdnsma-go/go.mod ./
COPY lajdnsma-go/cmd ./cmd
COPY lajdnsma-go/internal ./internal
COPY version.txt ./

ARG TARGETOS
ARG TARGETARCH
ARG BUILD_BRANCH=main
ARG BUILD_COMMIT=
ARG BUILD_REPO=zhu748/lajdnsma

RUN version="$(sed -n 's/^version=//p' version.txt)" && test -n "$version" \
    && CGO_ENABLED=0 GOOS="${TARGETOS}" GOARCH="${TARGETARCH}" go build -trimpath \
        -ldflags "-s -w -X main.buildBranch=${BUILD_BRANCH} -X main.buildCommit=${BUILD_COMMIT} -X main.buildRepo=${BUILD_REPO} -X main.buildVersion=${version}" \
        -o /out/hajimi ./cmd/hajimi \
    && mkdir -p /out/settings/credentials

FROM debian:bookworm-slim

WORKDIR /app
COPY --from=builder /etc/ssl/certs/ca-certificates.crt /etc/ssl/certs/ca-certificates.crt
COPY --from=builder /out/hajimi /app/hajimi
COPY --from=builder --chown=1000:1000 /out/settings/ /data/settings/
USER 1000:1000

ENV PORT=7860
EXPOSE 7860
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --retries=3 CMD ["/app/hajimi", "-healthcheck"]
CMD ["/app/hajimi"]
