#!/usr/bin/env bash
# Builds release binaries in dist/<os>-<arch>, the layout that
# cli/gh-extension-precompile uploads as release assets
# (gh-assistant_<tag>_<os>-<arch>), which `gh extension install` picks by
# platform.
#
# Usage: script/build.sh [version]
set -euo pipefail

cd "$(dirname "$0")/.."
version="${1:-}"
if [ -z "$version" ]; then
  version="$(git describe --tags --always --dirty 2>/dev/null || echo dev)"
fi

rm -rf dist
mkdir -p dist
for platform in darwin-amd64 darwin-arm64 linux-amd64 linux-arm64; do
  goos="${platform%-*}"
  goarch="${platform#*-}"
  echo "building dist/${platform} (${version})"
  CGO_ENABLED=0 GOOS="$goos" GOARCH="$goarch" \
    go build -trimpath -ldflags "-s -w -X main.version=${version}" \
    -o "dist/${platform}" ./cmd/gh-assistant
done
