#!/usr/bin/env bash
# Compile the public library and examples without running the resulting programs.
set -euo pipefail
if [[ $# != 1 || -z $1 ]]; then
  echo "usage: $0 OUTPUT_DIRECTORY" >&2
  exit 2
fi
root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd -P)
out=$(realpath -m -- "$1")
case "$out/" in "$root/"*) echo "output directory must be outside the source tree" >&2; exit 2;; esac
mkdir -p -- "$out"
out=$(cd -- "$out" && pwd -P)
for arch in amd64 arm64; do
  for artifact in go-ublk.a create-context.a ublk-chown ublk-loop ublk-mem ublk-snapshot; do
    destination=$(realpath -m -- "$out/$arch/$artifact")
    case "$destination" in "$root"|"$root/"*) echo "output destination must be outside the source tree: $destination" >&2; exit 2;; esac
  done
done
cd "$root"
printf 'source commit: %s\n' "$(git rev-parse HEAD)"
printf 'source status:\n'
git status --short
printf 'go version: %s\n' "$(go version)"
for arch in amd64 arm64; do
  printf 'target: linux/%s CGO_ENABLED=0\n' "$arch"
  mkdir -p "$out/$arch"
  export GOOS=linux GOARCH="$arch" CGO_ENABLED=0
  go build -p 2 -o "$out/$arch/go-ublk.a" .
  go build -p 2 -o "$out/$arch/create-context.a" ./examples/create-context
  for example in ublk-chown ublk-loop ublk-mem ublk-snapshot; do
    go build -p 2 -o "$out/$arch/$example" "./examples/$example"
  done
done
