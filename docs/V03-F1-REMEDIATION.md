# Pre-submission control outcome classification (F1)

Remediation base: `0ddc1046128370cfd37dd2c55a0a2d161bdff16f`.
The retained read-only review of W6 `cba8dc271d63d478c625c937d225c60fbf7234b5`
confirmed that a public Start cancelled between controller admission and the
transport context precheck could permanently block Close. The same classification
blocked cleanup after a full submission queue rejected START or DELETE.

The controller treated every nil transport Result as an unreaped kernel command.
That conflated a definite rejection before submission with an uncertain outcome
after submission. Both immediate-return classification and an already-abandoned
receipt retained ownership indefinitely; scratch mappings were quarantined even
though this command had no possible CQE producer.

The synchronous control transport now wraps pre-submission rejections with
`uring.ErrCtrlNotSubmitted` while preserving the original cause for `errors.Is`.
This covers its context precheck, a closed ring, staging allocation failure,
a full SQ, and a failed submission whose unconsumed SQEs are withdrawn. The core
does not support SQPOLL; no kernel poller can consume withdrawn SQEs asynchronously.
After submission, cancellation/wait failure continues to require a final CQE or
retain uncertainty.

The controller propagates this verdict through both publication paths. An
immediate rejection is an Error with Submitted false, without a pending receipt.
A receipt returned before the transport verdict remains provisional until Done;
a late pre-submission rejection publishes Submitted false and Reaped false.
Reconciliation then clears that obligation and safely releases queue/control
ownership without inventing a kernel result. A late unsubmitted DELETE leaves
Close retryable; a submitted DELETE failure still quarantines the identity.

## Committed independent gates

The review's public probes and finite oracle are ported from its retained files;
that input directory is unchanged. Production START/STOP/Close/CreateAndServe,
controller admission/finish and the real transport precheck/full-SQ branches are
exercised. Acquisition adapters use small real anonymous mappings and ordinary
local-file descriptors. No ublk device or native ring is created by these gates.

- `make -j1 test-review-control-model`: the review's two minimized classified
  histories followed by real transport full-SQ START/DELETE rejection probes.
- `make -j1 test-review-public-race`: all public review probes with `-race`,
  including `TestReviewPreSubmissionCanceledPublicStart`, immediate rejection,
  submitted late success/failure/cancellation/unreaped outcomes, constructor,
  concurrent reconciliation and independent resource counts. The port also adds
  a delayed pre-submission DELETE cancellation and stronger no-retention checks.
- Ordinary package tests cover synchronous, immediate-context and abandoned
  publication for START/STOP/DELETE, and preserve uncertainty for an unclassified
  cancellation. Transport tests execute cancelled-context/closed-ring/full-SQ
  rejection without entering the kernel.

The public acquisition adapters compile only with `ublk_review`. The oracle's
platform declarations compile only with `ublk_review_model` or its explicit
production-file test command. Normal builds contain neither adapter family.
Use the private offline environment and prefix heavy gates with `nice -n 15`;
run them sequentially with two scheduler/build threads.

## Measured scope

On the unchanged base, the combined transport/model gate fails the START and
DELETE full-SQ probes. The public race gate fails the original cancellation,
immediate rejection and full-SQ cases, with zero Go data-race diagnostics.
After the fix, both independent gates pass. The original START cancellation
reproducer finishes closed with zero START/STOP submissions, one cleanup DELETE,
zero queue owners, char fd -1 and equal control mapping/unmapping counts.
Submitted but unreaped START/DELETE outcomes continue to block conflicting
mutations and retain their ownership.

Linux non-root Go 1.27.2 validation: `go vet ./...` passes; the requested
`go test ./...` runs 2,680 passing test events, 13 failing native-ring tests
(`io_uring_setup: operation not permitted`) and 27 native skips. The separate
no-device suite and race suite each pass 2,680 events, 318 root tests in 11 test
packages, explicitly excluding the existing 40-test native inventory. Build-only
and testless packages are not credited as executed test evidence. The existing
pending-control/portable model gate also passes normally and with `-race`.
Scratch receipts bind commands, source inventory, toolchain and final commit.

Root/device, native-ring and six-kernel/full-distro acceptance remain
**REQUIRED-UNRUN**. Go 1.25, native arm64 and matched performance remain outside
this worker's evidence. Local F1 remediation does not lift the release HOLD
pending exact-candidate external acceptance. The new native falsifier is the
same admission/context-precheck cancellation boundary: distinguish zero actual
START submissions from a submitted command, then verify Close releases the
original mappings/fds/identity exactly once.
