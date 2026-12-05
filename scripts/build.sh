#!/usr/bin/env bash
# Fordítás. Eredmény: dist/airspace
#   ./scripts/build.sh                                       – a saját gépre
#   GOOS=linux GOARCH=amd64 GOAMD64=v1 ./scripts/build.sh    – pl. régi x86-os tabletre (Atom: nincs AVX)
#   GOOS=linux GOARCH=arm64 ./scripts/build.sh               – pl. Raspberry Pi 4/5
set -euo pipefail
cd "$(dirname "$0")/.."
[[ -f web/static/vendor/leaflet/leaflet.js ]] || ./scripts/fetch-vendor.sh
VERSION="$(git describe --always --dirty 2>/dev/null || date +%Y%m%d-%H%M)"
mkdir -p dist
CGO_ENABLED=0 go build -trimpath -ldflags "-s -w -X main.version=$VERSION" -o dist/airspace .
echo "dist/airspace ($VERSION, ${GOOS:-$(go env GOOS)}/${GOARCH:-$(go env GOARCH)}, $(du -h dist/airspace | cut -f1))"
