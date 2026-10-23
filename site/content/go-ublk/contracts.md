---
title: "API, ownership and failure contracts"
weight: 41
---

Contract version: **b04d520**, edition **2026-10-23**. See the pinned
[interfaces](https://gitlab.com/ehrlich-b/go-ublk/-/blob/b04d520a3f0fb6e4ddd825d52d78776f594a43a1/interfaces.go),
[requests](https://gitlab.com/ehrlich-b/go-ublk/-/blob/b04d520a3f0fb6e4ddd825d52d78776f594a43a1/request.go)
and [adapter](https://gitlab.com/ehrlich-b/go-ublk/-/blob/b04d520a3f0fb6e4ddd825d52d78776f594a43a1/internal/queue/adapter.go).
These are Go source contracts, not a foreign-function ABI.

## API and lifecycle

Exactly one of DeviceParams.Backend and Handler is required; a Handler also
needs an explicit Size. DefaultParams supplies ordinary defaults for a Backend.
Create configures a device; Start begins serving. CreateAndServe combines those
steps. Context cancellation initiates graceful stopping. Done closes when serving
ends; Err reports why it failed. Close drains/stops, joins and deletes resources.
Stop alone does not delete registration. Detach deliberately keeps recoverable
kernel state and therefore has a different ownership outcome from Close.
See [lifecycle](/go-ublk/lifecycle/) for method details.

## Concurrency and ownership

| Resource | Caller responsibility | Release boundary |
|---|---|---|
| Backend object/file | Synchronize reads, writes, flushes and storage metadata | Close it after the device has finished closing |
| Backend method slice | Use synchronously, never retain | Method return |
| Handler Request and Data | Complete exactly once; preserve bytes until completion | Any Complete method |
| Independent async copy | Allocate and own it explicitly | Your operation's lifetime |
| Registered zero-copy file | Keep descriptor and capacity valid | Device queues have stopped using it |

By default each request gets a goroutine, up to queue depth per queue. Inline
runs work on queue threads; different queues can still call the same backend
concurrently. Locks should protect the storage invariant, not just each call's
local variables. Flush must account for writes that the advertised persistence
contract requires it to cover; a shared cache needs a defined ordering boundary.
Do not close a file while a request still uses it. The Device never closes the
Backend on your behalf. Creation failure does not transfer backend ownership.

## Errors and completion

ReadAt/WriteAt return a count within the supplied slice and an error explaining
short transfers. The adapter accepts a full read accompanied by io.EOF; it
rejects a short nil-error read or write. Never acknowledge unwritten bytes.
A Handler's Complete reports full success for data operations; CompleteN permits
partial reads, while other short data transfers fail. Double completion panics;
failing to complete retains work and can prevent shutdown.

Request failures pass syscall errno values through where supported, map deadline
errors to ETIMEDOUT and unsupported errors to EOPNOTSUPP; unknown errors become
EIO. Kernel block-status conversion can reduce the detail visible to clients.
Management calls return errors: use errors.Is/As and the exported structured
Error fields, IsCode or IsErrno instead of matching a message string. Log the
operation, device ID, queue and underlying errno. Check Err when Done closes.
A successful Create does not prove a later backend call will succeed.

## Durability and optional operations

VolatileCache and EnableFUA are promises. Ordinary Flush must reach the backend's
stable-storage boundary. Native FUA needs FUABackend.WriteAtFUA, a Handler that
honors FlagFUA, or the supported file zero-copy path. A plain Backend does not
advertise native FUA simply because EnableFUA was requested. Discard is advisory;
WriteZeroes must actually return zeros on later reads. Do not treat them as
interchangeable without the relevant backend guarantee.

## Recoverable state

Recovery reissue requires duplicate-safe writes and consistent backend metadata.
Recovering a kernel device is not recovery of a compressed index, transaction log
or remote connection. Keep persistent format/version information separately and
validate it before accepting I/O. The snapshot playground is intentionally
in-memory and does not establish a recoverable format. See
[release and migration](/go-ublk/source-migration/) and
[operations](/go-ublk/source-operations/).
