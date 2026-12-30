#!/usr/bin/env bash
set -euo pipefail

ASSETS_DIR="internal/platform/tray/assets"

if ! command -v rsvg-convert >/dev/null 2>&1; then
  echo "error: rsvg-convert is required (brew install librsvg / apt install librsvg2-bin)" >&2
  exit 1
fi

rsvg-convert -w 22 -h 22 "$ASSETS_DIR/tray-template.svg" -o "$ASSETS_DIR/tray-template.png"
rsvg-convert -w 44 -h 44 "$ASSETS_DIR/tray-template.svg" -o "$ASSETS_DIR/tray-template@2x.png"
rsvg-convert -w 32 -h 32 "$ASSETS_DIR/tray-ready.svg"    -o "$ASSETS_DIR/tray-ready.png"
rsvg-convert -w 32 -h 32 "$ASSETS_DIR/tray-error.svg"    -o "$ASSETS_DIR/tray-error.png"

TMP_DIR="$(mktemp -d)"
trap 'rm -rf "$TMP_DIR"' EXIT

for state in ready error; do
  for size in 16 32 48; do
    rsvg-convert -w "$size" -h "$size" "$ASSETS_DIR/tray-${state}.svg" -o "$TMP_DIR/${state}-${size}.png"
  done
  python3 - "$TMP_DIR/${state}-16.png" "$TMP_DIR/${state}-32.png" "$TMP_DIR/${state}-48.png" "$ASSETS_DIR/tray-${state}.ico" <<'PY'
import struct, sys
inputs = sys.argv[1:4]
out_path = sys.argv[4]
images = []
for p, sz in zip(inputs, (16, 32, 48)):
    with open(p, "rb") as f:
        images.append((sz, f.read()))
header = struct.pack("<HHH", 0, 1, len(images))
offset = 6 + 16 * len(images)
entries = bytearray()
blob = bytearray()
for sz, data in images:
    entries += struct.pack("<BBBBHHII", sz, sz, 0, 0, 1, 32, len(data), offset)
    blob += data
    offset += len(data)
with open(out_path, "wb") as f:
    f.write(header)
    f.write(entries)
    f.write(blob)
PY
done

ls -la "$ASSETS_DIR"
