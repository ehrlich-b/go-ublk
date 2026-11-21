---
title: "lib-ublk"
weight: 25
---

The universal ublk library gives applications a common C ABI and language bindings for userspace block devices. **ABI 0.2 is experimental** and can change; the current engine is copy-only. It is not a promise of stable binary compatibility or durable storage.

Start with the [adoption case](/lib-ublk/pitch/) and [installation and RAM example](/lib-ublk/installation/). Before integrating, read the [ownership contracts](/lib-ublk/contracts/), [compatibility](/lib-ublk/compatibility/), [diagnostics](/lib-ublk/diagnostics/), [migration](/lib-ublk/migration/) and [benchmark evidence](/lib-ublk/benchmarks/).

The Zig core exposes seven language entrypoints: C through `ublk.h`, and bindings for C++, Rust, Go, Python, Zig and lang in the [source repository](https://gitlab.com/ehrlich-b/lib-ublk). The Go binding uses cgo; for a pure Go implementation see [go-ublk](/go-ublk/pitch/).

Release status reviewed **2026-11-14**: a complete packaged SDK and new guest results for the same frozen candidate remain outstanding. Source integration and device-free checks do not qualify a release. The commands and ABI details in this guide retain their explicit [source pin](/lib-ublk/installation/); see the [qualification boundary](/lib-ublk/compatibility/) before using newer source.
