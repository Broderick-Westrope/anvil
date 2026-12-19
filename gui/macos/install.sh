#!/usr/bin/env bash
set -euo pipefail

here="$(cd "$(dirname "$0")" && pwd)"
gui="$(dirname "$here")"
cd "$gui"

cargo build --release --locked

host="$(rustc -vV | sed -n 's/^host: //p')"
rune="$(cargo metadata --format-version 1 --locked --filter-platform "$host" | python3 -c '
import json, pathlib, sys
for package in json.load(sys.stdin)["packages"]:
    if package["name"] == "rune":
        print(pathlib.Path(package["manifest_path"]).parents[2])
        break
')"
if [ ! -x "$rune/scripts/mac-app" ]; then
  echo "install-macos: no scripts/mac-app in the Rune checkout at '$rune'" >&2
  exit 1
fi

app="$("$rune/scripts/mac-app" \
  --name Anvil \
  --id io.github.broderick-westrope.anvil \
  --exe anvil-gui \
  --bin "$gui/target/release/anvil-gui" \
  --icon "$here/icon.icns" \
  --only-relaunch)"

/System/Library/Frameworks/CoreServices.framework/Frameworks/LaunchServices.framework/Support/lsregister -f "$app"
mdimport "$app"
echo "$app"
