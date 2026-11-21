---
title: "The universal ublk library"
weight: 5
---

Use lib-ublk when one block-device engine must be called from more than one language. Its Zig core and C ABI keep the protocol engine in one place: C uses `ublk.h`, while bindings expose it to C++, Rust, Go, Python, Zig and lang. Callers own their threads and event loops; the library does not start a hidden worker pool.

The tradeoff is a native library and an experimental ABI. ABI 0.2 can break, and the current engine supports privileged copy mode, not zero copy. Feature negotiation and qualification are narrower than the kernel's full UAPI. If a pure Go deployment matters more, choose [go-ublk](/go-ublk/pitch/); compare alternatives in [choose a tool](/learn/choose/).

The RAM example stores data only in memory. The null example returns zeros and discards writes. Neither is persistent. Begin with [installation](/lib-ublk/installation/) and review [contracts](/lib-ublk/contracts/) before using real data. Source: [README](https://gitlab.com/ehrlich-b/lib-ublk/-/blob/6979ffb90f22aaf16d6d52b93adfdc48e5512d41/README.md), documentation baseline 2026-11-04.
