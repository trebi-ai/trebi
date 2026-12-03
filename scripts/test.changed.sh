#!/usr/bin/env bash
# Tests only the Go packages that changed against a base, for one change.
# CI runs all packages; do not repeat it on your machine.
#
#   scripts/test.changed.sh                      # changed packages vs the merge base with main
#   scripts/test.changed.sh --deps               # also their direct importers
#   scripts/test.changed.sh -- -race -count=3    # flags for go test
#   scripts/test.changed.sh --base HEAD~1 --lint --dry-run
#
# A changed file belongs to the nearest package dir above it, so testdata and
# embedded files select their package. Untracked files count as changed.
set -euo pipefail

repo="$(cd "$(dirname "${BASH_SOURCE[0]}")/.." && pwd)"
cd "$repo"

usage() {
  sed -n '2,10p' "$0" | sed 's/^# \{0,1\}//' >&2
  exit 2
}

base=""
deps=0
lint=0
dry_run=0
flags=()
while [[ $# -gt 0 ]]; do
  case "$1" in
    --base)
      [[ $# -ge 2 ]] || usage
      base="$2"
      shift 2
      ;;
    --deps) deps=1; shift ;;
    --lint) lint=1; shift ;;
    --dry-run) dry_run=1; shift ;;
    --) shift; flags=("$@"); break ;;
    -h | --help) usage ;;
    *) echo "unknown flag: $1" >&2; usage ;;
  esac
done

if [[ -z "$base" ]]; then
  base="$(git merge-base HEAD main)"
elif ! git rev-parse --verify --quiet "${base}^{commit}" >/dev/null; then
  echo "unknown base: $base" >&2
  exit 2
fi

# "<dir> <import path>" for each package of the module.
pkg_dirs="$(go list -f '{{.Dir}} {{.ImportPath}}' ./...)"

changed="$( (git diff --name-only "$base" -- && git ls-files --others --exclude-standard) | sort -u)"

pkgs=""
while IFS= read -r f; do
  [[ -n "$f" ]] || continue
  dir="$repo/$(dirname "$f")"
  # A testdata path selects the package that owns the testdata dir.
  case "$dir" in */testdata | */testdata/*) dir="${dir%%/testdata*}" ;; esac
  while [[ "$dir" == "$repo"* ]]; do
    ip="$(awk -v d="$dir" '$1 == d { print $2 }' <<<"$pkg_dirs")"
    if [[ -n "$ip" ]]; then
      pkgs+="$ip"$'\n'
      break
    fi
    [[ "$dir" != "$repo" ]] || break
    dir="$(dirname "$dir")"
  done
done <<<"$changed"
pkgs="$(sort -u <<<"$pkgs" | sed '/^$/d')"

if [[ $deps -eq 1 && -n "$pkgs" ]]; then
  importers="$(go list -f '{{.ImportPath}} {{join .Imports " "}} {{join .TestImports " "}} {{join .XTestImports " "}}' ./... |
    awk -v want="$(tr '\n' ' ' <<<"$pkgs")" '
      BEGIN { n = split(want, w, " "); for (i = 1; i <= n; i++) set[w[i]] = 1 }
      { for (i = 2; i <= NF; i++) if ($i in set) { print $1; break } }')"
  pkgs="$(printf '%s\n%s\n' "$pkgs" "$importers" | sort -u | sed '/^$/d')"
fi

if [[ $dry_run -eq 1 ]]; then
  [[ -n "$pkgs" ]] && echo "$pkgs" || echo "no Go package changed"
  exit 0
fi

go build ./...
if [[ -z "$pkgs" ]]; then
  echo "no Go package changed"
  exit 0
fi
# shellcheck disable=SC2086 # one package per word
printf 'testing:\n' && printf '  %s\n' $pkgs
# shellcheck disable=SC2086
go test ${flags[@]+"${flags[@]}"} $pkgs
if [[ $lint -eq 1 ]]; then
  dirs="${pkgs//github.com\/trebi-ai\/trebi/.}"
  # shellcheck disable=SC2086
  golangci-lint run --new-from-merge-base="$base" $dirs
fi
