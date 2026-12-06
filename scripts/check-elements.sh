#!/usr/bin/env bash
# Checks that internal/elements/dist/<lib>@<major>/ is byte-identical to the
# trebi-elements release that its manifest names (v<version>).
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
dist="$here/internal/elements/dist"
tmp="$(mktemp -d)"
trap '/bin/rm -rf "$tmp"' EXIT

fail=0
for m in "$dist"/*@*/manifest.json; do
  d="$(dirname "$m")"
  key="$(basename "$d")"
  version="$(sed -n 's/^[[:space:]]*"version": *"\([^"]*\)".*/\1/p' "$m" | head -1)"
  tag="v$version"
  if [[ ! -d "$tmp/$tag" ]]; then
    ELEMENTS_OUT="$tmp/$tag" "$here/scripts/vendor-elements.sh" "$tag" >/dev/null
  fi
  if ! diff -rq "$tmp/$tag/$key" "$d" >"$tmp/diff.txt"; then
    echo "drift: internal/elements/dist/$key differs from trebi-elements $tag"
    cat "$tmp/diff.txt"
    echo "re-vendor: scripts/vendor-elements.sh $tag"
    fail=1
  fi
done
exit "$fail"
