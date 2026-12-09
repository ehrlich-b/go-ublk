---
title: "Why use ublk?"
navTitle: "Why ublk"
description: "Expose your own storage backend as a Linux block device."
weight: 1
nolist: true
---

Use ublk when a filesystem or application needs a block device and you want to
control how its storage works. You can prototype a disk in memory, serve an
image file, or implement a storage policy such as compression or snapshots.
Your program can use ordinary userspace debuggers and language tools.

## What happens to a write?

Linux exposes `/dev/ublkbN`. When an application writes to it, the ublk driver
delivers the request to a userspace server via io_uring. The server writes to
its backend and reports the result, and the kernel completes the original I/O.
The same interface carries reads and flushes. The backend supplies the
durability guarantees it advertises.

Follow [one request end to end](/learn/one-request/) or read the
[kernel interface guide](/guide/architecture/) for the queue and buffer details.

## Choose a library

- [lib-ublk](/lib-ublk/) provides a C ABI and bindings. Start with the [language picker](/quickstart/).
- [go-ublk](/go-ublk/) implements the protocol in pure Go. Use it for a Go-native backend without cgo.

For other options, see [choosing a block-device tool](/learn/choose/). Check
[qualification by kernel](/status/) before running a real device.
