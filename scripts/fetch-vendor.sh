#!/usr/bin/env bash
# Letölti a Leafletet a web/static mappába (a fordításkor bekerül a binárisba).
set -euo pipefail
V=1.9.4
DEST="$(cd "$(dirname "$0")/.." && pwd)/web/static/vendor/leaflet"
BASE="https://unpkg.com/leaflet@$V/dist"
mkdir -p "$DEST/images"
for f in leaflet.css leaflet.js leaflet.js.map; do
  curl -fsSL "$BASE/$f" -o "$DEST/$f"
done
for f in layers.png layers-2x.png marker-icon.png marker-icon-2x.png marker-shadow.png; do
  curl -fsSL "$BASE/images/$f" -o "$DEST/images/$f"
done
echo "Leaflet $V letöltve: $DEST"
