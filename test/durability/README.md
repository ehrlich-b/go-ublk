# Synthetic witness replay

`witness.schema.json` is the machine-readable JSON Schema (2020-12). The
standard-library replay adds state, ordering, path and data checks to that
structural contract. It reads ordinary files only and never runs a daemon,
opens a block device, kills a process, resets a guest or evicts host caches.
Every successful result remains `synthetic: true`, `qualification: unqualified`,
with all three live claims false. This is format and detector evidence.

Run from the repository root, with an existing scratch directory outside the
checkout selected as TMPDIR (or WITNESS_EVIDENCE_ROOT):

```sh
nice -n 10 env PYTHONDONTWRITEBYTECODE=1 python3 -m unittest discover \
  -s test/durability -p 'test_*.py' -v
nice -n 10 python3 test/durability/witness_replay.py \
  --witness /scratch/case/external-witness.json \
  --guest-root /scratch/case/guest --binary /scratch/ublk-loop \
  --source-sha SOURCE_COMMIT --candidate-sha CANDIDATE_COMMIT
```

The CLI exits 0 for a consistent synthetic replay and 1 for rejection, emitting
JSON with a stable reason code. The caller supplies the trusted full source and
candidate commit IDs. Binary identity is SHA-256 of the supplied regular file;
the replay does not execute it or qualify its behavior. Tests use independently
seeded bytes and explicitly constructed recovery images rather than asking the
replay to generate its expected results. By default their binary identity is an
explicit synthetic fixture; WITNESS_BINARY can bind packets to a built binary.
Each invocation uses a fresh test root and retains packets, images, seeds and
result JSON. Tests never alter a binary supplied through WITNESS_BINARY.

For offline binary provenance checks, explicitly set `GOMODCACHE` to an isolated
module cache as well as `GOPATH`, `GOCACHE`, `GOTMPDIR` and `TMPDIR`; an inherited
`GOMODCACHE` overrides the default derived from `GOPATH`. Set `GOENV=off`,
`GOPROXY=off`, `GOSUMDB=off`, `GOTOOLCHAIN=local` and `GOFLAGS=-p=2`.
Seed that cache with the pinned module archive and metadata from a trusted local
cache, retain their hashes, and build with `nice -n 10 go build -p 2` before
setting `WITNESS_BINARY`. Go checks the archive against `go.sum` during extraction;
`nice -n 10 go mod verify` then checks the extracted module contents. These checks
establish binary provenance inputs and leave live durability unqualified.

The witness must be outside the guest/process root, with recovery image paths
relative to that root. Symlinks and special image files are rejected. Each
packet starts with a zero-filled image of `size` bytes (512-byte aligned, at most
1 MiB), a version, source/candidate commit IDs, binary SHA-256, synthetic marker,
qualification, false live claims, an event list and a `complete: true` trailer.
A truncated JSON packet, duplicate key, missing trailer or final recovery fails
closed. This trailer detects incompleteness; it is not an authentication scheme
or proof that the witness itself survived a real failure. A live witness would
need independently durable, ordered receipt storage and an external receipt
handshake before depending on an acknowledgement.

Events have a globally contiguous `seq` beginning at 1 and a contiguous `epoch`
beginning at 0. `submit` has a unique operation `id`, `op` (WRITE, FLUSH, FUA),
byte `offset`, `length`, `data_hex` and `data_sha256`. Writes are exactly one
512-byte block. FLUSH has zero offset/length and the empty-data digest. An `ack`
references a submission in the same epoch exactly once. The stream is serial:
no FLUSH submission with outstanding writes, no submissions during an outstanding
FLUSH and no simultaneous writes to the same block. This bounded model makes no
cross-queue ordering or multi-block atomicity claim. FUA means the *synthetic*
operation with an acknowledged persistence boundary, not proof that the CLI
advertises native FUA. The shipped CLI does not enable native FUA advertising;
see `examples/ublk-loop/README.md` for the exact existing persistence contract.

An acknowledged FLUSH requires all preceding acknowledged writes; acknowledged
FUA requires that write. Buffered acknowledgements alone impose no persistence
requirement. Each block may recover as its last durable value or a whole value
submitted since that boundary; unacknowledged writes may survive or disappear.
This is an explicit whole-block synthetic assumption, not a hardware atomicity
promise. Wrong offsets, lost required data and torn values reject, even when
observation hashes accurately describe the damaged image. The replay does not
infer durable data from the observation hashes alone.

A `crash` with `model: synthetic` closes an epoch. A matching `recover` names an
image and exactly one ordered observation for every block, with offset, length
and digest. The replay compares those observations with actual file bytes and
the permitted history. Recovery resets pending operations, advances the epoch
and initializes the next epoch from the observed image. The last event must be
recovery. Multiple images allow repeated recovery/upgrade-shaped synthetic
histories without treating an in-process file copy as a live upgrade.

A daemon crash retains kernel page cache; a guest reset can retain physical host
cache; physical host-cache loss is a separate untested event. Ordinary-file
replay proves none of these guarantees. Existing `test/crash`, `test/verify`,
file-backend tests, filesystem/fsck, serial capture, descriptor/process/device
accounting, deadline/teardown tests and four-hour soak remain required. This
replay cannot replace or mark those checks qualified.
