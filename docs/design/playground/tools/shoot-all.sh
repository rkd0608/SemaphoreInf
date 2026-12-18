#!/bin/sh
# Screenshots every mockup in screens.txt at desktop (1440) and mobile (390) widths.
# Needs a static server on the repo root: python3 -m http.server 8791 --bind 127.0.0.1
# Usage: tools/shoot-all.sh [name-filter]
set -eu
here=$(cd "$(dirname "$0")" && pwd)
base=${MOCK_BASE:-http://127.0.0.1:8791/docs/design/playground/mockups}
out="$here/../screenshots"
jobs=$(mktemp)
printf '[' > "$jobs"; sep=""
grep -v '^#' "$here/screens.txt" | while read -r page name; do
  case "$name" in *${1:-}*) ;; *) continue;; esac
  printf '%s{"url":"%s/%s","out":"%s/%s-desktop.png","width":1440,"height":900},{"url":"%s/%s","out":"%s/%s-mobile.png","width":390,"height":844}' \
    "$sep" "$base" "$page" "$out" "$name" "$base" "$page" "$out" "$name" >> "$jobs"
  sep=","
done
printf ']' >> "$jobs"
node "$here/shoot.mjs" "$jobs"
rm -f "$jobs"
