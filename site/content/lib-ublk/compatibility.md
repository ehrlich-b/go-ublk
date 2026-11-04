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
