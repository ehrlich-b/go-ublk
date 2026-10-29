# go-ublk versus ublksrv: disposable-guest benchmark plan

Status: unmeasured. Run only on a disposable guest provisioned by its operator,
never on the development host. Writes destroy the selected target. Use only
new, dedicated backing files and devices, with no mounted filesystems, and
confirm their identities and capacity before each run. Do not run against an
existing disk. This plan makes no throughput or latency claim.

## Setup and matching

Record the full go-ublk and ublksrv commits, kernel and configuration, fio
version, guest CPU/RAM and virtualization, queue count and depth, CPU and NUMA
placement, backing storage, block geometry, device size, server command lines,
feature flags, and all actual device identities. Use the same guest, kernel,
capacity and ordinary-file backing on the same storage for both servers;
provision and fully populate identically sized files with identical data before
measuring. Avoid sparse holes and warm both targets the same way. Prefer an
isolated guest and do not run the two servers simultaneously. Record the
actual target options and differences; do not label mismatched backends as an
apples-to-apples result. Build ublksrv at a recorded full commit and use its
loop target; build `examples/ublk-loop` at the candidate commit. Establish a
matching supported copy mode and queue configuration for both; if either
cannot support a setting, mark that cell unsupported instead of substituting.
The actual server CLI and flags must be confirmed from each pinned revision.

Use equal hardware queue counts (1 and 4), queue depth 128, and pin servers and
fio workers to disjoint CPUs on the same NUMA node. Record actual queue and
thread affinities, effective block sizes and achieved I/O depth. Run one fio
worker per queue, each with a nonoverlapping equal range. Use direct I/O,
`libaio`, `time_based=1`, a 10-second ramp, 60 measured seconds, five repeats,
and identical seeded noncompressible data. Rotate order between servers across
repeats. Use a disposable data area large enough to avoid caching the entire
working set in the guest; record backing-cache effects and do not claim direct
I/O prevents every cache effect. Preserve correctness checks separately from
timed runs.

## Matrix

For each queue count and per-worker depth 1, 8, 32 and 128, run random read,
random write, sequential read, and sequential write at 4 KiB, 16 KiB and
128 KiB. A 70/30 random read/write profile at 4 KiB and 16 KiB is useful for
database-like load. Keep the same block size, depth, worker count, data range,
seed, run time and queue count across each paired run. Existing profiles
`4k-random-read.fio`, `4k-random-write.fio` and `128k-sequential.fio` are
starting points; they use fixed paths and must be adapted to the disposable
fixture and matrix, never run unchanged on an unverified host.

Collect fio JSON+, IOPS, bandwidth, CPU time, error counts, achieved depth and
p50/p95/p99/p99.9 total and completion latency. Preserve each actual fio
command, output, exit code, start/end time and hash, plus provisioning,
initialization and teardown logs outside the checkout. Include the raw per-run
values and paired ratios with dispersion; identify outliers and missing cells.
No result is valid if fio reports errors, the target changes, runs overlap, or
settings differ. Run data integrity checks before and after the timed matrix;
a performance result does not establish crash durability or recovery behavior.
