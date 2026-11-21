---
title: "ublk: Linux block devices in userspace"
description: "Learn Linux userspace block devices, then choose a pure Go library or a Zig engine with a C ABI and seven language entrypoints."
---

A block device accepts reads and writes at numbered sectors. A filesystem can use
that device to store files and directories. With **ublk**, the Linux driver exposes
`/dev/ublkbN`, while a userspace process implements the storage behind it.

## How ublk works

There are two interfaces: the **control plane** manages the device, and the
**data plane** carries I/O requests between the kernel and the server.

### Create and start a device

The server sends commands to `/dev/ublk-control` to add a device and negotiate
queue count, queue depth and request-buffer limits. It sets device parameters,
including capacity and logical block size, prepares its I/O queues, then starts
the device. The kernel exposes `/dev/ublkbN` for applications and filesystems.
Stopping the device ends I/O; deleting it releases the device identity.

### Follow one request

In the traditional per-request protocol, each in-flight request occupies a slot
identified by a **queue ID and tag**:

1. An application issues a read or write to `/dev/ublkbN`. The block layer queues it.
2. The driver writes the operation, sector offset, length and buffer information
   into a shared descriptor. It completes an `io_uring` fetch command that the
   server left waiting on `/dev/ublkcN`.
3. The server reads the descriptor and handles the operation against its backend:
   for example, a file or an in-memory byte array.
4. The server submits `COMMIT_AND_FETCH_REQ` with the result. The driver completes
   the block request and arms the slot for another request.

On the copy path, WRITE bytes move into the server buffer before handling;
READ bytes move back when the result is committed. Zero-copy and batch modes
have different buffer and command rules; they depend on negotiated features.

A successful write completion does not by itself promise durable storage.
The backend must honor the flush and FUA guarantees it advertises, keep request
buffers valid while in use, and finish outstanding work before releasing resources.

Continue with [one request, end to end](/learn/one-request/), the
[architecture chapter](/guide/architecture/) and the [control and data plane guide](/guide/).
The upstream [Linux ublk documentation](https://docs.kernel.org/block/ublk.html)
describes the kernel interfaces. Kernel feature availability and library support
are separate questions; consult the [UAPI reference](/reference/uapi/) and
[compatibility evidence](/reference/matrix/).

## Our libraries

These libraries implement the userspace side of the ublk protocol. Your backend
supplies the storage behavior.

| Library | Application interface | Start here |
| --- | --- | --- |
| **go-ublk** | Pure Go, without cgo or liburing. Implement a `Backend` with read, write, size, flush and close methods, or handle raw requests with `Handler`. | [Documentation](/go-ublk/), [getting started](/go-ublk/getting-started/), [source](https://gitlab.com/ehrlich-b/go-ublk) |
| **lib-ublk** | A Zig core with an experimental C ABI through `ublk.h` and entrypoints for C, C++, Rust, Go (cgo), Python, Zig and lang. | [Documentation](/lib-ublk/), [installation and RAM example](/lib-ublk/installation/), [contracts](/lib-ublk/contracts/) |

Read [choosing a library](/learn/choose/) for alternatives and tradeoffs.

**go-ublk v0.3.0 is tagged on [GitLab](https://gitlab.com/ehrlich-b/go-ublk/-/tags/v0.3.0)** under the module path `ublk.ehrlich.dev/go-ublk`. The tag identifies `3cc01064d4b0a8a13387f2a9920e41cb2c9faf9c`. See the [release boundaries](/go-ublk/releases/) and [ownership contracts](/go-ublk/contracts/).

**lib-ublk uses an experimental, privileged copy-only ABI.** Its source is private, and the installation lesson remains pinned to [the documented source](/lib-ublk/installation/). A complete SDK and new guest results for the same candidate are still required. Read [compatibility and qualification](/lib-ublk/compatibility/) before choosing it.

The [October 10 benchmark report](/reference/benchmarks/) and
[kernel compatibility matrix](/reference/matrix/) record historical results
for their original revisions and dates.

## Continue reading

- [Learn how ublk works](/learn/): follow the request flow, then choose a library.
- [Offline walkthrough](/learn/walkthrough/): work through the existing file, compression and snapshot examples without creating a block device.
- [Protocol guide](/guide/): device lifecycle, I/O commands, buffer modes and feature negotiation.
- [Reference](/reference/): kernel UAPI, compatibility evidence and historical benchmarks.
- [Validation coverage](/learn/validation/): what the documentation checks establish and which device exercises remain unrun.
