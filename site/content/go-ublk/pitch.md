---
title: "Why choose go-ublk?"
weight: 5
---

## The developer and the job

Choose go-ublk when your storage logic is already in Go and your concrete job is
to expose it as a Linux disk: a compressed local store, an offset-mapped remote
image, a RAM test fixture, or a snapshot view. Your users want normal block clients
and filesystems. They should not need a new file protocol just to read bytes.
The verified API below is the **b04d520** source snapshot, documentation edition
**2026-10-23**; it is not a promise about an unpinned future release.

The useful boundary is small. Implement ReadAt, WriteAt, Size, Flush and Close;
pass the Backend to DefaultParams and CreateAndServe. Those are ordinary Go
methods with positional offsets. You keep the data model, synchronization and
persistence policy. The library owns the kernel control protocol, io_uring queue
transport, tag reuse and device lifetime. The method definitions are in
[interfaces.go](https://gitlab.com/ehrlich-b/go-ublk/-/blob/b04d520a3f0fb6e4ddd825d52d78776f594a43a1/interfaces.go),
and the lifecycle is implemented in
[backend.go](https://gitlab.com/ehrlich-b/go-ublk/-/blob/b04d520a3f0fb6e4ddd825d52d78776f594a43a1/backend.go).

This is a useful integration point for a team that can test its mapping logic as
a Go package before introducing kernel state. The shipped compressed RAM and
snapshot labs do exactly that. They are reusable first steps in the
[walkthrough](/learn/walkthrough/), rather than a separate toy API you must later
throw away. Passing their tests does not certify the real-device path.

## What the API buys you

An offset-based interface lets a file-backed implementation use ReadAt and
WriteAt without shared seek state. The adapter checks counts and translates
errors before completing requests. Device parameters state block size, capacity,
cache policy and optional feature requests in one place. CreateAndServe combines
configuration and startup; Done and Err let your process observe queue failure.
Close handles shutdown ordering, while your code closes the backend afterwards.

When a five-method Backend is too narrow, use a Handler. It receives operation
flags, can defer completion, and can handle operations such as zoned I/O that a
simple byte store cannot express. That flexibility has a cost: exactly one
completion per request and correct ownership until completion become your
responsibility. A Handler is not a shortcut around flush or FUA semantics.

Pure Go is a verifiable packaging property here: go.mod pins x/sys, and the
repository implements its own rings and UAPI encoding. There is no cgo or
liburing dependency in this source baseline. `CGO_ENABLED=0` compilation is part
of the documentation check. This simplifies a Go application's build graph;
it does not establish a stable C ABI or a performance advantage over another
implementation.

## A concrete integration

Use the existing
[file exporter](https://gitlab.com/ehrlich-b/go-ublk/-/tree/b04d520a3f0fb6e4ddd825d52d78776f594a43a1/examples/ublk-loop)
as the complete integration example. `loop.go` opens a scratch file, uses
positional I/O and exposes Sync as Flush. `main.go` sets VolatileCache according
to its buffered or O_DSYNC mode, calls CreateAndServe, handles signals and queue
failure, calls Device.Close, and finally closes the backend. Follow the ownership
sequence, rather than copying just a constructor.

The same boundary can wrap a remote range API: ReadAt fetches the requested
range, WriteAt verifies a complete write, Size is the exported address space,
and Flush waits for the remote system's actual persistence boundary. That last
sentence is a design requirement, **not a claim that an arbitrary object store
supplies that contract**. Chunk locking, retries, idempotency, deadlines, durable
metadata and cache coherency still belong to your implementation.

Before attaching any kernel device, run the file backend tests and offline labs.
Then use a separately authorized disposable guest to verify negotiated features,
raw read/write/flush, failure handling and teardown. The
[guest handoff](/learn/walkthrough/#guest-handoff-requirements-still-to-execute)
records the evidence still missing for this edition.

## Alternatives and tradeoffs

| Alternative | Prefer it when | What you take on or give up |
|---|---|---|
| A regular file | Clients accept a file and need no block interface | Simplest lifecycle; no block-device export |
| Linux loop | The job is simply exporting a local file as a disk | Mature kernel path; no arbitrary Go request logic |
| An NBD implementation | The transport or clients require NBD | Different protocol and deployment; test its durability contract |
| FUSE | The abstraction is named files and directories | You implement filesystem operations instead of a block address space |
| A kernel driver | Kernel integration is a requirement | Kernel development and deployment responsibilities |
| Another ublk library | Your implementation language/runtime favors it | Compare real headers, lifecycle contracts and test evidence |

The kernel's [ublk overview](https://docs.kernel.org/6.12/block/ublk.html)
provides the framework context. Upstream libublksrv and libublk-rs are distinct
projects; [lib-ublk](https://gitlab.com/ehrlich-b/lib-ublk) is the universal ublk library with an experimental ABI 0.2.

## Limits you should decide on early

This baseline is Linux-only and uses ioctl-encoded ublk commands, requiring at
least Linux 6.4; a kernel version alone is insufficient capability validation.
The API is pre-1.0. Backend calls can overlap across queues and within a queue,
so a previously serial implementation needs a synchronization audit. The
backend's buffers are borrowed. The library does not close your backend, make
RAM persistent, invent a remote flush operation, or make replay-safe storage
out of non-idempotent writes. Recovery reissue can deliver a write again.

Choose bounded queues and buffers for the actual backend. Raising queue depth
also increases resource commitments and possible concurrent work. Inline changes
the scheduling model but does not remove concurrency across queues. An
application must monitor failures and preserve shutdown ordering; a destructor
or deferred cleanup alone does not cover a process killed before cleanup runs.

There is **no throughput or latency claim** in this pitch. The available evidence
supports API and packaging statements, plus device-free backend correctness.
Use the [benchmark method](/go-ublk/performance/) before making a measured
comparison. Read [contracts](/go-ublk/contracts/), [compatibility](/go-ublk/source-compatibility/)
and [operations](/go-ublk/source-operations/) before adopting the library.
