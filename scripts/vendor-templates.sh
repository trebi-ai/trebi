#!/usr/bin/env bash
# Vendors the signed official template snapshot into internal/templates/official/.
#
#   scripts/vendor-templates.sh                      # https://catalog.trebi.ai/v1
#   scripts/vendor-templates.sh <v1 URL>             # another published v1 folder
#   scripts/vendor-templates.sh <folder>             # a folder with templates/ (or v1/templates/), for example the output of `catalogctl template-build`
#
# It copies index.json, index.json.sig, and the snapshot of the latest version
# of each entry of the publisher trebi. It checks each snapshot against the
# digest in the index. The target folder is replaced as a whole.
# TEMPLATES_OUT overrides the target. A run with the default target also runs
# TestEmbeddedOfficialVerifies, which checks the signature with the embedded key.
#
# After a catalog publish, run it from the trebi repository root, then commit
# internal/templates/official/.
set -euo pipefail

src="${1:-https://catalog.trebi.ai/v1}"
src="${src%/}"
here="$(cd "$(dirname "$0")/.." && pwd)"
default="$here/internal/templates/official"
out="${TEMPLATES_OUT:-$default}"

command -v jq >/dev/null || { echo "jq is required" >&2; exit 1; }
if command -v sha256sum >/dev/null; then sum() { sha256sum "$1" | cut -d' ' -f1; }; else sum() { shasum -a 256 "$1" | cut -d' ' -f1; }; fi

if [[ -d "$src" && -d "$src/v1/templates" ]]; then src="$src/v1"; fi

# get <path under the v1 folder> <file>
get() {
  mkdir -p "$(dirname "$2")"
  if [[ -d "$src" ]]; then
    cp "$src/$1" "$2"
  else
    curl --fail --silent --show-error --location --retry 3 --retry-delay 2 --retry-connrefused -o "$2" "$src/$1"
  fi
}

tmp="$(mktemp -d)"
trap '/bin/rm -rf "$tmp"' EXIT
new="$tmp/official"

get templates/index.json "$new/index.json"
get templates/index.json.sig "$new/index.json.sig"
if [[ "$(jq -r '.format' "$new/index.json")" != "trebi-template-index/1" ]]; then
  echo "templates/index.json is not a template index" >&2
  exit 1
fi

n=0
while IFS=$'\t' read -r name version digest; do
  file="$new/snapshots/$name/$version.tar.gz"
  get "templates/snapshots/$name/$version.tar.gz" "$file"
  got="sha256:$(sum "$file")"
  if [[ "$got" != "$digest" ]]; then
    echo "$name $version: digest $got, the index says $digest" >&2
    exit 1
  fi
  echo "vendored $name $version"
  n=$((n + 1))
done < <(jq -r '.entries[] | select(.publisher == "trebi") | . as $e | .versions[] | select(.version == $e.latest) | [$e.name, .version, .digest] | @tsv' "$new/index.json")
if [[ $n -eq 0 ]]; then
  echo "the index has no entry of the publisher trebi" >&2
  exit 1
fi

/bin/rm -rf "${out:?}"
mkdir -p "$(dirname "$out")"
cp -R "$new" "$out"

if [[ "$out" == "$default" ]]; then
  (cd "$here" && go test ./internal/templates -run '^TestEmbeddedOfficialVerifies$')
fi
