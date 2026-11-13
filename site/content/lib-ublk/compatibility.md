---
title: "Compatibility and qualification"
weight: 30
---

ABI 0.2 supports privileged copy-mode queues: 1, 2, 4 or 8 queues, depths 1–128 and buffers from 4 KiB to 128 KiB in 4 KiB increments. Unsupported capabilities return `-EOPNOTSUPP`; bad input returns `-EINVAL`. Read back accepted values. Kernel-advertised flags do not mean that this library implements every feature.

[Qualification](https://gitlab.com/ehrlich-b/lib-ublk/-/blob/6979ffb90f22aaf16d6d52b93adfdc48e5512d41/docs/QUALIFICATION.md) records historical runs, not a qualification of this checkout:

| Revision | Kernel | Result |
| --- | --- | --- |
| `ee36776` | Debian 6.12.111 | 33/33 stages; RAM, queues 1/2/4/8 and 100 four-queue lifecycles. |
| `ee36776` | Ubuntu 6.8 | 31/33; two dmesg tooling failures. |
| `972b11b` | 6.8, 6.12, 7.0, 7.2.6, 7.2.9, 7.3-rc3 | Device stages passed; 33/33 on 6.8 and 6.12. |
| `2f0303c` | Debian 6.12 | C++, Zig and Rust RAM; 39/39 stages. |

Go and Python real-kernel binding stages were pending in that record. Other kernels and the current revision need their own tests; backports and configuration matter. Missing tools and skips are not passes. See the source qualification record and kernel audit for limits.

## Two-repository support map

Baseline reviewed 2026-11-13. These are separate repositories, pinned below;
source support is not release qualification. SDK source commit means the same
revision as its implementation. Contract SHA-256 hashes the linked source file
(`backend.go` for the Go backend contract, `ublk.h` for the C ABI), not a built
SDK archive or the complete API. Released SDK artifact digests are
**required-unrun** because no accepted same-head artifact is supplied.

<!-- support-map:start -->
| Repository / source commit | SDK source commit / contract SHA-256 | Release and source support | Qualification | Measurement | Released SDK artifact |
| --- | --- | --- | --- | --- | --- |
| [go-ublk](https://gitlab.com/ehrlich-b/go-ublk/-/tree/87eb1114999e2b76b5832f493ebec122b8a63645) `87eb1114999e2b76b5832f493ebec122b8a63645` | `87eb1114999e2b76b5832f493ebec122b8a63645`; [backend.go](https://gitlab.com/ehrlich-b/go-ublk/-/blob/87eb1114999e2b76b5832f493ebec122b8a63645/backend.go) SHA-256 `c87ffefd08c6b2b8d0e12fc11fceade25738800e78d710b035352dc5a126b689` | Private candidate; release HOLD; Pure Go; experimental storage examples | 2026-11-13: required-unrun | 2026-11-13: required-unrun | 2026-11-13: required-unrun |
| [lib-ublk](https://gitlab.com/ehrlich-b/lib-ublk/-/tree/6979ffb90f22aaf16d6d52b93adfdc48e5512d41) `6979ffb90f22aaf16d6d52b93adfdc48e5512d41` | `6979ffb90f22aaf16d6d52b93adfdc48e5512d41`; [src/ublk.h](https://gitlab.com/ehrlich-b/lib-ublk/-/blob/6979ffb90f22aaf16d6d52b93adfdc48e5512d41/src/ublk.h) SHA-256 `9194581b17981780a72b376e749401aa827f115522ff1b9cc546b7f6e2650ac9` | ABI 0.2 experimental; release HOLD; Privileged copy-only; no zero-copy support | 2026-11-13: required-unrun | 2026-11-13: required-unrun | 2026-11-13: required-unrun |

<!-- support-map:end -->

No parity claim is made for features, release readiness, durability, throughput
or latency. lib-ublk ABI 0.2 is experimental and privileged copy-only. Its Go
binding uses cgo; go-ublk is a separate pure Go implementation. Supported source
interfaces and offline fixture passes do not establish a supported kernel or
an accepted release. Each required-unrun cell is dated at this baseline and
requires receipts for that row's exact source and SDK revision on a suitable
host; old runs never fill those cells.

The [Go private candidate](https://gitlab.com/ehrlich-b/go-ublk/-/blob/87eb1114999e2b76b5832f493ebec122b8a63645/docs/release/CANDIDATE.md)
and [qualification obligations](https://gitlab.com/ehrlich-b/go-ublk/-/blob/87eb1114999e2b76b5832f493ebec122b8a63645/docs/release/QUALIFICATION.md)
remain on HOLD. The [lib-ublk qualification record](https://gitlab.com/ehrlich-b/lib-ublk/-/blob/6979ffb90f22aaf16d6d52b93adfdc48e5512d41/docs/QUALIFICATION.md)
is historical, with Go and Python device stages pending. Neither qualifies the
other repository or a newer revision.

[Historical measured observations](/reference/benchmarks/) are dated
2026-10-10 and identify older sources; they are not measurements of either row
above. The [lib-ublk benchmark limits](/lib-ublk/benchmarks/) describe copy-mode
constraints. Synthetic planner/report fixtures test validation only and must
never be labelled measured or used for a speed promise. A new measurement
needs exact source and SDK hashes, host/kernel and workload details, matching
semantics, raw results and correctness receipts. Missing evidence stays
required-unrun; it is neither a zero result nor an unsupported feature.

For an offline inventory audit from the go-ublk checkout (no kernel operations):

```sh
nice -n 10 python3 -B scripts/desk/docs-check.py --support-map-only
```
