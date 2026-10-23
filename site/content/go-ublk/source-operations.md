---
title: "Diagnostics and troubleshooting"
weight: 71
---

Edition **2026-10-23**, source **b04d520**. Start with the failure boundary.
The library is silent without an application-supplied Logger; capture management
errors and Device.Err as well as your backend's errors. The existing
[troubleshooting reference](/go-ublk/troubleshooting/) provides detailed symptoms.

| Symptom | Distinguish | Next evidence to collect |
|---|---|---|
| Source build fails | Wrong toolchain versus missing module | go version, go.mod/go.sum, module verification and full compiler error |
| Create fails before serving | Permission, missing driver, unsupported requested feature | Wrapped errno, requested flags, exact guest kernel/build |
| Clients hang after startup | Backend blocked, missing Handler completion, queue failure | In-flight operation IDs, goroutine stacks, Done/Err and queue logs |
| Readback mismatch | Offset mapping, buffer retention, racing chunk updates | Independent byte oracle, request range and concurrent operation history |
| fsync succeeds but data is lost | Dishonest cache flag or incomplete flush boundary | Observed FLUSH/FUA, backend Sync result and persistence witness |
| Shutdown does not finish | Open clients or incomplete work versus queue teardown error | Client close order, active requests, stop/delete outcomes |

Use the existing loop backend tests to separate file-mapping failures from kernel
transport problems. The offline compression demo checks bytes with a shadow
oracle; the snapshot playground compares forks and reference counts. Preserve
failing seeds and scratch artifacts. Never replace a failing integrity check with
a timing measurement or assume a lack of log output means success.

## Resource ownership during diagnosis

In an authorized disposable guest, record the ID/path allocated by your own
process. Close clients first, then Device.Close while the backend can still
serve, then Backend.Close. If cleanup fails, retain the exact ID, original error
and guest state. Do not apply `--del=all`, killall or a global device scan as
routine tutorial cleanup; they can affect resources owned by another program.
Offline checks in this edition never run a recovery/delete command.

## What a useful incident report contains

Include the source revision, versions from [installation](/go-ublk/source-installation/),
exact kernel and architecture, capability/parameter negotiation, backend cache
policy, request range and flags, first error and subsequent shutdown result.
Include a minimal reproducer with an independent expected-byte model. Redact
secrets from remote backend URLs. Attach device-free reproduction if available,
and state separately whether a disposable guest reproduction exists.

## Metrics are not an end-to-end benchmark

The default Backend observer times method calls. It does not measure filesystem
latency or the entire kernel-to-client round trip. A Handler bypasses that adapter
instrumentation. Histograms have coarse bucket boundaries; exported percentiles
are not raw per-operation samples. Use [benchmark methodology](/go-ublk/performance/)
for evidence suitable for a performance claim.
