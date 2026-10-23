---
title: "API and ownership verification"
weight: 20
---

Status **INCOMPLETE**, edition **2026-10-23**, source version **unresolved**.
The table below is a source-inspection plan, not a claim that these entry points
exist. No function names, object layouts or callback signatures are verified.

| Contract | Inspect in canonical source | Execute to confirm |
|---|---|---|
| API | Public declarations, options, opaque/public objects | Compile the project's smallest complete client |
| Lifecycle | Allocate/configure/start/stop/delete call paths and unwind labels | Inject each startup failure and verify no owned resources remain |
| Concurrency | Worker/ring ownership, callback dispatch, locking and memory ordering | Concurrent histories and race checks appropriate to the language |
| Errors | Errno/result mapping, async terminal errors, callback failures | Inject short transfers, unsupported ops and backing-store failures |
| Buffers | Allocation, registration, borrowing and release point | Verify late work cannot use a recycled tag's data |
| Handles | FD/object retention, close/join behavior and backend ownership | Stop under active I/O, close clients and observe exact cleanup |
| Durability | Cache advertisement and FLUSH/FUA dispatch | Observe persistence operations and propagate their failures |

For every documented guarantee, cite the full source SHA and declaration plus the
implementation path. Distinguish “caller must” from “library guarantees.” Check
whether cancellation drains work or aborts it; whether shutdown is idempotent;
and whether callbacks can complete asynchronously or re-enter management methods.
None of those answers follows from the generic kernel protocol.

Use [the request lesson](/learn/one-request/) to frame questions, but do not copy
go-ublk's Complete contract onto another library. Its method names and exactly-once
panic behavior are specific to that Go implementation. The actual lib-ublk
interface and ABI must determine the final examples and contracts.
