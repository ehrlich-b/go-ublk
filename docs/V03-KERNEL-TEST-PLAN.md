# v0.3.0 candidate correctness on forge

Run this packet on a **disposable Linux guest on forge**, on the committed
post-fix candidate. It creates block devices, formats a test device, mounts
ext4, and kills its own loop server during recovery testing. Never run it on
a production host or a guest with existing ublk devices. The coordinator runs
these commands; no remote execution or release action was performed while
preparing this plan.

## Prerequisites and budget

- Root (or equivalent CAP_SYS_ADMIN plus mount/device/control access); access
  to `/dev/ublk-control`, io_uring and kernel logs. Root is required by the
  conformance runner and this packet. A container with restricted io_uring or
  mount permissions is not an adequate replacement for the guest.
- Load `ublk_drv` (`CONFIG_BLK_DEV_UBLK=m`, or the built-in equivalent) and
  ext4. The guest must permit io_uring; the packet records
  `kernel.io_uring_disabled` and fails if ring creation is refused. Do not
  count a missing module, restricted ring or privilege error as a pass.
- Cached module dependencies, a native Go toolchain, gcc for the race
  detector, make, Python 3, coreutils `timeout`/`sha256sum`, util-linux
  mount/umount, and e2fsprogs `mkfs.ext4`/`e2fsck`. Provide Go 1.25.x in PATH
  to qualify the declared minimum; another version supplies native
  correctness evidence only. Toolchain fetching and module downloads are
  disabled by the runner. Install prerequisites before the timed window.
- At least 2 CPUs, 4 GiB RAM, and 1 GiB writable scratch space on a filesystem
  supporting preallocation. `/dev/shm` must have 64 MiB free for the optional
  zero-copy fallback case. Use a quiet guest with no unrelated device work.
- Allow at most 2 minutes for the read-only/module preflight and **27 minutes
  total** for the timed packet, including builds, unit/race tests, three
  15-second fuzz campaigns, conformance and loop checks. Each phase also has
  a deadline. These are ceilings, not a claim of measured runtime: exceeding
  either deadline is a failed/incomplete packet, never permission to retry or
  omit a stage silently. A kernel D-state hang can survive process timeout;
  mark it FAIL and retain/reset the disposable guest for diagnosis.

## Exact commands

From the clean candidate checkout already copied to the guest, with the cached
native toolchain selected in PATH:

```bash
git status --short
git rev-parse HEAD
uname -a
GOTOOLCHAIN=local go version
# Coordinator stages the module cache here before this offline packet.
candidate_root="$PWD"
export GOCACHE="$candidate_root/.scratch/cache/go-build"
export GOMODCACHE="$candidate_root/.scratch/cache/mod"
export GOPATH="$candidate_root/.scratch/gopath"
export GOTMPDIR="$candidate_root/.scratch/tmp" TMPDIR="$candidate_root/.scratch/tmp"
mkdir -p "$GOCACHE" "$GOPATH" "$GOTMPDIR"
sudo modprobe ublk_drv
sudo modprobe ext4
test -c /dev/ublk-control
sudo cat /proc/sys/kernel/io_uring_disabled
sudo env PATH="$PATH" GOCACHE="$GOCACHE" GOMODCACHE="$GOMODCACHE" \
  GOPATH="$GOPATH" GOTMPDIR="$GOTMPDIR" TMPDIR="$TMPDIR" \
  GO_UBLK_DISPOSABLE_TEST=1 \
  nice -n 15 timeout --signal=TERM --kill-after=10s 27m bash scripts/check-v03-kernel.sh
```

The packet refuses a dirty candidate or any existing ublk registration/block
device; it never uses `-del=all`. It writes an isolated
`.scratch/v03-kernel.XXXXXX` receipt directory and reports its exact path.
Its executable commands are reviewable in
[check-v03-kernel.sh](../scripts/check-v03-kernel.sh) and
[check-v03-loop.py](../scripts/check-v03-loop.py). In particular it runs:

```bash
make ublk-loop suite
go vet ./...
go test -v -count=1 -timeout=2m ./...
go test -v -race -count=1 -timeout=2m ./...
GOMAXPROCS=2 go test -run='^$' -parallel=2 -fuzz='^FuzzRingLayout$' -fuzztime=15s ./internal/validation
GOMAXPROCS=2 go test -run='^$' -parallel=2 -fuzz='^FuzzRequestRange$' -fuzztime=15s ./internal/validation
GOMAXPROCS=2 go test -run='^$' -parallel=2 -fuzz='^FuzzCompletionSchedule$' -fuzztime=15s ./internal/completion
bin/ublk-suite -scale 0.25 -run '^(io/(integrity(/.*|-buffered)|boundaries|flush|discard|write-zeroes|error-propagation)|params/geometry|fs/ext4|lifecycle/(create-close|create-start-stop-close|ctx-cancel-idle|close-under-load|churn-leaks)|features/(probe|handler-async|fua|resize|zero-copy|zero-copy-close-under-load)|recovery/(kill-and-recover|detach-handoff))$'
```

Go test logs must include the new constructor pending-activation and cleanup
owner regressions, the Backend NOUNMAP rejection/preserving-method cases,
zero-copy NOUNMAP fallback rejection, loop preallocation retention, and existing
pending STOP/completion ownership tests. These are native model/file tests;
the activation receipt model uses a real duplicated char fd but does not
claim a real-kernel late START/END_RECOVERY fault injection.

The selected real-kernel suite exercises default goroutine copy dispatch,
512-byte/4 KiB blocks and request splitting, boundary I/O, FLUSH/FUA, discard
and zeroes, errno propagation, asynchronous Handler completion, churn/leak
counts, Close under load, ext4 remount/fsck, crash recovery and detach handoff.
Resize is tested with I/O only after return, respecting caller quiescence.
Zero-copy data/cleanup checks run when the kernel grants that feature.

The shipped loop example additionally runs with an allocated 64 MiB file,
two queues, depth 32 and default dispatch. BLKZEROOUT zeroes a 1 MiB range;
checks compare both bytes/guards and `st_blocks` before/after. A mounted ext4
O_DSYNC writer then continues across SIGUSR2 detach/recovery and SIGKILL/crash
recovery. Every acknowledged write is retained in a shadow buffer, the writer
must resume after each handoff, and file data is checked after dropping its
cached pages. Finally unmount, read-only e2fsck and SIGTERM must finish with a
zero exit status and no registration. Initial fd/mapping counts for each loop
PID are recorded; all those processes must exit and release their resources.

On a zero-copy-capable guest, an additional preallocated tmpfs image first
proves `ZERO_RANGE` returns EOPNOTSUPP, then runs zero-copy BLKZEROOUT and
requires zero bytes plus allocation retention. The kernel may fall back to
ordinary zero writes after rejection. The native fake-ring regression is the
causal check that a NOUNMAP request submits no PUNCH_HOLE; this physical test
checks the resulting allocation contract. An unavailable zero-copy feature
is recorded as SKIP and supplies no zero-copy qualification.

## Expected output and acceptance

Success prints PASS rows (JSON is retained in `suite.jsonl`), allocation block
counts, the number of verified writes, `PASS loop mounted detach/crash recovery,
acknowledged bytes and clean Close`, and `Packet exit=0; receipts: ...`. Keep
unit/race/fuzz logs even on failure. The receipt binds the exact commit,
toolchain, architecture/kernel, built binary SHA256s, suite inventory/results,
loop logs/resource counts and before/after/new dmesg.

Accept this **single-kernel packet** only when:

1. Every command exits zero within the overall deadline, all selected tests
   appear exactly once, and mandatory rows pass. Missing results, failures,
   hangs or prerequisite skips fail acceptance.
2. Only resize/zero-copy rows can be feature skips in the selected suite;
   record their reasons and exclude those features from this receipt's claims.
   Baseline conformance, ext4, FUA, cleanup and recovery are mandatory.
3. Every checked byte/guard matches, NOUNMAP retains allocation, both mounted
   handoffs resume the writer without errors, and e2fsck exits zero.
4. No ublk char/block registrations remain and all loop processes exit.
   `lifecycle/churn-leaks` must pass its existing process fd/mapping growth
   checks; do not interpret stable Go runtime caches as zero total process fds.
5. New dmesg contains no BUG/WARNING/KASAN/UBSAN/oops/panic, ublk I/O error or
   hung-task signature. The automated scanner also rejects a wrapped log that
   prevents a complete comparison. Inspect retained logs for additional kernel
   diagnostics. There is no blanket kernel-warning waiver for this packet.

If a stage fails, preserve the receipt, exact device ID 0 and any retained
server/mount for diagnosis. Do not close backing storage beneath a stuck writer,
reap other devices, or convert a timeout into a restart. Reset the disposable
guest after evidence collection if cleanup cannot be completed.

## Scope left for release qualification

This bounded packet does not replace `make release-check` (including its
longer/older fuzz targets), the existing broad kernel matrix, native minimum-Go
qualification, native arm64 checks for any renewed arm64 claim, or the shipped
systemd shutdown/upgrade gate. The mounted loop check runs the executable
directly and does not qualify service-unit shutdown ordering or reboot behavior.
Historical v0.2.0 receipts do not qualify changed candidate binaries. Repeat
this packet on additional prepared kernels for fresh narrow correctness
receipts, but do not claim a full matrix from one forge run.

Concurrent resize and the controlled UPDATE_SIZE publication interleaving are
outside this packet and remain restricted as documented in MIGRATING.md.
Native late-success START/END_RECOVERY plus held-handler cleanup fault
injection, and failures before constructor queues are acquired, still need
targeted kernel/control instrumentation before broader ownership claims.
This packet is not a quiet performance comparison or host-power-loss test.

## Wave 8 retained START/DELETE reconciliation

The integrated candidate keeps the v0.3 constructor returned-owner API,
NOUNMAP contract, goroutine default and quiesced-only Resize restriction. It
adds exact START/STOP/TRY_STOP/DELETE command identity, late START adoption
without resubmission, original activation serving-context retention and
submitted DELETE failure quarantine (`ErrDeleteOutcomeUnknown`). END_RECOVERY
uses the retained activation family while preserving its acquired owner.
Queue cleanup removes only released owners so retries cannot close successful
queues twice. These changed edges need new exact-candidate receipts.

All six existing correctness cells are affected:

| Prepared kernel cell | Changed lifecycle/control obligations | Status |
| --- | --- | --- |
| 6.8 | Constructor/late START, STOP drain, retained DELETE/identity, recovery, partial queue release | REQUIRED-UNRUN |
| 6.12 | Same; native-ring cancellation and mounted loop handoff | REQUIRED-UNRUN |
| 7.0 | Same; TRY_STOP busy/uncertain outcome plus NOUNMAP and optional zero-copy | REQUIRED-UNRUN |
| 7.2.6 | Same; recovery/batch paths and zero-copy cleanup | REQUIRED-UNRUN |
| 7.2.9 | Same; recovery/batch paths and zero-copy cleanup | REQUIRED-UNRUN |
| 7.3-rc3 | Same; retain strict kernel diagnostic audit | REQUIRED-UNRUN |

On each already allocated disposable guest, apply the unchanged prerequisite,
empty-registration and 27-minute packet rules above, then run the packet on
this candidate. The known historical zero-copy UBSAN receipts do not waive
this packet's warning gate. A failed or skipped mandatory row is not PASS.
Archive each guest receipt separately; bind its full SHA, source tree, Go
version, kernel/distro and binary digests to the candidate handoff inventory.
Repeat on every currently claimed distro row; six narrow kernel receipts do
not by themselves qualify the broad full-distro claim. Run the unfiltered
suite separately for full conformance, with fresh before/after kernel logs and
zero leftover registrations; the bounded packet alone is narrow correctness.

The no-device barrier tests now prove returned owner + pending START/END,
Close overlapping late success, retained STOP + submitted DELETE failure, and
repeated cleanup with active backend calls. These are model/real-local-file
assertions, not real-kernel fault injection. The native-ring inventory in
`scripts/v03-native-ring-tests.txt` has 40 tests: this worker's broad unit
attempt produced 13 EPERM failures and 27 prerequisite skips. Its separately
filtered local PASS excludes every one of those tests. An unrestricted
native-ring guest must run both full unit and race gates, without that filter.

Retained late START/END/STOP/DELETE fault injection still needs controlled
native instrumentation that delays the final CQE and holds handlers. No such
instrumentation is staged, so that gate is REQUIRED-UNRUN and has no executable
kernel claim. Observe exact command count, backend lifetime, queue mappings,
char/control fds and identity after cancellation; do not infer cancellation
from a caller deadline or repeat DELETE against a potentially reused ID.

The worker builds Linux amd64 suite/loop/test binaries but never executes a
device suite, loop server or daemon. Public external-module compilation and
synthetic fuzzing supply no kernel, mounted-filesystem or persistence claim.
Go 1.25 compatibility, native arm64, shipped systemd shutdown/upgrade and quiet
matched performance remain independent REQUIRED-UNRUN gates. Release stays
HOLD until Bryan has exact-candidate outside-worker correctness evidence.
