---
title: "API and ownership"
weight: 20
---

[lib-ublk](https://gitlab.com/ehrlich-b/lib-ublk) is the universal ublk library: one stable C ABI in `ublk.h` callable from any language, with bindings for C++, Rust, Go (cgo), Python and Zig.

The public interface is declared in `ublk.h`. Consult the [source](https://gitlab.com/ehrlich-b/lib-ublk) for exact declarations, buffer lifetimes, concurrency, error handling and shutdown contracts before integrating.
