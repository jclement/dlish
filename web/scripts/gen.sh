#!/bin/sh
# Generates web/src/api/gen from internal/api/types.go and types_watch.go. With --check it writes to a temporary
# folder instead and fails if the committed files differ, so lint never changes the tree.
set -eu
cd "$(dirname "$0")/../.."
tygo="go run github.com/gzuidhof/tygo@v0.2.21"
out=web/src/api/gen

if [ "${1:-}" != --check ]; then
  exec $tygo --config web/tygo.yaml generate
fi
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
sed "s|$out|$tmp/gen|" web/tygo.yaml >"$tmp/tygo.yaml"
mkdir "$tmp/gen"
$tygo --config "$tmp/tygo.yaml" generate
diff -ru "$out" "$tmp/gen" || { echo "The TypeScript types are out of date. Run: mise run gen" >&2; exit 1; }
