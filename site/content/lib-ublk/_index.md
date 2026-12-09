---
title: "lib-ublk"
description: "One Linux ublk engine with a C ABI and language bindings."
weight: 25
nolist: true
---

Use lib-ublk to serve block devices from more than one language. The library
handles the ublk request protocol while your application supplies the storage
backend. ABI 0.2 is experimental and uses privileged copy-mode queues.

- [Quickstarts](/quickstart/) and [installation](/lib-ublk/installation/)
- [API contracts](/lib-ublk/contracts/) and [diagnostics](/lib-ublk/diagnostics/)
- [Kernel status](/status/) and [benchmarks](/benchmark/)

The [Go binding](/lib-ublk/bindings/go/) uses cgo. For a pure-Go library, see
[go-ublk](/go-ublk/). [View lib-ublk on GitHub](https://github.com/ehrlich-b/lib-ublk).
