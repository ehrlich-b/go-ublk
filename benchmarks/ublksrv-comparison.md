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

## Offline manifest and evidence checking

`benchmarks/paired.py` is a standard-library-only compiler and verifier. It
never runs a workload or provisions a guest. `python3 -B benchmarks/paired.py
demo` prints a small **synthetic** manifest with `measured: false` and an empty
`real_measurements` list. It is not a performance result. Save that output
outside the checkout to use its `manifest.config` as a schema example; replace
all synthetic declarations with independently recorded facts before compiling:

```
python3 -B benchmarks/paired.py compile /outside/config.json > /outside/manifest.json
python3 -B benchmarks/paired.py verify /outside/manifest.json /outside/records.json /outside/raw > /outside/report.json
```

The compiler expands the matrix in plan order, with five repeats maximum and
1,120 runs maximum; subsets and explicit unsupported `[queues, depth, rw,
block_bytes]` cells are permitted. Ranges are equal, aligned and nonoverlapping.
Queue counts, depths and block sizes in the matrix and unsupported cells must
be JSON integer literals within the supported choices; booleans, strings and
floating-point values are not normalized to integers. Duplicate choices and
cells are rejected.
Each command description is inert data, with a disposable-device placeholder;
it is not a complete executable fio command. Version 2 configs require one
server declaration per requested queue count, even if all cells for that count
are unsupported. Each side records its own full source commit and exact server
`argv` array. The `contract` in each declaration has version 1 and describes
the negotiated device: `backend` (`file` for an ordinary-file-backed loop
target, or `null`), `copy_mode` (`copy` or `zero-copy`), `queue_count`,
`queue_depth`, `logical_block_bytes`, `physical_block_bytes`, `capacity_bytes`,
and a `features` object with explicit booleans for `discard`, `flush`, `fua`,
`write_zeroes`, `zoned`, and `volatile_write_cache`. These are shared semantic
facts, not server-specific flag names. Unknown values, keys, feature sets or
versions are refused. For each supported cell, both contracts must match,
requested depth must fit the negotiated depth, and the range and block size
must fit the declared geometry. Mark incompatible cells unsupported on both
sides; the compiler does not infer a substitute. Different commands and source
commits are expected and remain bound independently.

Version 1 freeform manifests and configs are refused with a migration message.
Create a new version 2 configuration from independently recorded facts; the
checker never converts old strings or assumes equivalent settings. Device and
backing identities, server declarations, common kernel, configuration hash,
environment, fio version and CPU placement are operator assertions, not
automatic discovery. Choose identities that uniquely identify the actual
disposable targets and fully populated backing files; the two backing
identities must differ. Verify that the feature vocabulary covers every
meaningful difference before using this contract: if a relevant fact has no
representation, do not compare. The checker cannot prove assertions about a
guest or storage are true.

An operator separately owns guest setup, verifies the pinned revisions, guest,
storage, flags, disjoint placement and supported modes, and constructs actual
fio jobs from the descriptions. Use one explicitly named job per worker with
its own offset and size, and preserve fio JSON+ with job options and latency
percentiles. Verify devices and data before and after each timed run. The
operator must preserve independent provisioning, initialization, correctness,
teardown and fio logs and hashes outside the checkout. Do not perform that
workflow on the development host. Kernel, release, device correctness and
performance remain on HOLD pending separate guest evidence and review.

`records.json` is an array, one entry per supplied run. Each entry carries
`run_id`, `raw_identity`, `raw_sha256`, `source`, `device_identity`,
`backing_identity`, `observed_server`, `exit_code`, `synthetic` (boolean), and
timezone-qualified ISO `start` and `end`. `observed_provenance` must contain
exactly the declared `kernel`, `kernel_config_sha256`, `environment`,
`fio_version`, and `placement`. `observed_server` must exactly match that side’s
run declaration, including its actual `argv` and all negotiated contract facts. Missing or unknown declarations
are invalid. `correctness` contains `before` and `after`, each with `identity`
and SHA-256 of a separate JSON receipt. The receipt filename must be
`<run_id>.<before|after>.receipt.json`; the receipt contains `run_id`, `phase`,
`timestamp`, `passed: true`, and `device_identity`. Before/after timestamps
must bracket the run. Hash and preserve the original files; a receipt is an
operator assertion and is not independently proof of correctness. The raw fio
file is `<run_id>.json`. All files are read from the specified raw directory.

All JSON inputs, including metadata, receipts and raw fio output, are checked
before their numbers enter a report. JSON numeric values must be finite and have
absolute value at most `1e100`; nonzero values must have absolute value at least
`1e-100`. Zero, including signed floating-point zero, is accepted where the
field otherwise permits it. These limits leave room for unit conversions,
aggregation and division; they also reject overflowing and underflowing
exponents before conversion. Numeric fields retain their own type and range
rules. Duplicate object members are refused, including in otherwise ignored
fields. Refusals identify the JSON field path. A bad raw file makes its run
invalid and prevents its paired ratio; the report retains the original raw
identity and hash, while the original file remains the evidence. A malformed
config, manifest or records file is refused without a JSON report.

The checker re-expands the manifest, checks hashes, sources, identities,
provenance, receipts, exit/job errors, job count/order and settings, timing and
fio percentiles. Global and job options may contain only the specified options;
extra options are rejected even if overridden. Job options override global
options, and the effective options must explicitly match every requested
setting. Numeric settings accept bounded nonnegative integers or canonical
decimal strings; fio defaults and unsupported types are not inferred. Job
`error` must be zero, and `total_err` and `first_error`, when present, must also
be zero. Each active direction must report integer fio `runtime` milliseconds
within one millisecond of the requested measurement. The one-millisecond
allowance accounts for fio's millisecond reporting granularity, not workload
variation. The sidecar interval must cover the ramp and measurement, and the
reported runtime must fit after the ramp with the same rounding allowance.
Every supplied run interval, including failed runs, must follow manifest order
and not overlap. An unknown supplied interval prevents all comparisons. It
reports missing and invalid runs and refuses their paired ratios. It normalizes bandwidth to bytes/sec and latency to nanoseconds, keeps
per-job observations and aggregates IOPS and bandwidth; ratios are go-ublk /
ublksrv for each supplied validated pair. Records labelled synthetic remain
labelled synthetic. The report is not an audit of the truth of operator-supplied
metadata, a full statistical analysis, or a substitute for independent review.
