#!/bin/sh
# Build and run libublk-cases.zig against a lib-ublk checkout, in a scratch copy.
# usage: evidence/libublk-cases.sh LIBUBLK_CHECKOUT   (zig 0.15.2 on PATH)
set -eu
here=$(cd "$(dirname "$0")" && pwd)
lib=${1:?usage: $0 LIBUBLK_CHECKOUT}
tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cp -R "$lib/src" "$tmp/src"
cp "$here/libublk-cases.zig" "$tmp/src/cases_main.zig"
cd "$tmp/src"
"${ZIG:-zig}" run -I . -lc cases_main.zig
