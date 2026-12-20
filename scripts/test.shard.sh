#!/usr/bin/env bash
# Gives the packages of one shard of the plain test job of CI (check.yml).
#
#   scripts/test.shard.sh slow     # the packages that take the longest, slowest first
#   scripts/test.shard.sh rest     # each other package
#   scripts/test.shard.sh --check  # exit 0 when the two lists hold each package once
#
# `rest` is the complement of `slow`, so a new package always runs, in `rest`.
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo"

# The five slowest packages on mpc (2026-12-20): 1874 s of the 4141 s of the suite.
slow=(
  ./internal/runs
  ./internal/api
  ./internal/daemon
  ./internal/connectors
  ./internal/apps
)

usage() {
  sed -n '2,7p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

# The path of the module of this folder. `go list -m` lists each module of a workspace, so the module line is safer.
mod="$(sed -n 's/^module[[:space:]]\{1,\}//p' "$(go env GOMOD)" | head -1)"

# The pattern of go test for one import path of the module: "./internal/x", or "." for the root.
rel() {
  local p="${1#"$mod"}"
  if [[ -z "$p" ]]; then echo "."; else echo ".$p"; fi
}

# Each package of the module as a pattern, one per line.
all="$(go list ./... | while IFS= read -r p; do rel "$p"; done)"

is_slow() {
  local s
  for s in "${slow[@]}"; do [[ "$s" == "$1" ]] && return 0; done
  return 1
}

rest=()
while IFS= read -r p; do
  is_slow "$p" || rest+=("$p")
done <<<"$all"

# Fails when a package runs in no shard or in two, or when the slow list names no package.
# The lists are short, so a line count stands in for a set.
check() {
  local bad=0 p rest_list union
  rest_list="$(printf '%s\n' ${rest[@]+"${rest[@]}"} | sed '/^$/d')"
  union="$(printf '%s\n' "${slow[@]}"
    printf '%s\n' ${rest[@]+"${rest[@]}"} | sed '/^$/d')"
  for p in "${slow[@]}"; do
    grep -Fxq -- "$p" <<<"$all" || {
      echo "unknown: $p is not a package of the module" >&2
      bad=1
    }
    if grep -Fxq -- "$p" <<<"$rest_list"; then
      echo "in both shards: $p" >&2
      bad=1
    fi
  done
  while IFS= read -r p; do
    grep -Fxq -- "$p" <<<"$union" || {
      echo "in no shard: $p" >&2
      bad=1
    }
  done <<<"$all"
  while IFS= read -r p; do
    grep -Fxq -- "$p" <<<"$all" || {
      echo "not a package of the module: $p" >&2
      bad=1
    }
  done <<<"$union"
  exit "$bad"
}

case "${1:-}" in
  slow) printf '%s\n' "${slow[@]}" ;;
  rest) printf '%s\n' ${rest[@]+"${rest[@]}"} ;;
  --check) check ;;
  -h | --help) usage ;;
  *) usage ;;
esac
