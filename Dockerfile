# syntax=docker/dockerfile:1.7

FROM --platform=$BUILDPLATFORM golang:1.26.12-bookworm AS build

ARG TARGETOS
ARG TARGETARCH

WORKDIR /src

RUN apt-get update \
    && apt-get install -y --no-install-recommends ca-certificates curl xz-utils \
    && rm -rf /var/lib/apt/lists/*

COPY go.mod go.sum ./
RUN go mod download

COPY . .

RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) asset="7z2606-linux-x64.tar.xz"; digest="2b539cf067b2ad48e1baa5093dbaa8818b73542d1222a0ffde9dc5f2922ea62e" ;; \
      arm64) asset="7z2606-linux-arm64.tar.xz"; digest="edcc408aacce77da5223728f2eceb5e9f6dc713b8a9df934ad21e2a7f7560627" ;; \
      *) echo "unsupported architecture: $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    curl -fsSL --retry 3 -o "/tmp/$asset" "https://github.com/ip7z/7zip/releases/download/26.06/$asset"; \
    echo "$digest  /tmp/$asset" | sha256sum -c -; \
    mkdir -p /tmp/7zip /out/etc/ssl/certs /out/licenses /out/data /out/state; \
    install -d -m 1777 /out/tmp; \
    tar -xJf "/tmp/$asset" -C /tmp/7zip; \
    install -m 0755 /tmp/7zip/7zzs /out/7zz; \
    install -m 0644 /tmp/7zip/License.txt /out/licenses/7-Zip.txt; \
    install -m 0644 /src/LICENSE /out/licenses/GoFile-LICENSE.txt; \
    install -m 0644 /src/THIRD_PARTY_NOTICES.md /out/licenses/THIRD_PARTY_NOTICES.md; \
    cp /etc/ssl/certs/ca-certificates.crt /out/etc/ssl/certs/ca-certificates.crt; \
    CGO_ENABLED=0 GOOS="$TARGETOS" GOARCH="$TARGETARCH" go build -trimpath -ldflags='-s -w' -o /out/gofile ./cmd/gofile

FROM scratch

LABEL org.opencontainers.image.source="https://github.com/MOCBear/Gofile"
LABEL org.opencontainers.image.title="GoFile"
LABEL org.opencontainers.image.description="Browser-based local file and MySQL workspace"
LABEL org.opencontainers.image.licenses="BUSL-1.1"

COPY --from=build /out/ /

ENV HOME=/state
ENV SSL_CERT_FILE=/etc/ssl/certs/ca-certificates.crt
ENV XDG_CACHE_HOME=/state/cache

EXPOSE 8080
VOLUME ["/data", "/state"]

ENTRYPOINT ["/gofile", "-addr", "0.0.0.0:8080", "-root", "/data", "-sevenzip", "/7zz", "-settings", "/state/settings.json", "-download-cache", "/state/downloads"]
