---
title: "Benchmark method and claim policy"
weight: 60
---

Status **INCOMPLETE**, edition **2026-10-23**, source version **unresolved**.
There are no lib-ublk throughput, latency or relative-performance claims here.
Missing canonical source prevents even pinning the subject of a measurement.

After source identity is resolved, use the same evidence requirements as the
[go-ublk benchmark method](/go-ublk/performance/): full source/backend SHA,
workload and tool versions, exact hardware and kernel configuration, negotiated
parameters, equivalent durability, raw machine-readable samples and independent
correctness results. Keep logs and failed samples. Link each reported value to
its exact workload row and evidence bundle.

Begin with a scratch-file integration that checks bytes and flush behavior before
measuring. Compare libraries only with equivalent backing storage, queue settings,
I/O sizes, caching and persistence policy. Record event-loop and callback modes,
CPU placement, warmup and repetitions. Avoid assigning timing differences solely
to the API when the runtime or backend changed too.

Do not import numbers from libublksrv, libublk-rs or go-ublk. A generic kernel
performance discussion is also not a measurement of this library. Until the
actual source and repeatable raw results exist, keep benchmark results absent.
