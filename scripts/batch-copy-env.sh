#!/usr/bin/env bash
# Source from Bash in the standalone checkout. Dependencies must already be staged.
batch_copy_root=$(cd -- "$(dirname -- "${BASH_SOURCE[0]}")/.." && pwd)
mkdir -p "$batch_copy_root/.scratch/tmp" "$batch_copy_root/.scratch/go-cache" \
    "$batch_copy_root/.scratch/go-mod" "$batch_copy_root/.scratch/go-path" "$batch_copy_root/.scratch/npm"
export TMPDIR="$batch_copy_root/.scratch/tmp" GOTMPDIR="$batch_copy_root/.scratch/tmp"
export GOCACHE="$batch_copy_root/.scratch/go-cache" GOMODCACHE="$batch_copy_root/.scratch/go-mod"
export GOPATH="$batch_copy_root/.scratch/go-path" GOPROXY=off GOSUMDB=off GOTOOLCHAIN=local
export GOFLAGS=-p=2 GOMAXPROCS=2 PYTHONDONTWRITEBYTECODE=1
export npm_config_cache="$batch_copy_root/.scratch/npm" npm_config_offline=true
unset batch_copy_root
