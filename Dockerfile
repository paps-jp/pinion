# SPDX-License-Identifier: MIT OR Apache-2.0
# syntax=docker/dockerfile:1

# The build stage runs on the build machine and cross-compiles, so multi-arch
# images need no emulation.
FROM --platform=$BUILDPLATFORM golang:1.27-alpine AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
ARG VERSION=v1.0.0-rc.18
ARG COMMIT=unknown
ARG TARGETOS
ARG TARGETARCH
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
      -ldflags "-s -w -X github.com/paps-jp/pinion/internal/version.Version=${VERSION} -X github.com/paps-jp/pinion/internal/version.Commit=${COMMIT}" \
      -o /out/pinion ./cmd/pinion \
 && cd plugins/search-text \
 && CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath -ldflags "-s -w" -o /out/pinion-search-text . \
 && mkdir -p /out/plugins/search-text /out/data /out/config \
 && cp pinion-plugin.yaml extract/cid/LICENSE-Adobe-cmap-resources.md /out/plugins/search-text/

FROM gcr.io/distroless/static-debian12:nonroot
COPY --from=build /out/pinion /usr/bin/pinion
# The bundled text search plugin (it indexes nothing until text search is
# enabled for a bucket; PINION_BUNDLED_PLUGINS=off does not load it).
COPY --from=build /out/pinion-search-text /usr/bin/pinion-search-text
COPY --from=build /out/plugins /usr/lib/pinion/plugins
ENV PINION_BUNDLED_PLUGINS_DIR=/usr/lib/pinion/plugins
COPY --from=build --chown=65532:65532 /out/data /data
COPY --from=build --chown=65532:65532 /out/config /home/nonroot/.pinion
ENV PINION_CONFIG_DIR=/home/nonroot/.pinion
VOLUME ["/data"]
EXPOSE 9000 9001
# The server points the "local" alias at itself (scheme, port and address), so
# the check follows TLS and --address. It only asks this container's own
# server, hence --insecure.
HEALTHCHECK --interval=5s --timeout=3s --start-period=2s \
  CMD ["/usr/bin/pinion", "--insecure", "wait", "--timeout", "2s", "local"]
# Same shape as the MinIO image: `docker run ... server /data`.
ENTRYPOINT ["/usr/bin/pinion"]
CMD ["server", "/data"]
