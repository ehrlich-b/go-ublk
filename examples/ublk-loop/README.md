# File-backed devices

`ublk-loop` exports an existing regular file, or creates a sparse file with
`-size`. Use this example when data must outlive the server process. The file
adapter is in `loop.go`; no separate storage implementation is required.

Build from the repository root with `go build -o ublk-loop ./examples/ublk-loop`.
Serving requires a prepared, disposable Linux system with ublk support. For a
mounted filesystem, use the service and mount in `../systemd/`: the mount's
`Requires=` and `After=` keep the daemon alive until unmount completes.
The service uses a fixed ID and `-recovery`; SIGUSR2 detaches for a successor,
while SIGTERM closes the device. If the device fails under a server with
`-recovery`, the server exits with an error and leaves it for the next start to
recover. (That is `main`: v0.3.0's `ublk-loop` closes and deletes a failed
device.) Stop the mount before stopping the service.
See the [deployment guide](../../site/content/go-ublk/deployment.md) for ordering,
signal handling, timeouts and kernel restrictions.

## Persistence contract

| Mode or operation | What successful completion means |
| --- | --- |
| Default buffered write | `pwrite` completed; bytes can still be in the backing filesystem's page cache. It advertises a volatile cache. |
| FLUSH | The copy adapter calls `os.File.Sync` (`fsync`); zero-copy submits a file data sync. Errors propagate to the request. |
| `-sync` write | The backing file is opened with `O_DSYNC`; write completion follows the backing filesystem's data synchronization contract. The device advertises write-through. |
| FUA | The CLI does not enable native FUA advertising. In buffered mode the block layer must provide persistence through its flush emulation. The zero-copy engine can honor a received FUA with `RWF_DSYNC`; that alone does not prove kernel delivery. |
| Graceful close | After device teardown, the adapter syncs and closes the file. A daemon kill skips this final sync. |
| Discard | Hole punching where supported; advisory and may be ignored where unsupported. No general zero-read guarantee follows from discard. |
| Write-zeroes | Subsequent reads return zeros; the copy adapter falls back to explicit zero writes if hole punching is unsupported. Apply the same flush requirements as writes. |
| `-read-only` | Opens the existing file read-only and advertises a read-only device. It cannot grow the file. |

These are contracts with the backing filesystem and storage stack. They depend
on that stack honoring synchronization requests. Syncing the file does not
sync its parent directory: provision the backing pathname durably before
depending on it after a machine failure. There is no application transaction
or multi-block atomicity promise. Recovery can replay unacknowledged writes;
it does not make unflushed acknowledged writes persistent.

A SIGKILL leaves the kernel page cache alive. A guest reset loses guest memory
but can retain the physical host's virtual-disk cache. Neither establishes
survival of physical host power loss. Physical power-loss survival is untested
and is not a qualified guarantee. Closing and reopening a regular file also
retains the shared page cache and cannot establish that bytes reached media.

## Advisory discard and write-zeroes

The copy adapter's `Discard` asks the backing filesystem to punch a hole with
`FALLOC_FL_PUNCH_HOLE | FALLOC_FL_KEEP_SIZE`. If it reports `EOPNOTSUPP` or
`ENOSYS`, the adapter sets its per-backend `noPunch` latch and returns success.
Later discard calls skip hole punching and also succeed, leaving existing
bytes intact. Other errors propagate without setting the latch. Opening a new
backend starts with a fresh latch; it is not a command-line setting.

`WriteZeroes` shares that latch, but must make the requested bytes read as zero.
When punching is unsupported or already latched off, it writes zeros explicitly
in chunks of up to 64 KiB and reports write errors. Discard success therefore
does not promise zero reads or data erasure. Use write-zeroes when zero reads
are required.

Sparse allocation is a separate concern: file growth and hole punching depend
on backing-filesystem support and allocation granularity. Successful punching
does not promise that every requested byte frees physical space. The zero-write
fallback can allocate blocks and consume I/O; it does not promise any space
reclamation. Neither operation changes the file's logical size.

The executable [example](discard_reference_test.go) seeds an ordinary temporary
file and forces `noPunch` to model a backend that has already learned punching
is unsupported. It needs no ublk device and does not depend on the host
filesystem's punching support. Run it from the repository root:

```sh
nice -n 10 go test -p 2 -count=1 -v -run '^Example_loopBackend$' ./examples/ublk-loop
```

Go checks the example's `Output` against these results (successful examples do
not print their captured output with `-v`):

```text
Discard: err=<nil>, bytes preserved=true
WriteZeroes: err=<nil>, bytes zeroed=true
```

The existing exact-range checks remain in
[`TestLoopDiscardLatchedAdvisory`](discard_latch_test.go) and
[`TestLoopWriteZeroesForcedFallback`](zero_fallback_test.go), including clipping
at capacity, untouched bytes and fallback write errors.

Zero reads and space reclamation do not establish durability. Apply the
[persistence contract](#persistence-contract) above: buffered changes still need
a successful flush, and synchronization errors must remain visible. The
[`TestLoopDurabilityFailureOrder`](loop_edge_test.go) ordinary-file test covers
failed flush, retry and close ordering. These device-free checks do not qualify
kernel delivery or survival of a power loss.

## Qualification evidence

Device-free backend checks can be run with:

```sh
nice -n 10 go test -p 2 -count=1 -v ./examples/ublk-loop
```

They check normal file operations and reopen behavior. The independent
`test/verify` shadow oracle and `test/crash` self-describing block oracle can
also operate on ordinary files (supply `-size` to `verify`). A plain-file
oracle control checks the detector, not the ublk adapter or its flush path.

To qualify a particular binary, retain its commit, binary hashes, toolchain,
kernel and distro identity with fresh results from the existing tooling:

- `test/matrix/full-distro/` provides disposable distro boot and serial capture.
  `scripts/vm-loop-e2e.sh` checks copy I/O, offsets, discard, cache mode and
  read-only behavior. Extend coverage explicitly to mounted filesystems,
  write-zeroes and zero-copy where supported; a skipped mode is unqualified.
- `scripts/vm-crash.sh` drives the independent crash oracle. Record acknowledged
  generations in a witness outside the process being killed. For guest reset,
  export acknowledgements to a witness outside the guest before resetting it;
  the existing guest-local witness is insufficient for that requirement.
  Require wrong-offset and falsely acknowledged flush controls to fail.
  Separate daemon kill, recovery, upgrade, guest reset and physical power loss.
- `scripts/vm-shutdown-storm.sh` and `scripts/vm-soak.sh` cover ordering and
  lifecycle. Retain original failures and all serial logs, event deadlines,
  pending-I/O stop results, filesystem checks and before/after descriptor,
  process and device counts. Repeat the four-hour soak after fixes.

Historical results in the deployment and testing guides describe their named
systems and dates. They do not certify a newly built binary. A source audit,
successful unit tests or a clean oracle control cannot replace these runs.
