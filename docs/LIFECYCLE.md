# START and DELETE outcome ownership

`Device.Start`, `Stop` and `Close` retain a receipt when their own control
operation outlives the caller. Operation name and device ID belong to the
receipt. A preliminary `GET_DEV_INFO` permission-probe timeout does not mean
that START, STOP or DELETE was submitted.

`Done` on a receipt means the transport returned. Only `Reaped` confirms a
final kernel CQE. An unreaped return remains uncertain, even when its transport
error is available. Reconciliation checks the receipt without waiting.

| Outcome | Next action and ownership |
| --- | --- |
| START pending or unreaped | Keep the Device, queues and char descriptor. Retry Start, Stop or Close to reconcile; no second START is submitted. Other mutations refuse. |
| START late success | Start adopts it and returns nil. Stop or Close adopts it, then sends STOP while queues can still drain I/O. The original Start context governs serving. |
| START late failure or reaped cancellation | Release only queues whose owners exited. Repeated Start returns the original error. Close completes cleanup and deletes the device. |
| STOP pending | Existing STOP behavior remains: queues and char descriptor stay owned; retry Stop or Close. |
| DELETE pending or unreaped | Queue cleanup already finished. Keep the Device as the identity/receipt owner and retry Close. Start, Stop and other mutations refuse. |
| DELETE late success | Close becomes closed without a second DELETE; subsequent Close returns nil. |
| DELETE final error after submission | Return `ErrDeleteOutcomeUnknown` with the original error. Repeated calls submit no control operation. Inspect kernel ownership and ID release before explicitly reusing that device number. |
| Error before mutation submission | Return the error and clean up acquired resources where safe. A later valid call may retry. |

Safe STOP reports `ErrDeviceBusy` only for a confirmed refusal. An unreaped
transport error carrying `EBUSY` still retains its pending receipt.

A cancelled DELETE can have removed its device before its wait ends. A reaped
negative CQE therefore proves completion, but does not establish that another
DELETE by number would address the same device. The handle conservatively
quarantines that outcome rather than deleting a possibly reused number.

`CreateAndServe` returns a non-nil Device together with an error when startup
cleanup cannot finish. Keep that handle and retry Close. A nil Device on failure
means this helper completed its cleanup. `DeleteDevice` and `DeleteDeviceAsync`
are management operations for devices this process does not own; they are not
reconciliation substitutes for Device.Close.

The public state stays `created` while START is uncertain and stays `created`
or `stopped` while DELETE is uncertain. These state strings do not assert a
kernel outcome. An unreaped transport failure may require external inspection;
repeated lifecycle calls cannot manufacture a missing CQE or free memory that
might still be owned by the kernel.

## Fixture scope

`make test-lifecycle-portable` executes the production lifecycle transition,
queue-owner acquisition, cleanup and supervision files with a platform-declaration
adapter. Fixtures own a real duplicated ordinary-file descriptor and model queue
mappings and control peers; they never open a ublk device, use io_uring, bind a
server or perform device cleanup. Linux root tests also exercise the real queue
configuration adapter through explicit acquisition doubles. Control tests check
private command-ring storage retention and exact receipt identity.

Portable fixtures establish userspace ownership invariants. Linux execution,
real io_uring cancellation, descriptor/mapping lifetimes on a kernel, and the
six-kernel acceptance matrix remain separate required gates. Cross-building a
test binary does not pass those gates.
