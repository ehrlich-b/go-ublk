# Migrating from v0.2.0 to v0.3.0

Goroutine dispatch remains the default (`Inline: false`, zero `Dispatch`).
The primary Backend and Handler interfaces remain available. The Go minimum
remains 1.25; cross-compilation with Go 1.26.9 does not qualify that minimum.
Experimental APIs have no compatibility promise before v1.

## Request validation and capacity

The default path now rejects malformed or unrepresentable descriptors before
buffer access, backend calls, or zero-copy file submission. Ranges must fit the
negotiated device capacity and align to the logical block size; data and
integrity payloads must fit their mappings. Invalid descriptors fail with EIO
instead of reaching a backend or unsafe pointer. FLUSH is payload-free; it
does not require a valid data address or a nonzero sector count.

Capacity is frozen at Create/Recover. Changing Backend.Size alone no longer
widens accepted request bounds. Keep the backend able to serve the exported
size and use explicit Resize only under the restrictions below. Backends must
continue to tolerate concurrent calls up to the negotiated queue depth on
each queue; no new serialization is implied by the validator.

## Completion and buffers

Completion now claims a delivery before changing its result, zone-append LBA,
user-copy data or integrity data. Rejected duplicate or stale completions
cannot overwrite the accepted result or copy their buffers into another
delivery. Batch completions track generations across partial commits and
early fetches; a tag number alone does not identify a delivery.

`RequestHandlerFunc` receives a value bound to one delivery. `Complete` and
related checked methods return `ErrRequestCompleted`, `ErrStaleRequest` or
`ErrRequestBusy` when completion/access conflicts with ownership. Use
`WithBuffers` for scoped access, never retain its slices, and call Complete
only after WithBuffers returns. Do not complete from inside its callback.
Stop accessing buffers as soon as completion succeeds.

`Request`, its exported slices and `HandlerFunc` are deprecated, not removed.
Raw request pointers are recycled and remain unsafe after completion/reuse;
the library cannot revoke an escaped pointer or slice. Migration to handles
is additive rather than a source-breaking replacement of Handler.

## Synchronous Backend adapter

The adapter owns the delivery throughout the synchronous backend call,
result staging, and copy-out. It publishes one result even if the backend or
observer panics (EIO); a competing completion cannot alter that delivery.
Backends must not retain passed buffers after returning.

Short reads/writes still fail unless a full read returns io.EOF, which is
accepted. Plain backend syscall.Errno values still pass through on translating
kernels; full read/write completions use byte counts, range operations use 0.
FUA still selects FUABackend.WriteAtFUA, and FLUSH still calls Backend.Flush.
This is dispatch behavior, not certification against host power loss.

WRITE_ZEROES with FlagNoUnmap now calls the optional
`WriteZeroesNoUnmapBackend.WriteZeroesNoUnmap` method. Without that interface,
it returns EOPNOTSUPP **before** invoking the flag-less WriteZeroes method;
v0.2.0 could silently deallocate that range. Implement the optional method
or use Handler/RequestHandlerFunc with allocation-preserving zeroing if
NOUNMAP success is required. The loop method writes zeros while retaining
allocation. Ordinary zeroes without the flag may still punch holes. In zero-copy mode ZERO_RANGE preserves allocation; if the
filesystem rejects it, NOUNMAP returns EOPNOTSUPP rather than falling back
to PUNCH_HOLE. The rejected request must leave allocation unchanged; checking
only zero bytes is insufficient qualification.

## Control timeouts and constructor ownership

A STOP timeout no longer means the device definitely continues serving
normally: the command can succeed later. Stop/Close retain the exact receipt,
queues and char fd until a final kernel result is reaped. Resize, Detach and
shared-memory registration changes refuse unresolved STOP outcomes. Retry
Stop/Close to reconcile; do not issue a conflicting mutation or free backend
resources while the outcome is pending. Reaped cancellation permits retry;
an unreaped transport failure remains uncertain even when its wait returns.

START_DEV and END_USER_RECOVERY now follow the same retention rule. Retry
Start, Stop or Close to reconcile the original activation without resubmitting
it. A retry of Start adopts a late success and keeps the original serving
context, including cancellation during the startup wait. Stop/Close drain a
late success through still-serving queues. A final activation failure is
reported by the first reconciliation call; Close can finish safe cleanup in
that same call while returning the failure. Retry Close if resources remain.
Queue-abandonment errors are now returned.

DEL_DEV now retains its exact receipt too. Only Close reconciles it; Stop,
Start and other mutations refuse the pending DELETE. A late successful DELETE
closes the owner without sending another command. An unreaped transport error
stays pending. A final DELETE error after submission returns
`ErrDeleteOutcomeUnknown` and quarantines the handle: DELETE may have removed
its target before cancellation, and that ID may already name another device.
Repeated Close returns the same cause without resubmission. Inspect the specific
kernel identity before deciding further cleanup; do not switch to DeleteDevice
or DeleteDeviceAsync to retry this handle. A proven failure before mutation
submission (controller acquisition or permission probe) still permits retry.

Check the Device return value on **every** CreateAndServe/Recover error.
CreateAndServe attempts Close after a Start error: if cleanup succeeds it
returns nil and the original error; otherwise it returns the Device and both
errors. Recover returns a Device on errors after acquiring queues, including
END_USER_RECOVERY failure. A non-nil error Device is a cleanup owner, not a
successful server. Keep its backend/fds/shared regions alive and retry Close
until it succeeds or reports ErrDeleteOutcomeUnknown, which requires identity
inspection instead of another deletion. Close on that recovery owner deletes
the kernel device.
For applications that must preserve a failed recovery registration, isolate
the attempt in a server process and arrange takeover; do not treat Close as
Detach.

For example, the error branch must preserve the owner if cleanup fails:

```go
device, err := ublk.CreateAndServe(ctx, params, options)
if err != nil {
    if device != nil {
        // Keep device and backend in application-owned cleanup state.
        // Retry device.Close(); release backend only after success.
        retainForCleanup(device, backend)
    } else {
        // This attempt has no remaining backend users.
        backend.Close()
    }
    return err
}
```

An unresolved receipt can retain resources indefinitely; there is no automatic
cleanup-completion callback. Done/Err report serving state, not permission to
free retained storage. A queue that cannot exit keeps its mappings and char
fd; never release backend storage merely because Close returned an error.
The loop example closes its file only after successful Close/Detach and exits
nonzero on failure/timeout; inspect the reported device before targeted cleanup.

Known limit: errors before serving queues are acquired can leave a registered
device when a best-effort DEL_DEV fails (Create parameter negotiation) or a
START_USER_RECOVERY outcome is uncertain. No backend requests were started by
that attempt, but nil Device is not a guarantee of no kernel registration.
Inspect the specific ID through discovery/control tools; do not delete all
devices. These control-registration cases remain a follow-up qualification
item, distinct from the repaired loss of a serving cleanup owner.

## Resize disposition and guard limits

Concurrent Resize remains unsupported for v0.3.0. The known publication gap
is retained with an explicit caller-quiescence requirement: UPDATE_SIZE makes
kernel capacity visible before each queue's cached bound changes. During grow,
a valid new-range request can be rejected with EIO without reaching the
backend, and queue limits can temporarily differ. The validator witness proves
rejection under the stale bound; real-kernel reachability of that schedule is
unverified. Simply reversing the assignments would mishandle shrink, command
failure and uncertain outcomes, so no ordering-only fix is claimed.

- Quiesce every source of I/O, including other processes, mounts and openers,
  and drain outstanding requests before calling Resize. The Device mutex and
  pending STOP/activation guards serialize lifecycle operations; they do not
  stop the kernel delivering I/O. A mounted filesystem requires its own
  coordinated resize procedure; this API does not perform it.
- Grow backend capacity before Resize, keep I/O quiesced through successful
  return, then expose the new range. Change filesystem geometry separately.
- For shrink, keep backend storage for the old size until old-range requests
  have drained; reduce backend storage only after Resize succeeds. Resize
  does not itself join backend calls or validate that the backend was resized.
- Any Resize error can have an uncertain UPDATE_SIZE outcome. Keep I/O
  quiesced and preserve backend storage sufficient for both sizes, then
  Stop/Close and recreate at a known size. Do not resume the old configuration
  solely because Resize returned an error.

The forge smoke checks resize after return with no concurrent I/O. It does
not qualify online resize; that needs a controlled control/queue interleaving
covering grow, shrink, failure and late success before the restriction can lift.

## Dispatch and source compatibility

Adding DeviceParams.Dispatch changes the struct's field count: old unkeyed
literals may no longer compile. Use keyed literals or DefaultParams. No field
was removed from the primary Backend/Handler interfaces.

Explicit Inline overrides Dispatch. Zero Dispatch is goroutine dispatch.
Auto/Adaptive require an audited NonBlocking declaration, including synchronous
observers in a Backend adapter; user-copy remains asynchronous in automatic
modes. Pool has workers per tag; adaptive can still allocate under load. These
opt-in modes, RequestHandle/RequestHandlerFunc, WriteZeroesNoUnmapBackend,
NonBlockingDeclarer and the
advanced APIs marked experimental in docs/FEATURES.md remain experimental.
Zero copy bypasses handler scheduling. Retain the default unless the selected
mode has been measured and qualified for the application's backend/workload.
