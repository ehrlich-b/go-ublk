---
title: "Benchmarks and evidence"
weight: 60
---

The only measured lib-ublk speed evidence presented here is the [October 10, 2026 report](/evidence/2026-10-10/ladder-report.md). It is a historical workload on a specific host and revision, not a prediction for your application. Read its setup, caveats and raw evidence before comparing results.

A fair comparison matches device semantics, read zeroing, cache and durability policy, queue depth, block size, CPU budget and kernel. Null drops writes; RAM retains them only while running. Neither proves persistent storage performance. Preserve errors and raw runs, report latency distributions and CPU as well as throughput, and verify correctness before measurement. The [benchmark reference](/reference/benchmarks/) describes the published ladder and its limitations. No zero-copy performance is implied by the copy-only ABI 0.2.
