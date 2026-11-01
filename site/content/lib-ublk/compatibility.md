---
title: "Kernel compatibility"
weight: 30
---

[lib-ublk](https://gitlab.com/ehrlich-b/lib-ublk) is the universal ublk library: one stable C ABI in `ublk.h` callable from any language, with bindings for C++, Rust, Go (cgo), Python and Zig.

Consult the [source](https://gitlab.com/ehrlich-b/lib-ublk) for supported configurations. Validate feature negotiation and your workload on each target kernel; the kernel version alone does not establish support.
