#!/usr/bin/env bash
# Vendors a trebi-elements build into internal/elements/dist/<lib>@<major>/.
#
#   scripts/vendor-elements.sh v1.0.0          # a release of trebi-ai/trebi-elements
#   scripts/vendor-elements.sh <pack folder>   # the output of `node scripts/pack.mjs`
#
# A release is checked against its SHA256SUMS. Each <lib>@<major> folder of the
# source replaces the folder of the same name. ELEMENTS_OUT overrides the target.
set -euo pipefail

src="${1:-}"
if [[ -z "$src" ]]; then
  sed -n '2,8p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
fi
here="$(cd "$(dirname "$0")/.." && pwd)"
out="${ELEMENTS_OUT:-$here/internal/elements/dist}"

if command -v sha256sum >/dev/null; then sum() { sha256sum "$@"; }; else sum() { shasum -a 256 "$@"; }; fi

tmp=""
trap '[[ -z "$tmp" ]] || /bin/rm -rf "$tmp"' EXIT
if [[ ! -d "$src" ]]; then
  tmp="$(mktemp -d)"
  gh release download "$src" -R trebi-ai/trebi-elements --dir "$tmp" -p 'trebi-elements_*.tar.gz' -p SHA256SUMS
  (cd "$tmp" && sum -c SHA256SUMS)
  mkdir "$tmp/tree"
  tar -xzf "$tmp"/trebi-elements_*.tar.gz -C "$tmp/tree"
  src="$tmp/tree"
fi

mkdir -p "$out"
found=0
for d in "$src"/*@*/; do
  [[ -f "$d/manifest.json" ]] || continue
  key="$(basename "$d")"
  /bin/rm -rf "${out:?}/$key"
  cp -R "$d" "$out/$key"
  echo "vendored $key"
  found=1
done
if [[ $found -eq 0 ]]; then
  echo "no <lib>@<major> folder with a manifest.json in $src" >&2
  exit 1
fi
