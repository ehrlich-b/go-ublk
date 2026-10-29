# Offline acceptance

From a clean committed checkout on Linux, run one command as an ordinary user:

```sh
nice -n 10 python3 -B scripts/offline_acceptance.py --output ../offline-evidence-001
```

`make offline-acceptance OFFLINE_OUT=../offline-evidence-001` is the same entrypoint.

Choose a **new directory outside the checkout** each time. Requires Python 3.12+,
Git, `nice`, Go 1.25+, and this commit's Go dependencies already in `GOMODCACHE`.
Provision the toolchain and dependency cache before going offline. The command
sets `GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local`, `GOWORK=off`, `GOENV=off`,
clears `GOFLAGS`, and disables cgo and Go telemetry. It does not fetch anything.
It needs no root, control device, module, mount, VM or kernel configuration.

Exit 0 means **the offline subset passed**. It never means a release is complete.
Exit 1 means a check, setup, artifact validation, interruption or cleanup failed.
`handoff.json` starts at `RUNNING`; SIGINT/SIGTERM become `INTERRUPTED` and stop
the active command group. Repeated SIGINT/SIGTERM preserve the first interruption
while cleanup waits up to five seconds for TERM, then up to five seconds after
KILL. The directly launched child is reaped and the private group is checked for
surviving processes before cleanup succeeds, even if its leader exits first.
Every normal child exit also checks the private group and applies the same
bounded cleanup if descendants remain. The step's original exit code is kept
separately from cleanup success or failure.
An observed child exit and an interruption are independent: a signal immediately
after `wait()` reaps the child still records its actual exit code (including
zero), while the step remains `INTERRUPTED` and cannot verify. If the child was
still running when interrupted, its step exit stays null; a subsequent status
from stopping that child is cleanup evidence, not a completed command result.
On Linux, unreaped zombies are already stopped; they cannot execute and may
remain visible until their new parent reaps them. Unconfirmed group cleanup
fails acceptance. Unrelated process groups are never signalled. SIGKILL or
machine death can leave `RUNNING` or an absent receipt, neither of which verifies.
Never treat receipt existence as success.

Signals between commands and throughout final scratch removal, receipt
publication and verification are latched. Repeated INT/TERM preserve the first
interruption and allow finalization to finish. A surviving run publishes
`INTERRUPTED`, or `FAILED` if cleanup/publication also fails, with explicit
`cleanup` state. `interruption` preserves the original interruption separately
from `cleanup_error` and `publication_error`. A signal during JSON serialization
or atomic replacement forces another publication before returning. Final save
errors are retried at most three times and fail acceptance; permanently
unwritable storage cannot guarantee a new terminal receipt; inspect the last
persisted record, and reject any `RUNNING` record. There is no durability promise beyond the last
persisted record after SIGKILL.

## Fresh consumer and demos

The command archives the exact recorded commit into `offline-evidence-001/work/source`.
Uncommitted tracked or untracked files cause failure; ignored local files and
`Makefile.local` are never copied. Each invocation has a fresh source, consumer
module and temporary directory. Go's normal build/module caches may be reused;
tests always use `-count=1 -p 2 -run ^Test`, so no fuzz target or seed runs.

The recorded commands execute these supported steps:

1. Test the acceptance harness with controlled successful, failed, interrupted
   and missing-artifact command runners.
2. Run public API, UAPI fixture, fake controller, fake queue and logging unit
   tests. Run RAM/compression, snapshot and ordinary-file backend tests. The
   io_uring test package and `test/unit` real-ring test are excluded; no real
   io_uring setup or ublk kernel command is part of this mode.
3. Create a separate `offline-consumer` Go module, copy
   [`test/offline/consumer/main.go`](../test/offline/consumer/main.go), and replace
   `github.com/ehrlich-b/go-ublk` with the fresh source directory. `go run -p 2
   -mod=mod .` verifies a public backend round trip and default parameters. The
   generated module inputs are retained in `consumer-inputs/` for inspection.
4. Run the existing snapshot demo (`go run -p 2 ./examples/ublk-snapshot -out ...`)
   and compression demo (`go run -p 2 ./examples/ublk-mem --demo --demo-dir=...`).
   Check the expected snapshot changed blocks and zero live views after close,
   and require both compression backends to verify all six phases without a
   mismatch. Require both JSON and HTML artifacts to be present and nonempty.
5. Remove only the generated `work/` scratch tree, including the fresh source,
   ordinary-file fixtures, consumer and Go temporary files. A cleanup failure
   fails acceptance. Logs, the source archive, consumer inputs and demo outputs
   stay in the evidence directory. No device cleanup is needed.

Open `../offline-evidence-001/snapshots/diff.html` and
`../offline-evidence-001/compression/index.html` directly in a browser. Both are
standalone reports. This acceptance verifies generated HTML/JSON and their
existing unit tests; it does not certify browser interaction or accessibility.

Verify a retained handoff after copying it or before handing it to a release owner:

```sh
nice -n 10 python3 -B scripts/offline_acceptance.py --verify ../offline-evidence-001
```

The verifier requires the complete command list, zero exits, passed checks and
cleanup, and SHA-256 hashes of every required artifact and command log. Missing,
changed or symlink artifacts fail verification. All evidence reads (including
hash recording during a run) walk directories with no-follow directory file
descriptors. The evidence root, its ancestors, handoff file, artifact directories
and file leaves must be real directories or regular files as appropriate; links
(including dangling links), FIFOs and other special files are rejected without
waiting for a FIFO writer. Choose an existing real parent for a new output.
Verification pins directories and opens regular files without following links,
then hashes and parses the same retained bytes. A rename after opening can leave
verification using the pinned original; it cannot redirect that read to a sibling.
The verifier does not modify evidence. This is a read boundary, not a lock or an
atomic snapshot of the whole packet: concurrent in-place writes, hard links,
mount changes and an actor able to rewrite matching evidence and hashes are not
excluded. Retain evidence on trusted storage and quiesce writers before copying
or verifying it. This establishes only device-free packet integrity.

Python-owned packet directory creation, retained consumer input writes, log opens
and receipt publication also use pinned directory descriptors. The output
root must be new, beneath existing real ancestors; logs and scratch directories
are created relative to those descriptors. Log and temporary receipt leaves are
created exclusively, without following links, and checked as regular files with
one link before use. Existing leaves (including ordinary files, dangling links,
FIFOs and hard-link aliases) are refused. A receipt can replace only the regular,
single-link file published by this invocation; unexpected target replacements
fail. Complete JSON is written to an exclusively created temporary and published
with descriptor-relative atomic replacement. No receipt is partially published;
this does not add an fsync or crash-durability guarantee.

The retained `consumer-inputs/` directory must also be new. Its descriptor is
pinned, and `main.go`, `go.mod` and `go.sum` are created exclusively as no-follow,
single-link regular files relative to it. Existing directories or leaves,
including ordinary files, symlinks, dangling links, hard links and FIFOs, fail
before subsequent consumer or build commands. Checks compare directory and file
identities before and after writing. Each artifact hash uses the bytes read back
through the writing descriptor, with another identity check, rather than a
reopened path. Ordinary packets retain the exact generated consumer input bytes,
artifact names, source hashes and version-1 receipt format. A detected path swap
cannot redirect the destination write or substitute different bytes for hashing.

Directory and file identities are checked before writes and runner handoff.
Renaming or replacing a path component cannot redirect a log descriptor or a
receipt write into the replacement directory. Detected swaps fail acceptance;
if publication cannot safely proceed, the last receipt may remain RUNNING and
must be rejected. Pinned descriptors are closed after finalization. These checks
are not a filesystem lock: an actor with permission to mutate the same inode,
add aliases after the last check, move pinned directories, change mounts or
rewrite all matching evidence is outside this guarantee. A pinned directory can
survive a rename; the descriptors continue to refer to that original directory.

This is not whole-process sandboxing. Tar extraction, generated child workspace
files (including generation of the consumer module before its inputs are retained), source
archive creation by Git, child demo
work/output paths, inherited caches and arbitrary child writes are separate write
boundaries. Those operations still use paths. The scratch removal uses the pinned
packet directory and the platform's symlink-resistant rmtree. Keep the workspace
and child outputs on trusted storage; the Python retained-input/log/receipt boundary does not
confine a child process or certify hostile archive extraction. Verification
establishes artifact integrity, not independent review or release qualification.

Keep the evidence directory at
its original absolute path; execution paths are part of its provenance. These
hashes detect missing or changed evidence; they are not signatures or protection
against someone rewriting the receipt and all evidence.

Version and UID must be JSON integers: version exactly 1 and UID greater than
zero. Root execution is refused. Every passed step requires an integer zero
exit; booleans, strings, floats, nulls and missing fields are rejected. The
release-completion flag and all three claim fields must be JSON `false`, with
all claim fields present. Malformed containers fail verification cleanly.
The Python fixture suite supplies a synthetic UID 1000 so it also runs on a
root test host; that fixture identity provides no real-user execution evidence.

## Release handoff

`handoff.json` version 1 records `source_sha`, Python/Go versions, Go environment,
UID, exact argument arrays, working directories, timestamps, exit codes, per-check
states, log paths and artifact hashes. Offline states are `RUNNING`, `PASSED`,
`FAILED` or `INTERRUPTED`; checks not reached remain `NOT_RUN` with null exits.
`release_status` is always `OUTSTANDING` and `release_complete` is always false.

The existing release owner follows
[`site/content/go-ublk/releases.md`](../site/content/go-ublk/releases.md).
`live_gates` preserves the full release-check, kernel matrix, integration,
systemd recovery, ordinary VM, integrity, crash, guest reset, shutdown, soak,
unprivileged and remaining durability/coverage cells as `NOT_RUN`, with their
original source documents and no evidence. Performance and longer fuzzing also
remain unexecuted. This mode does not change or substitute for those gates.

Attach real evidence in a **separate file**, referencing the handoff's SHA-256
and identical `source_sha`. The machine-readable `live_evidence_attachment_fields`
lists the fields to collect per gate: gate ID, exact command and exit, kernel,
architecture, driver srcversion, environment, test results and skips, and log
paths/hashes. Matrix evidence should retain its native per-kernel results and
console logs. The release owner must assess that evidence and the original
release contract; this tool cannot promote a live gate or issue a release PASS.

RAM snapshots are ephemeral. Ordinary-file flush/reopen tests observe the local
OS and filesystem; they do not prove physical power-loss persistence or correct
FLUSH/FUA behavior through a live block device. Demo resource/latency counters
are observations of that experiment, not throughput or hardware performance
evidence. Offline acceptance makes no physical power-loss, throughput or
done-done completion claim.
