# Changelog

## v0.3.0

Changes since v0.2.0. Goroutine dispatch remains the default; `Inline` remains
false. Experimental APIs have no compatibility promise before v1.

### Upgrading from v0.2.0

Read [MIGRATING.md](MIGRATING.md) before upgrading. The default path now
validates negotiated bounds before dispatch, protects completion side effects
and synchronous Backend ownership, and retains uncertain control outcomes.
Check non-nil Device results even on constructor errors and keep backend
resources until successful cleanup. Backends without the new optional
allocation-preserving method now reject NOUNMAP.
Resize requires caller-quiesced I/O; its kernel/queue publication gap and
uncertain error outcome remain known limits. Use keyed DeviceParams literals
or DefaultParams when adding Dispatch. Handles are additive; the deprecated
Handler/Request interfaces remain available. Go 1.25 remains the minimum.

### Correctness and lifecycle

- Validate io_uring mappings, offsets, entry counts, masks and descriptor
  strides before forming mapped pointers. Check I/O ranges, alignment,
  capacity, payload and integrity lengths before preparing buffers, invoking
  backends or submitting file I/O across copy, user-copy, NEED_GET_DATA,
  shared-memory, batch and zero-copy paths. FLUSH descriptors are payload-free.
- Claim completion ownership before changing results, zone-append LBAs,
  user-copy buffers or integrity buffers. Track batch delivery generations
  through partial commits, retries and early fetches, and validate batch
  completion fields before accepting them.
- Retain timed-out STOP receipts and reconcile their final outcomes before
  releasing queues or allowing other lifecycle mutations. Resize, detach and
  shared-memory registration changes reject unresolved STOP outcomes.
- Keep request validation tied to the device's negotiated capacity; update
  running queues explicitly after a successful resize.
- Stop pool workers for engines that never started when queue startup fails.
- Retain START_DEV and END_USER_RECOVERY receipts and serving queues after
  activation timeouts; Stop/Close reconcile late success before draining.
  Return a cleanup Device alongside constructor errors when resources remain,
  and report queue-abandonment failures instead of discarding them.
- Reconcile retained START without resubmission and preserve its original
  serving context. Retain exact DELETE receipts; quarantine submitted DELETE
  failures as ErrDeleteOutcomeUnknown to avoid deleting a reused device ID.
  Release successful queue owners once while keeping failed owners for retry.
- Add an optional experimental WriteZeroesNoUnmapBackend method for
  allocation-preserving zeroing, implemented by the loop example. Reject
  NOUNMAP before calling a backend without that method. Zero-copy ZERO_RANGE
  no longer falls back to hole punching for NOUNMAP; unsupported filesystems
  return EOPNOTSUPP.
- Give the loop example's teardown goroutine ownership of backend cleanup.
  Close the backing file only after successful device close or detach;
  a timeout or teardown error leaves it available to pending I/O. Add a
  recording-backend regression for close order and delayed teardown.
  Exit unsuccessfully on cleanup failure/timeout and identify the affected
  device instead of recommending deletion of all devices.

### Request API and dispatch

- Add experimental generation-bound `RequestHandle` and `RequestHandlerFunc`
  APIs, with checked completion and scoped `WithBuffers` access. Deprecate
  recycled `Request` pointers, exported buffer slices and `HandlerFunc` in
  favor of handles; legacy callers must still stop accessing a request at
  completion.
- Add opt-in `DeviceParams.Dispatch` modes: pooled workers, declared
  nonblocking automatic inline dispatch, and adaptive singleton inline
  dispatch. Add the experimental `NonBlockingDeclarer` contract; undeclared
  handlers and automatic user-copy dispatch remain concurrent. Explicit
  `Inline` overrides `Dispatch`; zero copy bypasses handler scheduling.
- Add `-inline`, `-dispatch` and a transport-only null target to the RAM
  example, and dispatch flags to the loop example. Retain goroutine dispatch
  in both examples: the recorded 128 KiB RAM workloads lose 14–24% throughput
  with inline dispatch, despite gains on the recorded 4 KiB workloads.
- Remove common completion-path escapes, including nil/plain-errno conversion,
  and add dispatch allocation benchmarks while preserving goroutine handoff
  and completion-field placement.

### Validation and tooling

- Add bounds, completion ownership, generation reuse, pending STOP, batch,
  dispatch and startup-failure model tests, fuzz seeds and allocation checks.
- Add interleaved VM profiling with per-I/O syscall and context-switch counters,
  startup registration checks, verified device cleanup and cleanup regressions.
- Add hash-bound dispatch closeout tooling that checks correctness receipts,
  source/binary identity and performance against interleaved controls.
- Add Linux cross-build/vet and portable test gates for dispatch work; run the
  loop cleanup regression on portable hosts as well as in the Linux suite.

### Documentation and releases

- Correct lifecycle, recovery, discovery, command negotiation, unprivileged
  restrictions, resize, partial-read and durability guidance. Document feature
  support tiers, ownership limits and remaining validation gaps.
- Add comparative benchmark reports and source-pinned evidence, including the
  kernel/userspace overhead ladder and lib-ublk documentation. Distinguish
  measured workloads, skipped matrix stages and kernel findings from broader
  support or performance claims.
- Label experimental APIs and retain the v0.3.0 goroutine default in the README,
  API comments and dispatch/configuration documentation.
- Publish tags with a prerelease suffix, such as `v0.3.0-rc.1` or
  `v0.3.0-beta.1`, as GitHub prereleases using the base version's changelog.
  Stable tags remain regular releases. Use this changelog for release notes,
  with the site's release history as a fallback for older versions.
- Document pre-v1 minor-release and RC policy, explicitly keep prereleases
  off latest, and retain the existing broad correctness gates. Add an offline
  prepared forge packet with a 27-minute runtime ceiling, candidate receipts,
  selected kernel conformance and mounted loop recovery/allocation checks.

Earlier releases are documented in the
[release history](https://ublk.ehrlich.dev/go-ublk/releases/).
