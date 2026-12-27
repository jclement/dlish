#!/usr/bin/env bash
# guard-image.sh <image>: runs the TestGuard tests inside an image. They prove, with the image's own
# yt-dlp and ffmpeg, that a hostile page cannot reach the local network and that finished files hold
# no cookies. Everything they contact is on loopback. Needs docker.
set -euo pipefail
image=$1
root=$(cd "$(dirname "$0")/.." && pwd)
go=$(sed -n 's/^FROM .* \(golang:[^ ]*\) AS server$/\1/p' "$root/Dockerfile")
out=$(mktemp -d)
trap 'rm -rf "$out"' EXIT
docker run --rm --user "$(id -u):$(id -g)" -e HOME=/tmp -e CGO_ENABLED=0 -v "$root:/src:ro" -v "$out:/out" -w /src \
  "$go" go test -c -tags live -o /out/guard.test ./internal/ytdlp
docker run --rm --user "$(id -u):$(id -g)" --network none --read-only --tmpfs /tmp:exec --cap-drop ALL --security-opt no-new-privileges:true \
  -v "$out:/guard:ro" -w /tmp --entrypoint /guard/guard.test "$image" -test.v -test.run '^TestGuard' | tee "$out/log"
# A skipped or missing test proves nothing.
if grep -q -- '--- SKIP' "$out/log" || [ "$(grep -c '^--- PASS: TestGuard' "$out/log")" -lt 4 ]; then
  echo "Not every guard test ran"; exit 1
fi
