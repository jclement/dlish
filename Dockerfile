# syntax=docker/dockerfile:1
# The dlish image: one static binary, plus the programs it runs. Everything downloaded here is
# pinned by checksum. dlish updates yt-dlp by itself afterwards; this version is the floor that it
# never goes below. Deno and ffmpeg change only with the image.

# Both build stages run on the builder's own architecture. Go cross-compiles, which is faster than
# emulation and avoids its crashes.
FROM --platform=$BUILDPLATFORM oven/bun:1.5.0-slim AS web
WORKDIR /src/web
COPY web/package.json web/bun.lock ./
RUN bun install --frozen-lockfile
COPY web/ ./
RUN bun run --bun build

FROM --platform=$BUILDPLATFORM golang:1.27.5-trixie AS server
WORKDIR /src
COPY go.mod go.sum ./
RUN go mod download
COPY main.go ./
COPY internal/ internal/
COPY web/*.go web/
COPY web/dist-missing/ web/dist-missing/
COPY --from=web /src/web/dist/ web/dist/
ARG TARGETOS TARGETARCH VERSION=dev
RUN CGO_ENABLED=0 GOOS=$TARGETOS GOARCH=$TARGETARCH \
    go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o /out/dlish .

FROM debian:trixie-slim AS tools
RUN apt-get update && apt-get install -y --no-install-recommends ca-certificates curl unzip
ARG TARGETARCH
ARG YTDLP_VERSION=2026.12.22.232701
ARG YTDLP_SHA256_AMD64=2cad0565c31d5c92009d02b41aea9f43d87c29cd150378fffeae6a35b4c70a6e
ARG YTDLP_SHA256_ARM64=d1ad8830d139e4a56c34b7b2705721960b63123c3ec8240897bf74839b533af2
ARG DENO_VERSION=2.9.10
ARG DENO_SHA256_AMD64=8ce63c0f2940d01c56d01c24669876398f2308ace98791f0648e882e09cb2b63
ARG DENO_SHA256_ARM64=1bd35139f9c0834e9b79d251584109cbe645954262f6378de313dae527d98e2c
RUN set -eu; \
    case "$TARGETARCH" in \
      amd64) ytdlp=yt-dlp_linux; ytdlp_sum=$YTDLP_SHA256_AMD64; deno=x86_64; deno_sum=$DENO_SHA256_AMD64 ;; \
      arm64) ytdlp=yt-dlp_linux_aarch64; ytdlp_sum=$YTDLP_SHA256_ARM64; deno=aarch64; deno_sum=$DENO_SHA256_ARM64 ;; \
      *) echo "dlish has no image for $TARGETARCH" >&2; exit 1 ;; \
    esac; \
    cd /tmp; \
    curl -fsSL -o yt-dlp.zip "https://github.com/yt-dlp/yt-dlp-nightly-builds/releases/download/$YTDLP_VERSION/$ytdlp.zip"; \
    curl -fsSL -o deno.zip "https://github.com/denoland/deno/releases/download/v$DENO_VERSION/deno-$deno-unknown-linux-gnu.zip"; \
    echo "$ytdlp_sum  yt-dlp.zip" | sha256sum -c -; \
    echo "$deno_sum  deno.zip" | sha256sum -c -; \
    mkdir -p /out/opt/yt-dlp /out/usr/local/bin; \
    unzip -q yt-dlp.zip -d /out/opt/yt-dlp; \
    unzip -q deno.zip -d /out/usr/local/bin; \
    chmod 755 "/out/opt/yt-dlp/$ytdlp" /out/usr/local/bin/deno; \
    ln -s "/opt/yt-dlp/$ytdlp" /out/usr/local/bin/yt-dlp

FROM debian:trixie-slim
RUN apt-get update \
 && apt-get install -y --no-install-recommends ca-certificates curl ffmpeg tini tzdata \
 && rm -rf /var/lib/apt/lists/* \
 && install -d -o 1000 -g 1000 /config /media
COPY --from=tools /out/ /
COPY --from=server /out/dlish /usr/local/bin/dlish
# Any user works as long as it can write to /config and /media. Set it with `user:` in Compose.
USER 1000:1000
VOLUME ["/config", "/media"]
EXPOSE 8425
HEALTHCHECK --interval=30s --timeout=5s --start-period=30s \
  CMD ["curl", "-fsS", "-o", "/dev/null", "http://127.0.0.1:8425/api/v1/health"]
# tini reaps what yt-dlp and ffmpeg leave behind.
ENTRYPOINT ["tini", "--", "dlish"]
CMD ["serve"]
