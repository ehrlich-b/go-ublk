---
title: "Installation and examples"
weight: 10
---

Build the Linux target from the [pinned source](https://gitlab.com/ehrlich-b/lib-ublk/-/tree/6979ffb90f22aaf16d6d52b93adfdc48e5512d41). The core build needs Zig 0.15.2; consumers of the resulting library do not. The install includes static and shared libraries, `ublk.h`, pkg-config and CMake metadata. C consumers include the header and link libublk.

From the repository root on 64-bit Linux, this source command builds the C RAM example into `.scratch/examples`:

```sh
nice -n 10 zig build --prefix .scratch/examples
```

The following source command exercises the RAM backend with sanitizers without opening a device:

```sh
nice -n 10 bash scripts/sanitize-ram.sh
```

For a real block device, use a suitable disposable Linux guest with ublk and io_uring URING_CMD support. This source command starts the volatile RAM server for ten seconds and creates a device; it was not run in the documentation check:

```sh
.scratch/examples/bin/ublk-ram --seconds 10
```

See [example commands and prerequisites](https://gitlab.com/ehrlich-b/lib-ublk/-/blob/6979ffb90f22aaf16d6d52b93adfdc48e5512d41/examples/README.md), including Rust and C++ tests. Toolchain baselines are C11, C++17, Rust 1.77, Go 1.20, Python 3.10 and Zig 0.15.2. Build requirements for particular examples can be newer. The RAM contents disappear when the server exits.
