#!/bin/bash
# A small payload for the mode experiment, without building the full suite.
set -euo pipefail
. "$(dirname "$0")/lib.sh"
export CGO_ENABLED=0 GOOS=linux GOARCH=amd64
out=$BUILD/modes/payload
mkdir -p "$out/bin"
cd "$REPO_ROOT"
go build -o "$out/bin/ublk-modes" ./test/matrix/cmd/ublk-modes
go build -o "$out/bin/ublk-probe" ./test/matrix/cmd/ublk-probe
install -m 0755 "$MATRIX_DIR/modes/run" "$out/run"
git rev-parse HEAD >"$out/COMMIT"
git diff HEAD -- test/matrix >"$BUILD/modes-source.patch"
python3 "$MATRIX_DIR/mkcpio.py" "$BUILD/modes.cpio" "$BUILD/modes"
