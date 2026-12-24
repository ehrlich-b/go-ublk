---
title: "go-ublk"
description: "A pure-Go library for serving Linux block devices without cgo or liburing."
weight: 20
nolist: true
---

Implement a `Backend` with read, write, flush, size and close methods, or use
a `Handler` to work with individual requests. go-ublk manages the kernel
protocol and I/O queues.

From your application's Go module directory:

```sh
go get ublk.ehrlich.dev/go-ublk
```

- [Getting started](/go-ublk/getting-started/) walks through a RAM disk and a file-backed device.
- [API reference](https://pkg.go.dev/ublk.ehrlich.dev/go-ublk) documents the released package, and [API additions on main](/go-ublk/api/) what came after it.
- [Releases](/go-ublk/releases/) and the [kernel matrix](/reference/matrix/) record version and kernel coverage.

For the native library's Go binding, not public yet, see [lib-ublk for Go](/lib-ublk/bindings/go/).
