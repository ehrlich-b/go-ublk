---
title: "Install lib-ublk"
weight: 10
---

lib-ublk is not public yet, so there is nothing to install today. There is no
repository, source archive or SDK to download.

The SDK is planned to carry the headers in `include/`, static and shared
libraries in `lib/`, and pkg-config and CMake metadata. When it is released,
use headers and bindings from the same release as the library, and a disposable
Linux VM with a [qualified kernel](/status/) for a first RAM device.

To serve a block device from Go today, [install go-ublk](/go-ublk/getting-started/).
