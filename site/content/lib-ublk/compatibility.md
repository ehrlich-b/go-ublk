---
title: "Compatibility and qualification"
weight: 30
---

ABI 0.2 supports privileged copy-mode queues: 1, 2, 4 or 8 queues, depths 1–128 and buffers from 4 KiB to 128 KiB in 4 KiB increments. Unsupported capabilities return `-EOPNOTSUPP`; bad input returns `-EINVAL`. Read back accepted values. Kernel-advertised flags do not mean that this library implements every feature.

The [status page](/status/) records the tested Debian kernel and the Ubuntu
cleanup failures. See the [qualification report](https://github.com/ehrlich-b/lib-ublk/blob/main/docs/QUALIFICATION.md)
for the workload and shutdown checks.

## Two-repository support map

This historical map records the source baselines assessed on November 13, 2026.
Its hashes identify the source contracts. No parity claim applies across the two
libraries. See [benchmark history](/benchmark/) for measured workloads.

<!-- support-map:start -->
| Repository / source commit | SDK source commit / contract SHA-256 | Release and source support | Qualification | Measurement | Released SDK artifact |
| --- | --- | --- | --- | --- | --- |
| [go-ublk](https://github.com/ehrlich-b/go-ublk) `87eb1114999e2b76b5832f493ebec122b8a63645` | `87eb1114999e2b76b5832f493ebec122b8a63645`; `backend.go` SHA-256 `c87ffefd08c6b2b8d0e12fc11fceade25738800e78d710b035352dc5a126b689` | Private candidate; release HOLD; Pure Go; experimental storage examples | 2026-11-13: required-unrun | 2026-11-13: required-unrun | 2026-11-13: required-unrun |
| [lib-ublk](https://github.com/ehrlich-b/lib-ublk) `6979ffb90f22aaf16d6d52b93adfdc48e5512d41` | `6979ffb90f22aaf16d6d52b93adfdc48e5512d41`; `src/ublk.h` SHA-256 `9194581b17981780a72b376e749401aa827f115522ff1b9cc546b7f6e2650ac9` | ABI 0.2 experimental; release HOLD; Privileged copy-only; no zero-copy support | 2026-11-13: required-unrun | 2026-11-13: required-unrun | 2026-11-13: required-unrun |
<!-- support-map:end -->

To audit this historical map from the go-ublk repository:

```sh
python3 -B scripts/desk/docs-check.py --support-map-only
```
