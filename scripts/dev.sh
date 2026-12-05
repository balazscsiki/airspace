#!/usr/bin/env bash
# Helyi futtatás a .env beállításaival. Leállítás: Ctrl+C.
set -euo pipefail
cd "$(dirname "$0")/.."
[[ -f web/static/vendor/leaflet/leaflet.js ]] || ./scripts/fetch-vendor.sh
if [[ ! -f .env ]]; then
  cp .env.example .env
  echo "Létrehoztam a .env fájlt – állítsd be benne az FT_CENTER_LAT / FT_CENTER_LON értékét, majd indítsd újra." >&2
  exit 1
fi
exec go run . serve
