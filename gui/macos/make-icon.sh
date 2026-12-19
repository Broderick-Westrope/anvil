#!/usr/bin/env bash
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
work="$(mktemp -d)"
trap 'rm -rf "$work"' EXIT

swift "$here/icon.swift" "$work/icon-1024.png"
set="$work/icon.iconset"
mkdir "$set"
for px in 16 32 128 256 512; do
  sips -z "$px" "$px" "$work/icon-1024.png" --out "$set/icon_${px}x${px}.png" >/dev/null
  double=$((px * 2))
  sips -z "$double" "$double" "$work/icon-1024.png" --out "$set/icon_${px}x${px}@2x.png" >/dev/null
done
iconutil -c icns "$set" -o "$here/icon.icns"
echo "$here/icon.icns"
