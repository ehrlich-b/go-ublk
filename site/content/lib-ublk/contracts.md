---
title: "API and ownership"
weight: 20
---

The [public header](https://gitlab.com/ehrlich-b/lib-ublk/-/blob/6979ffb90f22aaf16d6d52b93adfdc48e5512d41/src/ublk.h) is the authority for ABI 0.2. Functions return zero or negative Linux errno, except the version query. Zero-initialize records and set their size and version. Unknown versions, flags and nonzero reserved fields are rejected; output records remain unchanged on error.

## Lifecycle

Serialize control operations. Open control, query features, add a device, set parameters, open and prime every accepted queue, then start. Read back accepted geometry: the kernel may clamp the request. Queue owners must continue driving progress during start and stop. Stop drains requests; only then close queues, delete the device and close handles. Closing does not silently stop or delete a live device.

Each queue belongs to one fixed Linux thread from open to close. Only wake is cross-thread safe; prevent wake racing destruction. Step returns request tokens; inspect each request, finish backend work and complete it. A successful completion invalidates borrowed data immediately; an error leaves ownership with the caller. Never retain a buffer after completion. Reads and writes require full byte counts or an error; range operations complete with zero bytes.

For an event loop, register both borrowed readiness fds, step and handle work, then prepare to wait and sleep only if permitted. Do not close or reconfigure those fds. A timeout does not cancel control work: reconcile pending operations before another mutation. See [diagnostics](/lib-ublk/diagnostics/).
