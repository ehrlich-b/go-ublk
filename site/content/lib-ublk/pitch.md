---
title: "lib-ublk: adoption case"
weight: 5
---

[lib-ublk](https://gitlab.com/ehrlich-b/lib-ublk) is the universal ublk library: one stable C ABI in `ublk.h` callable from any language, with bindings for C++, Rust, Go (cgo), Python and Zig.

Use the C ABI to integrate a userspace block device with an application in your language. Evaluate the public interface, ownership rules and supported kernels against your storage and durability requirements. See the [source](https://gitlab.com/ehrlich-b/lib-ublk) for current examples and releases.
