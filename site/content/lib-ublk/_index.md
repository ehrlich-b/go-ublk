---
title: "lib-ublk"
description: "One Linux ublk engine with a C ABI and language bindings."
weight: 25
nolist: true
---

lib-ublk is not public yet: there is no repository or release to download
today. These pages describe the library, which is meant to serve block devices
from more than one language: it handles the ublk request protocol while your
application supplies the storage backend. ABI 0.2 is experimental and uses
privileged copy-mode queues.

- [Quickstarts](/quickstart/) and [installation](/lib-ublk/installation/)
- [API contracts](/lib-ublk/contracts/) and [diagnostics](/lib-ublk/diagnostics/)
- [Kernel status](/status/) and [benchmarks](/benchmark/)

The [Go binding](/lib-ublk/bindings/go/) uses cgo. For a pure-Go library, see
[go-ublk](/go-ublk/), which you can use today.
