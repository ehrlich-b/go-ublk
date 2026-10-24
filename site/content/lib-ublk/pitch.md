---
title: "lib-ublk: adoption case to verify"
weight: 5
---

## Intended developer and concrete job

The proposed audience is a storage developer evaluating the specifically named
lib-ublk project as an adapter between existing storage logic and Linux ublk.
The concrete job is the same as the Go lesson: serve an offset-addressable image
as a disk while retaining the application's data mapping and persistence policy.
This is an **adoption hypothesis**, not a verified claim about lib-ublk's language
or API. Source identity is unresolved as of **2026-10-23**.

A useful library for this job would let the developer spend effort on storage
invariants rather than repeatedly implementing queue/tag management, capability
negotiation and ordered shutdown. That is the value proposition to test in the
canonical implementation. It must be demonstrated by real declarations and call
paths. The name “lib” does not prove a C interface, a shared object, a stable ABI,
liburing usage or any relation to the Go module.

## What would make the API help

Look for a clear registration boundary for request handling, explicit buffer
lifetimes, a supported way to surface asynchronous failure, and a shutdown
operation that keeps request handling alive while the kernel drains. For each,
record the exact declaration and the implementation location that enforces it.
If the application owns a ring or worker thread, show how that ownership fits the
application's event loop. If the library owns them, identify failure and join
semantics. Neither model can be inferred without source.

Flush/FUA handling matters more than a convenient “start” call. An adoption case
must show how the API expresses write-cache policy, how the backend receives
persistence requests, and how an error reaches the block client. A beautiful
callback wrapper that cannot express the storage system's durability boundary is
not sufficient evidence of fit.

## Integration example still required

The intended integration is a scratch-file exporter: allocate a private file,
register positional reads and writes, map flush to its persistence operation,
start one owned device, compare an aligned pattern after writing it, then drain
and release only that device and file. At present this is a **scenario**, not
compilable lib-ublk code. No guessed callback names or constructor signatures
are supplied. The canonical project's own minimal example should become the
starting point, pinned and checked against the public interface.

For comparison, the [go-ublk file exporter](/go-ublk/pitch/#a-concrete-integration)
is a real compiled integration. It demonstrates the job, but it cannot establish
lib-ublk API equivalence, source compatibility, ownership or ABI. A wrapper around
one library is not automatically a drop-in replacement for another.

## Alternatives and tradeoffs

First decide whether you need a block device at all. A regular file avoids a
server lifecycle. A kernel loop device suits a simple local file mapping. FUSE
suits named file operations. NBD may fit an existing remote protocol. A ublk
library is attractive when the storage engine needs programmable block behavior
and Linux-specific deployment is acceptable.

Between libraries, compare your actual implementation language, runtime/event-loop
fit, dependency burden, public interface, error model, release policy and test
coverage. The [go-ublk pitch](/go-ublk/pitch/) offers verified Go source facts.
Upstream [ublksrv](https://github.com/ublk-org/ublksrv) and
[libublk-rs](https://github.com/ublk-org/libublk-rs) are separately named
alternatives, not evidence about this lib-ublk project. No speed, language or
binary-compatibility ranking is supported here.

## Decision and limitations

Do not adopt on this pitch alone. Canonical source, installation, exact symbols,
license, supported kernels and release/ABI policy remain unknown. That blocks
both a source-backed recommendation and the promised compiled integration.
The remaining pages make those evidence gaps explicit. Completing them requires
source inspection, executable examples, owned-device guest validation and an
independent assessment. No performance figure is available or invented.
