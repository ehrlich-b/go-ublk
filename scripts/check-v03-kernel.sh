#!/usr/bin/env bash
# Candidate correctness packet for a disposable Linux guest; see the plan.
set -euo pipefail
cd "$(dirname "$0")/.."
[[ ${GO_UBLK_DISPOSABLE_TEST:-} == 1 && $EUID == 0 && $(uname -s) == Linux ]] || {
  echo 'Requires root, Linux and GO_UBLK_DISPOSABLE_TEST=1 in a disposable guest' >&2
  exit 2
}
[[ -c /dev/ublk-control ]] || { echo 'Load ublk_drv first' >&2; exit 2; }
for tool in go gcc make timeout python3 mkfs.ext4 e2fsck mount umount sha256sum; do
  command -v "$tool" >/dev/null
done
python3 - <<'PY'
from pathlib import Path
assert not list(Path('/sys/class/ublk-char').glob('ublkc*')), 'Pre-existing ublk registration'
assert not list(Path('/sys/class/block').glob('ublkb*')), 'Pre-existing ublk block device'
assert Path('/sys/class/ublk-char').is_dir(), 'Cannot verify registration cleanup'
PY
[[ -z $(git -c safe.directory="$PWD" status --porcelain) ]] || {
  echo 'Run only a committed, clean candidate' >&2; exit 2;
}
export GOTOOLCHAIN=local GOPROXY=off GOSUMDB=off GOTELEMETRY=off GOMAXPROCS=2
export GOFLAGS="-mod=readonly -p=2"
mkdir -p .scratch
receipt=$(mktemp -d "$PWD/.scratch/v03-kernel.XXXXXX")
export V03_RECEIPT="$receipt"
exec > >(tee "$receipt/packet.log") 2>&1
git -c safe.directory="$PWD" rev-parse HEAD > "$receipt/commit.txt"
git -c safe.directory="$PWD" rev-parse "HEAD^{tree}" > "$receipt/tree.txt"
uname -a > "$receipt/kernel.txt"
go version > "$receipt/go.txt"
cat /proc/sys/kernel/io_uring_disabled > "$receipt/io-uring-disabled.txt" 2>/dev/null || true
dmesg --raw > "$receipt/dmesg-before.txt"
finish() {
  result=$?
  trap - EXIT
  dmesg --raw > "$receipt/dmesg-after.txt" || result=1
  python3 - "$receipt" <<'PY' || result=1
import re, sys
from pathlib import Path
p = Path(sys.argv[1])
before, after = [(p/n).read_text() for n in ('dmesg-before.txt', 'dmesg-after.txt')]
assert after.startswith(before), 'Kernel log wrapped; new-message audit is incomplete'
new = after[len(before):]
(p/'dmesg-new.txt').write_text(new)
bad = re.compile(r'BUG:|WARNING:|KASAN:|UBSAN:|Oops:|Kernel panic|I/O error.*ublkb|blocked for more than', re.I)
assert not bad.search(new), 'New kernel error/warning; inspect dmesg-new.txt'
PY
  find /sys/class/ublk-char -maxdepth 1 -name 'ublkc*' > "$receipt/remaining-char.txt"
  find /sys/class/block -maxdepth 1 -name 'ublkb*' > "$receipt/remaining-block.txt"
  if [[ -s "$receipt/remaining-char.txt" || -s "$receipt/remaining-block.txt" ]]; then result=1; fi
  echo "Packet exit=$result; receipts: $receipt"
  exit "$result"
}
trap finish EXIT
timeout -k 10s 3m nice -n 15 make -j1 ublk-loop suite
sha256sum bin/ublk-loop bin/ublk-suite > "$receipt/binaries.sha256"
timeout -k 10s 3m go vet ./...
timeout -k 10s 5m go test -v -count=1 -timeout=2m ./... > "$receipt/unit.log" 2>&1
timeout -k 10s 5m go test -v -race -count=1 -timeout=2m ./... > "$receipt/race.log" 2>&1
for entry in 'internal/validation FuzzRingLayout' 'internal/validation FuzzRequestRange' 'internal/completion FuzzCompletionSchedule'; do
  read -r package target <<< "$entry"
  GOMAXPROCS=2 timeout -k 10s 1m go test -run='^$' -parallel=2 -fuzz="^${target}$" -fuzztime=15s "./$package" > "$receipt/$target.log" 2>&1
done
suite_re='^(io/(integrity(/.*|-buffered)|boundaries|flush|discard|write-zeroes|error-propagation)|params/geometry|fs/ext4|lifecycle/(create-close|create-start-stop-close|ctx-cancel-idle|close-under-load|churn-leaks)|features/(probe|handler-async|fua|resize|zero-copy|zero-copy-close-under-load)|recovery/(kill-and-recover|detach-handoff))$'
bin/ublk-suite -list > "$receipt/suite-list.txt"
timeout -k 10s 8m bin/ublk-suite -scale 0.25 -run "$suite_re" > "$receipt/suite.jsonl" 2> "$receipt/suite.stderr"
python3 - "$receipt" "$suite_re" <<'PY'
import json, re, sys
from pathlib import Path
p = Path(sys.argv[1])
pattern = re.compile(sys.argv[2])
expected = [n for n in (p/'suite-list.txt').read_text().splitlines() if pattern.search(n)]
rows = [json.loads(n) for n in (p/'suite.jsonl').read_text().splitlines()]
assert len(expected) >= 20, 'Selection omitted expected correctness tests'
assert [r['test'] for r in rows] == expected, 'Missing/duplicate suite results'
optional = {'features/resize', 'features/zero-copy', 'features/zero-copy-close-under-load'}
for r in rows:
    assert r['status'] == 'pass' or (r['status'] == 'skip' and r['test'] in optional), r
    print(r['status'].upper(), r['test'], r.get('detail', ''))
(p/'zero-copy-qualified.txt').write_text('yes' if all(r['status'] == 'pass' for r in rows if r['test'].startswith('features/zero-copy')) else 'no')
PY
timeout -k 10s 4m python3 scripts/check-v03-loop.py "$receipt"
echo 'Correctness commands completed; inspect kernel logs and skips before accepting PASS.'
