---
title: "Releases and changelog"
linkTitle: "Releases & changelog"
description: "Tagged releases of go-ublk, what changed, and the versioning policy."
weight: 90
---

go-ublk is pre-1.0. Source and release tags are on
[GitHub](https://github.com/ehrlich-b/go-ublk/tags). The latest release is
**v0.3.0**, tagged 2026-11-01, on the module path `ublk.ehrlich.dev/go-ublk`.
`main` is ahead of it; see [On main, not yet released](#on-main-not-yet-released).
v0.1.0 and v0.2.0 retain their original GitHub module path; they are not
releases of the new vanity module. A module-path change requires updating
application imports together, rather than using `replace` to mix both paths.

## Versioning

Until 1.0 the public API can change between minor versions. Code written against the previous minor version keeps compiling where that costs little (fields that no longer do anything are kept as documented no-ops for a release); behavior that was wrong is fixed, not preserved. Each release notes what changed. Bug fixes that affect data integrity or teardown are called out explicitly, because they are the reason to upgrade.

## How releases are made

These are the gates a release is meant to pass. The published kernel matrix is
from the v0.2.0 release candidate (`4d9712f`). The repository also holds
[a later run of 8 selected kernels](https://github.com/ehrlich-b/go-ublk/tree/main/test/matrix/results/evidence-2026-11-04)
(7 passed; the known-bad Ubuntu 6.17.0-40 control timed out after its kernel
oops) and
[a guest receipt](https://github.com/ehrlich-b/go-ublk/blob/main/docs/QUALIFICATION.md)
on Debian 6.12 for `4df4530`, a commit after v0.3.0. No matrix run at v0.3.0 is
recorded in the repository.

The optional [offline source acceptance](https://github.com/ehrlich-b/go-ublk/blob/main/docs/OFFLINE_ACCEPTANCE.md)
produces a source-bound handoff for the device-free subset. It leaves every gate
below outstanding and cannot approve a release or establish power-loss durability.

1. **`make release-check`** — formatting, `go vet`, unit tests, the race detector, and a longer fuzzing pass over the UAPI decoders and the queue engine.
2. **The kernel matrix** — `ublk-suite` booted under every kernel in [`test/matrix`](https://github.com/ehrlich-b/go-ublk/tree/main/test/matrix): mainline 6.0–7.3-rc and the current kernels of the major distributions. A release requires every test to pass on every kernel that has ublk, except failures traced to a documented kernel bug. The results for the tagged commit are committed as `site/data/matrix.json` and published on the [compatibility matrix](/reference/matrix/).
3. **Recovery under systemd** — the shipped units, a mounted filesystem, a verifying writer, a crash and an upgrade handoff, zero I/O errors.
4. Publish the tag on GitHub and verify its exact commit and public availability. Check public module resolution separately. Offline staging and historical CI configuration do not prove publication or replace the kernel gates above.

Bug fixes that affect data integrity or teardown are listed first in a release's notes.

## On main, not yet released

`go get ublk.ehrlich.dev/go-ublk` installs v0.3.0, which has none of the
following. To use it now, ask for the branch:
`go get ublk.ehrlich.dev/go-ublk@main`.

**New**

- **Dispatch modes**: `DeviceParams.Dispatch` selects a goroutine per request (the default), a reused pool, or inline calls for handlers that declare they never block. See the [API additions](/go-ublk/api/).
- `ublk.ExplainFeatures` applies device creation's feature negotiation to a report you supply, without touching the host.
- `ublk-mem` and `ublk-loop` have gained `-inline` and `-dispatch` (`goroutine`, `pool`, `auto` or `adaptive`) flags.

**Fixed**

- A late completion of a request can no longer complete the tag's next delivery, and a late handler panic stays off it.
- Descriptor and request ranges are validated before dispatch in every mode, batch completion fields are checked, and FLUSH is treated as having no payload. During a live resize, the new range check widens before requests in a grown range can arrive, and a shrink does not reject requests already delivered.
- A failed batch commit is no longer resent, so the failed queue can exit.
- `Device.Size` reports the last size the kernel confirmed; v0.3.0 asks the backend each time when `DeviceParams.Size` is 0.
- A `STOP_DEV` that finishes after its timeout is reported as an orderly stop.
- `Recover` refuses a dead device at once, waits up to a minute for the kernel to release the previous server, pauses on kernels before 6.16 so that their late quiesce is unlikely to hit the new server, and carries on after a v6.12 server that ended just after `START_USER_RECOVERY`.
- `Detach` of a failed device skips `QUIESCE_DEV`.
- A failed sysfs device listing is reported to recovery callers instead of looking empty.
- Big-endian hosts are rejected at startup instead of encoding commands wrongly.
- The example servers validate their options before opening files or the controller.
- `ublk-loop -recovery` lets go of a device that failed under it and exits, deletes and recreates a leftover dead device, and returns a failing status when it cannot stop cleanly. `ublk-mem` exits on a serving or teardown failure.

**Testing**

- A model of the kernel's side of ublk, written from the driver source, runs the control-plane, queue and whole-device tests without a kernel device.

## v0.3.0 (2026-11-01)

The [public tag](https://github.com/ehrlich-b/go-ublk/releases/tag/v0.3.0) resolves to
[`3cc01064d4b0a8a13387f2a9920e41cb2c9faf9c`](https://github.com/ehrlich-b/go-ublk/commit/3cc01064d4b0a8a13387f2a9920e41cb2c9faf9c).
It has been in the public Go module index since November 11, 2026 (UTC).

**Behavior changes**

- The module path is now `ublk.ehrlich.dev/go-ublk`. Update application imports together when moving from the older GitHub module; see [module path migration](https://github.com/ehrlich-b/go-ublk/blob/main/docs/MODULE_PATH.md).
- Creating or recovering a device larger than its backend fails.
- A start context that is cancelled is honored during creation, recovery and affinity lookup.

**New**

- `CreateContext` creates a device under a context, and `*CreationError` carries a receipt to wait for or retry the cleanup of a failed creation.

**Fixed**

- FUA writes are honored for backends with and without integrity metadata.
- Failed startup and lifecycle cleanup stays retryable, and ownership is kept until a recovery transition's outcome is known.
- Device geometry is validated before it is published; RAM and mock backends reject bad discard ranges and negative offsets.
- Write-zeroes are counted separately from data writes in metrics, and several metric snapshot values are kept in range.
- Structured errors handle nil values, and a failed control-device open says what to check.

The kernel matrix and October performance report were measured on earlier source
and do not qualify v0.3.0 or later source. See the
[source support map](/lib-ublk/compatibility/#two-repository-support-map) for the
dated evidence boundary.

## v0.2.0 (2026-10-04)

A rebuild of everything under the public API, aimed at production use: a new I/O engine, user recovery, the whole kernel control surface, and a conformance suite that runs under dozens of kernels. Code written for v0.1.0 compiles unchanged; the behavior changes below are the ones to read.

**Behavior changes**

- **Backends run concurrently within a queue.** Each request runs on its own goroutine, so up to `QueueDepth` calls per queue are in flight (v0.1.0 called the backend one request at a time per queue). Backends already had to be safe for concurrent use across queues; now latency-bound backends scale. `DeviceParams.Inline` restores the old inline behavior for RAM-speed backends.
- **Cancelling the serving context stops the device gracefully** (like `Stop`). In v0.1.0 it killed the queues under in-flight I/O, which could wedge the kernel's control plane (Critical Bug #22, deterministic on Ubuntu 7.0.0-38).
- **`Start` after `Stop` returns `ErrStopped`.** The kernel cannot reliably restart a stopped device; it oopsed Arch's 7.2.8 and wedged 6.10–6.12 in testing (#23).
- **The library is silent by default.** With no `Options.Logger` nothing is written; v0.1.0 logged at INFO to stderr.
- **Errnos pass through.** A backend error that is a `syscall.Errno` reaches the application as that errno (on kernels that translate them) instead of always `EIO`. A panicking backend fails the request with `EIO` instead of crashing the server.
- **`Stop`/`Close` keep serving if `STOP_DEV` fails** and return the error (#18); the wait is `Options.StopTimeout` (default one minute) instead of a fixed 10 s.
- **Missing kernel features fail creation** with an error listing them, instead of being silently dropped.
- `EnableUserCopy` and `EnableZeroCopy` work (v0.1.0 accepted both but produced devices that could not serve I/O); `EnableFUA` works with a `FUABackend` or `Handler`; `EnableIoctlEncode` and `DeviceName` are documented no-ops.

**New**

- **User recovery**: `DeviceParams.Recovery` (`RecoveryReissue`, `RecoveryQueue`, `RecoveryFailIO`), `Device.Detach` (drains with `QUIESCE_DEV` on 6.16+, except on batch devices), `ublk.Recover`, and `DeviceParams.Tag` with `FindDevices`. `Recover` takes the device's geometry and modes from the kernel — zero copy, batch I/O, zoned parameters and the integrity format — so the new process only supplies a backend. The conformance suite SIGKILLs a server mid-write and recovers it from another process, and hands a device off live between processes, in the default, batch and integrity configurations; the writer sees no error and every block verifies. It also checks that `RecoveryQueue` holds I/O until recovery and that `RecoveryFailIO` fails it at once. Under systemd with ext4 mounted and a verifying fio running, crash and upgrade handoffs complete in about 1–2.5 s with zero I/O errors. `ublk-loop -recovery` and its shipped systemd units (`Restart=always`, SIGUSR2 upgrade, and a mount unit ordered so that the filesystem unmounts after every login session and before the server stops) demonstrate it.
- **Zero copy** (`EnableZeroCopy` with a `ZeroCopyBackend`, kernel 6.15+): file-backed devices are served entirely in the kernel with io_uring fixed-buffer reads and writes, `fdatasync`, and `fallocate`, using automatic buffer registration on 6.16+.
- **Shared-memory zero copy** (`SharedMemoryZeroCopy` with `RegisterSharedMemory`, kernel 7.1+) and **larger descriptors** (`IODescSize`, kernel 7.3+). With these, every feature in the 7.3-rc5 UAPI is implemented.
- **Batch I/O** (`BatchIO`, kernel 7.0+): requests fetched up to 128 per completion through a multishot command and a provided-buffer ring, and committed many per command; works in copy, user-copy and zero-copy modes.
- **Integrity metadata** (`DeviceParams.Integrity`, kernel 7.0+): per-block metadata with optional T10-DIF, IP or NVMe CRC64 protection that the kernel generates and verifies; served through `Request.Integrity` or an `IntegrityBackend`. The suite checks that a corrupted tuple fails exactly that block's read.
- **Zoned devices** (`EnableZoned`, kernel 6.6+): host-managed zoned devices served by a `Handler`, with `Request.ReportZones` and `CompleteZoneAppend`.
- **`Handler` and `Request`**: a raw request interface exposing every operation and flag, completable from any goroutine; `HandlerDiscard`/`HandlerWriteZeroes`.
- `Device.Done`, `Err`, `Wait` and a `failed` state: a queue that hits something unexpected now fails the device visibly instead of dying silently (#20).
- **Unprivileged devices** (`EnableUnprivileged`): the control path prefixes every command with the device's char path and waits for udev to hand the node to its owner; `examples/ublk-chown` and its udev rule are the udev side. The suite serves verified I/O as `nobody`.
- `Device.Resize` (`UPDATE_SIZE`, 6.16+), `SafeStop` (`TRY_STOP_DEV`, 7.0+), `NoPartitionScan` (7.0+), `ThreadsPerQueue` (`PER_IO_DAEMON`, 6.16+), `NeedGetData`, geometry hints (`PhysicalBlockSize`, `IOMinSize`, `IOOptSize`, `DMAAlignment`).
- Queue threads are pinned by default to the CPUs the kernel routes to each queue (`GET_QUEUE_AFFINITY`); `ListDevices` reads sysfs, so device IDs above 63 are found; `DeleteDeviceAsync` (`DEL_DEV_ASYNC`, 6.11+).
- `ublk.Probe`, `GetDeviceInfo`, `Device.KernelInfo`, `Device.Features`, `ublk.Errno`, `FUABackend`.
- **Testing and releases**: `ublk-suite` (`make suite`), a real-kernel conformance suite of about 60 tests; `test/matrix`, which boots it under mainline and distribution kernels; `make release-check`; a release workflow; and this documentation site.
- Internally: a general allocation-free io_uring core, an I/O engine with a fake-kernel test suite (including a deterministic lost-wakeup test proven to fail without its fix), every control command of the 7.3-rc5 UAPI with C-fixture layout parity, and off-heap control buffers.

**Fixed**

- **Write-zeroes of 4 GiB or more silently zeroed only part of the range on kernels before 6.11** (#24): v0.1.0 advertised a write-zeroes limit the pre-6.11 block layer truncates to 32 bits, so `blkdiscard -z -l 5G` succeeded and left 4 GiB of old data (seen on 6.4–6.10, Ubuntu's 6.8 and openSUSE Leap 15.6). The discard and write-zeroes limits are now capped so every kernel splits the range.
- **The ring leak (#17)**: every io_uring the library created stayed mapped until exit — four per device lifecycle, one per `ListDevices`.
- **Use-after-unmap at teardown (#19)**: memory is freed only after every queue has exited and no backend call holds a request; otherwise it is deliberately leaked.
- **Unpinned control buffers (#21)**: some control replies were written into goroutine stacks that could move.
- **Discards and write-zeroes of 2 GiB or more failed with `EIO`** (#16): range operations now complete with 0.
- The examples handle SIGHUP and ignore SIGPIPE (the likely trigger of the shutdown wedge in #15).

**Verification**

- **Kernel matrix**: on the release candidate (`4d9712f`; later commits change only documentation and CI), the unit tests, the large-I/O test, the integrity sweep and the full conformance suite passed on all 47 kernels in the [compatibility matrix](/reference/matrix/) that ship `ublk_drv`: mainline 6.4 through 7.3-rc3; Ubuntu 22.04 HWE, 24.04 (GA, HWE 6.11, 6.14, 6.17 and 7.0, plus the AWS, Azure and GCP 7.0 kernels), 25.04, 25.10 and 26.04; Debian 12 backports and 13; Fedora 42, 43 and 44; Arch and Arch LTS; openSUSE Tumbleweed and Leap 15.6; Oracle UEK8; and CentOS Stream, AlmaLinux and Rocky 10 with io_uring enabled. There were no product failures. The only kernel-log findings are [known kernel bugs](/guide/kernel-bugs/).
- **`make release-check`**: formatting, `go vet`, unit and race tests, and 60 seconds of each fuzz target.
- **Recovery under systemd**: the shipped units with ext4 mounted and a verifying fio running; crash and upgrade handoffs recovered in 1–2 s with zero I/O errors.
- **Reboots under load**: eight reboots with the shipped units, ext4 mounted and about 300 MB of dirty data: no I/O errors, clean `e2fsck` each time. (The same test found the mount unit's missing `Before=user.slice`, which lost writeback in 3 of 5 reboots.)
- **Soak**: four hours through the shipped units on Ubuntu 7.0.0-38: 23 crash and upgrade handoffs, every block verified, no memory or file-descriptor growth, clean `e2fsck`.

## v0.1.0 (2026-09-30)

The first tag. Highlights, roughly in the order they landed:

**Correctness**

- Multi-queue devices map each queue's descriptor array at the kernel's fixed stride. Before this, every queue after the first read queue 0's descriptors, causing silent data corruption and unkillable hangs on multi-queue devices.
- Sectors are counted in 512-byte units everywhere, so devices with 4096-byte logical blocks report the right capacity and do I/O at the right offsets. Block sizes from 512 bytes to the page size are accepted and validated against the kernel's rules.
- A discard larger than the request buffer no longer panics the server; only reads and writes use request buffers.
- Device attributes (`ReadOnly`, `Rotational`, `VolatileCache`) and discard limits are actually sent to the kernel; before, flush and discard were unreachable.
- `VolatileCache` defaults to true, the fail-safe choice for durability.
- Backend transfer results are honored: short reads and writes fail the request.
- Per-tag request buffers are sized from the negotiated `MaxIOSize` (default 1 MiB), so full-size requests work.

**Lifecycle**

- Graceful stop of a busy device: `STOP_DEV` runs while the queues still serve, and the control-plane wait is bounded and robust to signal interruptions. 50+ teardown-under-load cycles without a hang or leak.
- `DEL_DEV` no longer hangs: queue goroutines are joined and every char-device reference released before deletion.
- Failed startup tears down cleanly instead of wedging the process; the queue count the kernel returns is honored.
- `ListDevices` and `DeleteDevice` in the public API for reaping leaked devices.
- `WriteZeroesBackend` wired to `UBLK_IO_OP_WRITE_ZEROES`; the unused `SyncBackend`, `StatBackend` and `ResizeBackend` interfaces removed.
- `Options.Logger` receives the library's internal diagnostics; `Options.Debug` added.

**Examples and testing**

- `ublk-loop`, a losetup-style file exporter, and a compressed mode for `ublk-mem`, both on the public API only.
- Integrity sweep, teardown churn, crash and power-fail oracles, the shutdown-storm test, and verified runs on arm64 and x86_64 with kernels 6.17 and 7.0. See [Testing and compatibility](/go-ublk/testing/).
