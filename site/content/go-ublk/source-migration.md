---
title: "Release and migration checklist"
weight: 81
---

Edition **2026-10-23** targets source **b04d520**, with API history in the existing
[release notes](/go-ublk/releases/). This is a reproducible documentation baseline,
not a newly published package release. The API is pre-1.0; source compatibility
and persistent backend-format compatibility are different questions.

## Moving from the older scheduling model

The v0.2.0 history changes Backend scheduling to concurrent calls within a queue.
Audit shared seek offsets, scratch buffers, chunk caches, metadata mutations and
flush barriers. A backend that happened to work with one inline queue can fail
under the current defaults. Inline can restore queue-local serial execution but
does not serialize different queues or establish cross-queue ordering.

Re-check application shutdown code. Context cancellation now uses graceful stop;
still call Close to delete registration, then close the backend. Keep backend
resources alive until device work is finished. Audit error handling for Done and
Err so a dead queue cannot leave a supervisor believing the service is healthy.

## Releasing an application using this library

Pin the source and dependency checksums; compile all examples and your backend;
run independent read/write, boundary, concurrency and injected-error checks.
Then obtain real-kernel evidence on the exact intended kernels for cache flags,
FUA/flush, recovery, stop under load and owned-device cleanup. Record tests that
were skipped. An offline success is not a substitute for those release gates.

## Storage formats and rolling replacement

The library's device recovery does not migrate a backing store's format. Save
format versions, capacity, logical block size, compression settings and recovery
metadata with your storage. Test opening an old image with the new binary and
refuse an unsupported format before serving. Keep a verified backup and rollback
plan; a binary rollback alone cannot reverse an on-disk format change.

Detach/recover handoffs require an explicitly recoverable device and compatible
new server settings. Reissue can repeat a write; validate idempotency and replay
semantics. Treat a failed handoff as a storage incident, not permission to delete
a device that still has clients. This edition has no newly executed guest upgrade
receipt and makes no rolling-upgrade guarantee beyond the documented API.
