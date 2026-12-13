#!/usr/bin/env bash
# Checks the vendored official template snapshot in internal/templates/official/.
#
#   scripts/check-templates.sh                 # against https://catalog.trebi.ai/v1
#   scripts/check-templates.sh <v1 URL|folder> # against another source (see vendor-templates.sh)
#
# TEMPLATES_DIR overrides the snapshot folder.
#
# Offline: each file in the snapshot has the digest that the embedded index
# names, each official entry has the bundle of its latest version, and no
# other file is present. Online: each embedded version is in the live index with
# the same digest, because a published version never changes. A newer official
# version in the live index is not a failure: re-vendor it with the next
# release. The signature is checked by TestEmbeddedOfficialVerifies.
set -euo pipefail

src="${1:-https://catalog.trebi.ai/v1}"
here="$(cd "$(dirname "$0")/.." && pwd)"
dir="${TEMPLATES_DIR:-$here/internal/templates/official}"
tmp="$(mktemp -d)"
trap '/bin/rm -rf "$tmp"' EXIT

command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }
if command -v sha256sum >/dev/null; then sum() { sha256sum "$1" | cut -d' ' -f1; }; else sum() { shasum -a 256 "$1" | cut -d' ' -f1; }; fi

fail=0
drift() { echo "drift: $*"; fail=1; }

if [[ ! -f "$dir/index.json" || ! -f "$dir/index.json.sig" ]]; then
  echo "drift: $dir has no index.json and index.json.sig"
  echo "re-vendor: scripts/vendor-templates.sh"
  exit 1
fi

# Offline: the files match the embedded index.
while IFS= read -r f; do
  rel="${f#"$dir"/}"
  case "$rel" in
    index.json | index.json.sig) continue ;;
    snapshots/*/*.tar.gz)
      name="$(basename "$(dirname "$rel")")"
      version="$(basename "$rel" .tar.gz)"
      want="$(jq -r --arg n "$name" --arg v "$version" '.entries[] | select(.name == $n) | .versions[] | select(.version == $v) | .digest' "$dir/index.json")"
      if [[ -z "$want" ]]; then
        drift "$rel is not in the embedded index"
      elif [[ "sha256:$(sum "$f")" != "$want" ]]; then
        drift "$rel does not have the digest of the embedded index"
      fi
      ;;
    *) drift "$rel is not part of the snapshot" ;;
  esac
done < <(find "$dir" -type f | sort)

embedded="$(jq -r '.entries[] | select(.publisher == "trebi") | [.name, .latest] | @tsv' "$dir/index.json")"
while IFS=$'\t' read -r name latest; do
  [[ -n "$name" ]] || continue
  [[ -f "$dir/snapshots/$name/$latest.tar.gz" ]] || drift "$name $latest has no bundle in the snapshot"
done <<<"$embedded"

# Online: the embedded versions are still what the catalog published.
TEMPLATES_OUT="$tmp/live" "$here/scripts/vendor-templates.sh" "$src" >/dev/null
live="$tmp/live/index.json"
while IFS=$'\t' read -r name latest; do
  [[ -n "$name" ]] || continue
  have="$(jq -r --arg n "$name" --arg v "$latest" '.entries[] | select(.name == $n) | .versions[] | select(.version == $v) | .digest' "$dir/index.json")"
  now="$(jq -r --arg n "$name" --arg v "$latest" '.entries[] | select(.name == $n) | .versions[] | select(.version == $v) | .digest' "$live")"
  if [[ -z "$now" ]]; then
    drift "$name $latest is not in the live catalog"
  elif [[ "$now" != "$have" ]]; then
    drift "$name $latest has another digest in the live catalog"
  fi
done <<<"$embedded"
while IFS=$'\t' read -r name latest; do
  [[ -n "$name" ]] || continue
  if ! grep -qx "$name"$'\t'"$latest" <<<"$embedded"; then
    echo "newer: $name $latest; re-vendor: scripts/vendor-templates.sh"
  fi
done < <(jq -r '.entries[] | select(.publisher == "trebi") | [.name, .latest] | @tsv' "$live")

if [[ $fail -ne 0 ]]; then
  echo "re-vendor: scripts/vendor-templates.sh"
fi
exit "$fail"
