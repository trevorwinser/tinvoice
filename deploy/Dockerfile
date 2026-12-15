# syntax=docker/dockerfile:1
#
# tinvoice container image (design §13).
# Build from the repository root:
#   docker build -f deploy/Dockerfile --build-arg VERSION=0.1.0 -t tinvoice .

# Build stage runs on the build machine's own platform and cross-compiles:
# the binary is pure Go (no CGO), so arm64 images need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN --mount=type=cache,target=/go/pkg/mod go mod download
COPY . .
ARG TARGETOS TARGETARCH
ARG VERSION=dev
RUN --mount=type=cache,target=/go/pkg/mod --mount=type=cache,target=/root/.cache/go-build \
    CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=${VERSION}" -o /out/tinvoice ./cmd/tinvoice
# An empty /data owned by the app user: Docker copies this ownership into a
# fresh named volume. (On TrueNAS the dataset's own ownership applies.)
RUN mkdir -p /out/data

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/tinvoice /tinvoice
COPY --from=build --chown=568:568 /out/data /data
# 568:568 is TrueNAS SCALE's built-in "apps" user and group.
USER 568:568
ENV TINVOICE_ADDR=:8080 \
    TINVOICE_DATA_DIR=/data
VOLUME /data
EXPOSE 8080
# --start-interval (Docker 25+) probes every 2s while starting, so the app
# reports healthy within seconds instead of after the first 30s interval.
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s --start-interval=2s --retries=3 \
    CMD ["/tinvoice", "healthcheck"]
ENTRYPOINT ["/tinvoice"]
CMD ["serve"]
