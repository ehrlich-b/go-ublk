# Raw-driver floor protocol

Status: **unmeasured**. This directory prepares a 32 GiB brd / zram /
go-ublk RAM / lib-ublk RAM comparison on forge2-vm. It contains an offline
planner, a metadata-only permission check, and an offline receipt analyzer.
There is no device runner. None of the supplied JSON is benchmark evidence.

## Administrator handoff

An administrator must first install a udev policy granting the benchmark user
read/write access to `/dev/ublk-control`, each `/dev/ublkcN` character device,
and the block devices being measured. The existing
`examples/ublk-chown/99-ublk-unprivileged.rules` and `ublk-chown` helper are a
starting point for ublk ownership; the raw devices also need explicit access.
Do not install anything or change permissions from the benchmark process.
The protocol uses udev permissions, never a privilege escalation command.

The Go RAM example now accepts `--unprivileged` (sets
`EnableUnprivileged`) and `--cpus=8,9,...` (sets `CPUAffinity`). Without the
unprivileged kernel flag, opening the control node alone does not authorize
device creation. This flag refuses root, a missing/non-character control node,
and denied control access before allocating the RAM backend. The library checks
access to the newly created character device during startup. The standalone
preflight additionally checks explicitly listed existing character devices,
using stat/access only:

```sh
python3 benchmarks/raw-floor/raw_floor.py preflight /dev/ublkc0 /dev/ublkc1
```

This preflight does not open a device, create one, load modules, start fio, or
prove that an administrator has configured the hardware correctly. It refuses
root and missing/denied nodes. Device setup and the real run remain a separate
operator task. Do not run device commands in a device-free environment.

## Planned experiment

Copy `topology.example.json` to an external results directory and replace the
example CPU numbers and device paths with verified forge2-vm values. The CPU
numbers in the example are placeholders, not host discoveries. Reserve eight
isolated queue CPUs and eight disjoint isolated fio CPUs; leave housekeeping
elsewhere. Verify CPU affinity, online CPUs, SMT siblings, NUMA placement,
frequency policy, IRQ placement and competing load before collecting timings.

```sh
nice -n 10 python3 benchmarks/raw-floor/raw_floor.py plan /path/to/topology.json > /path/to/plan.json
```

The plan prints command argument arrays; it never executes them. All targets
have a **32 GiB logical device**, 512-byte logical blocks, direct libaio, a
5-second ramp and 30 measured seconds. For each target, use 1/2/4/8 clients,
4 KiB random read and write and 128 KiB sequential read and write at per-client
QD 1/32. Each client owns a nonoverlapping `32 GiB / clients` range, with fio's
`offset_increment` and CPU split policy. There are five repeats per cell.
For the ublk targets the client count also selects the actual hardware queue
count; use queue depth 64 in both servers. Pin queue i to `queue_cpus[i]`, and
verify actual thread affinities rather than assuming a process-wide mask pins
each queue. Use the default Go goroutine backend dispatch, no compression,
zero copy, batch I/O, debug logging or profiling. With `ublk-mem`, the intended
server arguments are `--size=32G --queues=N --depth=64 --unprivileged
--cpus=<first N queue CPUs>`. They are documentation, not executed by this tool.
The equivalent lib-ublk RAM setup and unprivileged support must be verified
against the chosen lib-ublk revision; no launch command is guessed here.

brd and zram do not have ublk queue workers to pin or the same configurable
hardware queue count. Their 1/2/4/8 rows mean pinned **fio client concurrency**.
Record their real queue topology separately; do not describe these rows as
changing a raw driver's hardware queues. Record the zram algorithm, streams,
allocated memory and compression ratio. Use incompressible, changing payloads
(`refill_buffers=1`, `buffer_compress_percentage=0`), not zero-filled buffers.
zram measures compression work as well as the raw block path.

Before timed reads, fully populate every device with the same incompressible
payload through direct I/O, and save the initialization command and output.
Confirm actual 32 GiB capacities and enough available RAM without swap or
memory pressure. Account for zram allocation, the Go server, lib-ublk and all
other targets if co-resident. Do not benchmark sparse holes or an uninitialized
brd/zram and call that a RAM data-copy measurement. Save initialization,
allocation and page-fault receipts. Direct I/O avoids page-cache measurements;
it does not by itself initialize the backing memory.

Run both complete go-ublk A/A blocks first, using identical target settings,
placement and initialization. Each block covers 32 workload/queue/depth cells
five times (160 runs). Recreate each queue configuration identically in the
second block and retain both startup receipts. Only after
both blocks finish run the 128 comparison cells five times (640 runs). The
comparison rotates target order between repeats. The complete plan has 960
timed runs, approximately 9.3 hours plus initialization and reconfiguration.
Restart the whole experiment on configuration changes; do not splice partial
A/A and comparison runs from different settings.

## Receipts and analysis

Keep all evidence outside the source checkout. Preserve every fio JSON file,
the exact argument array, start/end timestamps in nanoseconds, exit status,
stdout/stderr log and SHA-256 hashes. Keep host/kernel/fio/Go/lib-ublk versions,
source commits, boot arguments, isolation, memory/NUMA/SMT/frequency/IRQ state,
device sizes, target startup/configuration, actual queue routing and per-thread
affinities before and after each configuration. A human must review this raw
setup evidence: the analyzer validates the receipt contract, not the hardware.

`build_fixture.py` documents the manifest format with explicitly synthetic
examples. `host.json` records `hostname`, `size_bytes`, `uid`,
`precondition_passed`, `queue_cpus`, `fio_cpus` and `isolated_cpus`; its path
and hash are in `manifest.json`. Each ordered run entry has `id`, `argv`,
`started_ns`, `finished_ns`, `exit_code`, `fio`, `sha256`, `log` and
`log_sha256`. The manifest includes the SHA-256 of the canonical plan
(`json.dumps(..., sort_keys=True, separators=(",", ":"))`) and a required
`synthetic` boolean. Set it to true for every fabricated/test input.

```sh
nice -n 10 python3 benchmarks/raw-floor/raw_floor.py report /path/to/plan.json /path/to/manifest.json > /path/to/report.json
```

The analyzer refuses missing cells, changed fio settings, reordered/overlapping
runs, failed/short jobs, changed hashes and invalid metrics. It requires fio
group reporting with total (`lat_ns`) latency percentiles enabled; completion
latency alone is not substituted. Ratios are target / brd and target / zram
for each cell and each metric. Higher IOPS ratios and lower latency ratios
are better. Reported values mean:

- `iops`: median of five run-average group IOPS values.
- `iops_run_p99`: nearest-rank p99 of those five values (the maximum); this
  is not a tail latency, an inverse latency or a per-second IOPS percentile.
- `lat_p50_ns`, `lat_p99_ns`: median of the five fio total-latency p50 and
  p99 values, respectively. These are not percentiles pooled across runs.

Per cell and metric, the A/A noise fraction is the larger of the relative
median shift between A/A blocks and the full relative range within the ten
A/A repeats. Ratios at or below this bound are marked `resolved=false`, as
are all ratios from synthetic inputs. Preserve numeric ratios for audit,
but make no performance claim from unresolved cells. A resolved flag means
only that the difference exceeds this conservative A/A bound, not statistical
significance or proof against every other source of bias. Review raw-driver
repeat variation too before publishing any comparison.

## Device-free checks and site handoff

```sh
nice -n 10 python3 -B -m unittest discover -s benchmarks/raw-floor -p 'test_*.py' -v
nice -n 10 python3 -B benchmarks/raw-floor/build_fixture.py /path/to/synthetic
nice -n 10 python3 -B benchmarks/raw-floor/raw_floor.py report /path/to/synthetic/plan.json /path/to/synthetic/manifest.json > /path/to/synthetic/report.json
git apply --unidiff-zero --check benchmarks/raw-floor/performance.patch
```

`performance.patch` is a proposed documentation-only site update for Bryan.
It uses zero context so storing the diff adds no trailing context whitespace;
apply it with `git apply --unidiff-zero` against the documented base revision.
It says the raw-driver comparison is pending and supplies no numbers. Apply
and preview it separately when ready; deployment remains Bryan's operation.
No site files or deployment scripts are changed by these tools.
