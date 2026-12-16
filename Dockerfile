# SPDX-License-Identifier: AGPL-3.0-only
#
# The image of the relay (ADR-0013 §1): one binary, with the admin screen in it. The binaries are built on the
# machine's own platform, so that no other one is emulated.
#
#   docker buildx build --platform linux/amd64,linux/arm64 --build-arg VERSION=1.2.3 -t relay .

FROM --platform=$BUILDPLATFORM oven/bun:1.3.11-alpine@sha256:7ed9f74c326d1c260abe247ac423ccbf5ac92af62bb442d515d1f92f21e8ea9b AS web
WORKDIR /src/web
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile
COPY web/ ./
RUN bun run build

FROM --platform=$BUILDPLATFORM golang:1.27.5-alpine@sha256:116c17d8c68fa18fe4d06e6701246279c4640780f2b45d91282fa33b3bc8e3b1 AS build
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY . .
COPY --from=web /src/web/dist web/dist
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH go build -trimpath \
    -ldflags "-s -w -X github.com/mycroblog/relay/internal/platform/process.Version=$VERSION" -o /relay ./cmd/relay
# The directory of a SQLite database, owned by the user that the relay runs as: a new volume takes it over.
RUN mkdir /data

FROM gcr.io/distroless/static-debian12:nonroot@sha256:afa5c872c891853ca7fcf1f12c3edb23f7eeef36189728842dd51042ff57f7ab
ARG VERSION=dev
LABEL org.opencontainers.image.source="https://github.com/mycroblog/relay" \
      org.opencontainers.image.description="An ActivityPub relay" \
      org.opencontainers.image.licenses="AGPL-3.0-only" \
      org.opencontainers.image.version="$VERSION"
COPY --from=build /relay /usr/local/bin/relay
COPY --from=build --chown=65532:65532 /data /data
COPY LICENSE /usr/share/doc/relay/LICENSE
EXPOSE 8080
ENTRYPOINT ["/usr/local/bin/relay"]
CMD ["serve"]
