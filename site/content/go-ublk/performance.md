---
title: "Benchmark methodology"
weight: 60
---

Edition **2026-10-23**, source baseline **b04d520**. **No throughput or latency
result is asserted here.** Previous summary figures lacked a matched source SHA,
full configuration and raw output in this checkout, so they cannot support a
reproducible comparison. Documentation checks run correctness experiments only. The [October 10 measurement](/reference/benchmarks/) is a historical, pre-v0.3.0 run.

## Define the question before timing

Choose the real job: end-to-end filesystem latency, direct block I/O, backend
method cost, or compressed-payload allocation. These measure different things.
Do not subtract two unrelated devices' results and label the difference “library
overhead.” A RAM backend and a file backend differ in storage path, caching and
synchronization, not just library bookkeeping.

Use a separately authorized disposable environment for device benchmarks. Start
with verified read/write correctness and truthful cache flags. Select a baseline
with equivalent durability, capacity and underlying storage. If comparing a file
exporter with the kernel loop driver, use equivalent backing placement and cache
policy and explain differences that cannot be matched.

## Required evidence for every reported number

| Evidence | Required contents |
|---|---|
| Source identity | Full library SHA, backend SHA, dirty-tree status, dependency lock and compiler |
| Workload | Exact fio/job or program version and command, seed, size, alignment, block size, read/write mix, jobs, depth and duration |
| Environment | CPU model/count, affinity/NUMA, RAM, device/backing storage, filesystem, host/guest and virtualization details |
| Kernel | Full build string and relevant configuration/backports, io_uring policy, ublk negotiated parameters |
| Durability | Buffered/direct mode, cache state, VolatileCache, FUA, flush frequency and actual persistence boundary |
| Raw results | Unedited machine-readable samples, stderr/errors, correctness oracle and cleanup output |
| Analysis | Warmup, repetitions, order, dispersion, tails, exclusions and exact analysis script |

Link a claim directly to that bundle and identify the row/workload it summarizes.
If any field is unknown, label the result exploratory or withhold the claim.
Do not generalize a VM result to physical hardware or a past inline engine to a
current concurrent engine.

## A controlled experiment

Keep backend and storage fixed. Change one of queue count, depth, request size,
Inline, buffer mode or batching at a time. Capture accepted values after kernel
negotiation. Repeat in alternating order; retain outliers and explain shared-host
interference. Report CPU use and memory alongside operation rates. Queue depth
and maximum request size also determine buffer address-space commitments.

The checked-in `benchmarks/` fio files are workload inputs, not benchmark results.
Pin fio and preserve the exact job contents before using them. Disable debug
logging consistently, record observer settings, distinguish backend timing from
application timing, and ensure any verification traffic is accounted for.

## Correctness before speed

Use an independent byte model, boundary cases and concurrent histories. Verify
flush errors reach clients and FUA is honored or correctly emulated. Readback
alone can hit cached data; it is not evidence of persistence. A power-loss claim
requires a separate crash/power-loss experiment with an independent witness.
The [offline walkthrough](/learn/walkthrough/) intentionally proves none of those
real-device properties. The same evidence discipline applies to
[lib-ublk](/lib-ublk/benchmarks/), the universal ublk library with an experimental ABI 0.2.

## Audit the support map

From the go-ublk checkout, audit the [two-repository source support map](/lib-ublk/compatibility/#two-repository-support-map)
and documentation inventory without kernel operations or measurements:

```sh
nice -n 10 python3 -B scripts/desk/docs-check.py --support-map-only
```
