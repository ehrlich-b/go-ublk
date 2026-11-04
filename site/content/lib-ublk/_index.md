---
title: "lib-ublk"
weight: 25
---

The universal ublk library gives applications a common C ABI and language bindings for userspace block devices. **ABI 0.2 is experimental** and can change; the current engine is copy-only. It is not a promise of stable binary compatibility or durable storage.

Start with the [adoption case](/lib-ublk/pitch/) and [installation and RAM example](/lib-ublk/installation/). Before integrating, read the [ownership contracts](/lib-ublk/contracts/), [compatibility](/lib-ublk/compatibility/), [diagnostics](/lib-ublk/diagnostics/), [migration](/lib-ublk/migration/) and [benchmark evidence](/lib-ublk/benchmarks/).

The [source repository](https://gitlab.com/ehrlich-b/lib-ublk) includes C, C++, Rust, Go, Python and Zig examples. The Go binding uses cgo; for a pure Go implementation see [go-ublk](/go-ublk/pitch/).
