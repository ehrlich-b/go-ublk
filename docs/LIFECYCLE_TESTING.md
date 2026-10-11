# Bounded lifecycle acceptance

These gates are for a coordinator operating disposable Linux guests. The macOS
worker must not run a device, guest, SSH or kernel operation. No new device
cleanup target is enabled by default.

## Portable and compile gates

Run with clone-local offline caches, two Go build/test threads and serial make:

- `make -j1 test-lifecycle-portable`: production lifecycle transitions and resource
  cleanup, including existing STOP fixtures, partial setup, held ownership,
  concurrent publication and 96 seeds of 32 transitions; includes race coverage.
- `make -j1 benchmark-lifecycle-portable`: three completed-path fixture samples,
  exactly 100 iterations each. This is a regression fixture, not a throughput gate.
- `make -j1 test-dispatch-portable`, `make -j1 check-dispatch-linux`,
  `make -j1 test-perf-cleanup`, `go test -p 2 ./internal/completion`,
  and `git diff --check`: retain the dispatch and completion regression gates.
- `make -j1 lifecycle-acceptance-binaries`: Linux amd64 package/test binaries,
  the real-kernel suite and integration tests, under `.scratch/vm-bin` by default.
  `SHA256SUMS` covers all eleven outputs. Building never runs those binaries.

The portable file-list adapter supplies only platform declarations and fake
acquisition endpoints; the state, receipt, supervision and release logic is
production code. Actual io_uring and queue configuration tests remain Linux gates.

## Coordinator execution

Pin the final source SHA and the artifact hashes before admission. Use the
coordinator's six pinned kernel builds and record their exact releases and build
identities. Historical matrix results do not count for this candidate. Preserve
all six rows, including unsupported features and failures, rather than replacing
one with a passing distribution or treating a skip as a pass.

1. On ordinary Linux, run `make -j1 test-lifecycle-linux`. It runs only the lifecycle
   and control doubles, plus existing STOP/context regressions, normally and under
   race. Check that tests matched and that the seed fixture reports 3,072 transitions.
   Also run the complete existing unit/race suites in the disposable guest as the
   independent integration regression gate. Linux race must run natively; static
   macOS cross-builds do not validate it.
2. On each of the six disposable kernels, run the pinned real-kernel suite with
   the exact expression `^lifecycle/(create-close|fixed-id|create-start-stop-close|ctx-cancel-idle|churn-leaks|close-under-load|restart-after-stop|delete-async)$`.
   Use scale 0.1 for bounded churn/load, one guest at a time, a 10-minute external
   guest ceiling, and no automatic restart after a timeout. Confirm eight matching
   cases before execution; a missing feature retains an explicit unrun/skip reason.
3. On each kernel, add controlled reply-publication injection around one real
   START and one real DELETE without issuing another mutation. Run four outcomes
   (delayed success, reaped cancellation, final negative result, unreaped wait
   failure), at most two repetitions each, with three queues and depth four.
   A success receipt may be delayed after the real command succeeds; cancellation
   and unreaped cases must record the real CQE and transport outcome. A fake result
   cannot certify kernel cancellation or kernel mapping lifetime.
4. Hold a char-descriptor reference during DELETE, and hold one queue/handler
   owner during START/STOP cleanup. Record actual fd counts, mapped bytes,
   queue/ring owners, device listings, control submissions, CQE identity, and
   kernel warnings before submission, after timeout, after delivery, and after
   reconciliation. Bound each case to 60 seconds. Kernel or transport uncertainty
   leaves its memory/device owned; stop that case and retain the guest for inspection.
5. Require exactly one START and at most one submitted DELETE for each handle.
   A late successful START must retain live queues until STOP succeeds. Failed
   setup must release only owners that exited. Repeated Close must neither duplicate
   DELETE nor release a number before its final outcome. A final DELETE error must
   quarantine the handle and preserve errno; inspect whether the number was removed
   before deliberately attempting any reuse. Never use management DELETE to retry
   an owned handle's pending Close.
6. Run the final-head integration and acknowledged-data oracle before accepting
   the change. Any hung task, early unmap, duplicate command, leaked releasable
   resource, unexpected ID reuse or data mismatch fails admission. Record unknown
   kernel outcomes as REQUIRED-UNRUN or FAIL with their concrete reason.

The injected real-command cases in steps 3–5 are coordinator work, not an existing
kernel test claimed to have passed. Recovery START/END, process-wide quotas and
safe eventual cleanup after a permanently missing CQE remain outside this change.
No numerical performance claim follows from these correctness fixtures.
