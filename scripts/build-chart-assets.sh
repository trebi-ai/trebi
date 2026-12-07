#!/usr/bin/env bash
# Builds the committed assets of internal/chart: the resvg wasm and the Inter font subsets.
#
#   scripts/build-chart-assets.sh                    # the wasm only
#   scripts/build-chart-assets.sh <inter folder>     # the wasm and the fonts
#
# The Inter folder is the unzipped release of https://github.com/rsms/inter (4.x, extras/ttf/).
# Tools of the last build (2026-12-07): rustup with the channel of internal/chart/resvg/rust-toolchain.toml (1.88.0),
# zstd 1.6.0, pyftsubset (fonttools 4.60.2). wasm-opt (binaryen) runs when it is present; the last build had none.
# CI does not run this script. TestResvgDigest checks the wasm against resvg.wasm.sha256.
set -euo pipefail

here="$(cd "$(dirname "$0")/.." && pwd)"
dir="$here/internal/chart"
inter="${1:-}"

if command -v sha256sum >/dev/null; then sum() { sha256sum "$@"; }; else sum() { shasum -a 256 "$@"; }; fi

tmp="$(mktemp -d)"
trap '/bin/rm -rf "$tmp"' EXIT

# The remaps keep the paths of this machine out of the panic strings of the wasm.
(cd "$dir/resvg" && RUSTFLAGS="--remap-path-prefix=$HOME/.cargo=/cargo --remap-path-prefix=$dir/resvg=/src" \
  cargo build --release --locked --target wasm32-unknown-unknown)
cp "$dir/resvg/target/wasm32-unknown-unknown/release/trebi_resvg.wasm" "$tmp/resvg.wasm"
if command -v wasm-opt >/dev/null; then
  wasm-opt -Oz "$tmp/resvg.wasm" -o "$tmp/resvg.opt.wasm"
  mv "$tmp/resvg.opt.wasm" "$tmp/resvg.wasm"
fi
(cd "$tmp" && sum resvg.wasm) | cut -d' ' -f1 > "$dir/resvg.wasm.sha256"
zstd -19 -q -f "$tmp/resvg.wasm" -o "$dir/resvg.wasm.zst"
chmod 644 "$dir/resvg.wasm.zst"
echo "resvg.wasm $(($(wc -c < "$tmp/resvg.wasm"))) bytes, resvg.wasm.zst $(($(wc -c < "$dir/resvg.wasm.zst"))) bytes"

[[ -n "$inter" ]] || exit 0
# Basic Latin, Latin-1, Latin Extended-A, General Punctuation, the euro sign, arrows, and ≤ ≥ −.
# Latin-1 holds ° ² µ × ÷.
unicodes="U+0020-007E,U+00A0-00FF,U+0100-017F,U+2000-206F,U+20AC,U+2190-21FF,U+2212,U+2264-2265"
for face in Regular SemiBold; do
  pyftsubset "$inter/extras/ttf/Inter-$face.ttf" --unicodes="$unicodes" --no-hinting \
    --output-file="$dir/fonts/Inter-$face.ttf"
  echo "Inter-$face.ttf $(($(wc -c < "$dir/fonts/Inter-$face.ttf"))) bytes"
done
cp "$inter/LICENSE.txt" "$dir/fonts/OFL.txt"
