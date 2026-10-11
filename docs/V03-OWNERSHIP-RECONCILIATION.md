# v0.3 retained control ownership reconciliation

Pinned inputs: v0.3 `04d2988d7a95fe582b7b06a27edd6e9fa51379f0`,
W6 pending `cba8dc271d63d478c625c937d225c60fbf7234b5`.
Their common ancestor is `77b8be0b0b01dfd9be08189dc6e3c5ce6a0d9df0`.
Only the retained lifecycle family is imported; unrelated W6 measurement,
site, release and batch-copy work is excluded. No upstream was fetched.

## Map recorded before integration

| Operation/resource | v0.3 baseline | W6 pending pin | Intended single owner and baseline assertion |
| --- | --- | --- | --- |
| Constructor returned owner | `closeFailedConstructor` returns Device on incomplete cleanup; errors.Join preserves causes | `startCreatedDevice` returns Device unless cleanup reached Closed | Constructor transfers Device to caller on incomplete cleanup; never closes caller backend. `TestFailedConstructorPendingActivationOwnsCleanup`, `TestFailedConstructorRetainsOwnerWhenCleanupControllerFails` |
| START / late success | `pendingActivation`, Stop/Close reconcile; late success gets background supervision | exact START identity, original serving context, Start/Stop/Close adopt without resubmission | Device retains queues, char fd and receipt; controller retains control storage. `TestLifecyclePendingStartReconcilesWithoutDuplicate`; v0.3 constructor cases |
| STOP / drain | retained STOP; queues serve until final success | exact STOP/TRY_STOP identity; late EBUSY remains typed; unknown EBUSY stays pending | Device stops before releasing queues; no teardown on timeout/refusal. `TestDevicePendingStopLateSuccessClose`, `TestLifecycleSafeStopUnknownBusyIsPending` |
| DELETE / identity | Close resubmits after timeout/error | retained DEL; submitted failure quarantines identity, pre-submission failure permits retry | Device alone reconciles exact DELETE; never retries a possibly reused ID. `TestLifecyclePendingDeleteNeverResubmits`, `TestLifecycleSubmittedDeleteFailureDoesNotRetry` |
| END_USER_RECOVERY | returns acquired Device even on error; retains pending activation | pin still abandons queues and returns nil | Preserve v0.3 acquired owner API; apply command identity and original serving context to END too. `TestFailedConstructorPendingActivationOwnsCleanup/END_USER_RECOVERY` |
| Backend / NOUNMAP | caller owns backend; preserving-method interface rejects unsafe zeroing; zero-copy fallback never punches | no preserving-method interface | Keep all v0.3 interfaces and data-plane code. `TestBackendNoUnmapRejectsBeforeZeroing`, `TestBackendNoUnmapUsesAllocationPreservingMethod`, `TestLoopNoUnmapRetainsPreallocation` |
| Queue mappings / char fd | queue release keeps all runners if any failed, risking repeated successful release | released queues removed; only failed owners retained | Device owns each queue exactly once; fd survives every retained queue. `TestLifecycleHeldQueuePreventsDeleteAndDuplicateRelease` |
| Controller ring / payload | retained while pending, unknown transport quarantines storage | missing CQE becomes pending even without timeout; receipts identify operation and device | Controller owns ring/payload through final CQE or quarantine. `TestPendingControlReportsFinalCQEAndRetainedStorage`, `TestPendingControlImmediateUnreapedReturnRetainsIdentity` |
| Resize / dispatch | quiesced Resize only; goroutine default, Auto opt-in, modes experimental | unrelated differences in docs | Retain v0.3 API/release limits verbatim. `TestDefaultParams`, dispatch and capacity fixtures; public module compiler probes |

The original v0.3 constructor/STOP/default assertions ran on Linux Go 1.27.2
before any source change (JSON log: private `.scratch/logs/baseline-ownership.jsonl`).
All selected tests executed and passed. W6 assertions above are imported next,
not claimed as baseline execution. The older receipts do not qualify this candidate.

## Boundaries

No fixture creates a ublk device. Queue/control mapping byte counters are modeled;
char fds are real duplicated local-file descriptors. Kernel late START/END,
held-handler drain, DELETE cancellation and physical-storage durability require
outside-worker evidence. The relative `../ublk-release/SECOND-OPINION.md` input
was not staged: REQUIRED-UNRUN, with no substituted second opinion.

Go 1.25, native arm64, six-kernel/full-distro mounted lifecycle, service-unit
shutdown and quiet matched performance are REQUIRED-UNRUN until independently
run against the exact candidate. Release remains HOLD; Bryan owns that decision.

## Integrated composition evidence

`lifecycle_composition_test.go` adds channel barriers for returned constructor
owners followed by late START/END success, two Close callers overlapping late
publication, retained STOP followed by a submitted DELETE cancellation, and
repeated cleanup during partial queue startup with an active backend callback.
The counters are independent: actual backend call entry/exit and backend-close
count, queue-close count, modeled mapping owners/bytes, command submissions and
a real char-fd duplicate. An active callback prevents all backend/mapping/fd
release; successful cleanup releases each queue exactly once. DELETE failure
keeps the retry handle quarantined and never guesses success or reuses its ID.
All four barrier tests (six test/subtest rows) passed with the race detector.

The broad `make test-unit` attempt is **FAIL** on this host: 13 native-ring
assertions fail on `io_uring_setup: operation not permitted`; another 27
native-ring tests skip. These 40 tests are enumerated in
`scripts/v03-native-ring-tests.txt` and remain **REQUIRED-UNRUN** for native
qualification. Do not modify their assertions to turn privilege failures into
synthetic passes. The separate no-device unit/race targets explicitly exclude
that inventory; their PASS cannot qualify native-ring or ublk-device behavior.
The smallest host reproducer is `go test -count=1 -run '^TestURingInterface$'
./test/unit` with the private offline environment. No device was created.

## Public I/O/API gate

The external modules under `testdata/v03-consumers` exercise legacy keyed
DeviceParams/Options and Backend/Handler signatures, the generation-bound
handler and zero-handle rejection, optional NOUNMAP interface assignment and
explicit goroutine-default/Auto-opt-in construction. Their four in-process
tests passed against the candidate on Linux Go 1.27.2. The migration constructor
owner recipe and quiesced Resize method signature compile; neither executes a
control command. Real allocation retention is covered independently by
`TestLoopNoUnmapRetainsPreallocation`; fake-ring bounds/resize and zero-copy
NOUNMAP tests do not qualify live resize or persistent storage. Go 1.25 remains
REQUIRED-UNRUN. The README/release support limits and all data-plane production
files remain the v0.3 baseline; only lifecycle/control ownership changes.

## Independent bounded lifecycle oracle

The continuation oracle in `lifecycle_chain_oracle_test.go` uses a separate
obligation ledger driven solely by public Close calls and peer outcome
publication. It never reads Device receipt fields or calls production
reconciliation helpers. It exhausts four START outcomes, five STOP outcomes
(including typed safe-stop busy), four DELETE outcomes and two retry schedules:
160 schedules per run. Every transition compares command counts, queue mapping
owners/bytes, real char-fd retention, Done/State and control storage/quarantine.
It distinguishes retryable reaped STOP failure from terminal DELETE identity
quarantine. Both the real Linux startQueues adapter and the explicit portable
production-file race run pass this oracle. Existing W6 seeded sequences remain
separate evidence and do not substitute for the new pending STOP chains.

## Historical public migration rehearsal

The historical baseline is the committed v0.2.0 release source
`e4e39b07522919fbe2ba11bb594c9c05e998ae24`, exported from Git objects into
private scratch. Both its source inventory and the pinned W6/v0.3 refs remain
unchanged. Legacy keyed Backend/Handler and lifecycle signatures pass two
external-module tests on both revisions. The candidate's two checked API
assertions pass; the historical compiler correctly rejects the additive handle
and preserving-method APIs. A literal containing all 41 historical DeviceParams
fields compiles against v0.2.0 and fails against the candidate after Dispatch
adds a field. The captured diagnostics confirm a struct field/type mismatch,
not a missing cache or toolchain. Use keyed literals or DefaultParams.
The first rehearsal's diagnostic filter was too narrow for Go's error limit;
the corrected independent receipt is `.scratch/migration-complete/receipt.json`.
These are compiler and no-device results, with kernel/runtime qualification
explicitly REQUIRED-UNRUN.

All local no-device gates and eight 15-second synthetic fuzz campaigns passed
at the pre-oracle checkpoint. A later frozen receipt may reuse those fuzz logs
only after proving every internal source/module input and the Go toolchain
unchanged; it records their original tested SHA. Fresh final unit/race and
binary builds include the new independent oracle. No testless package or
zero-test regex is credited with executed-test evidence.
