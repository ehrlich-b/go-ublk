# Examples

## Implementing a Backend

A backend is anything that can store and retrieve blocks of data. The simplest possible backend is a `/dev/null` equivalent - it accepts writes and returns zeros on read:

**Unrun kernel/guest example.** The offline documentation check does not execute this recipe.

```go
package main

import (
    "context"
    "log"

    "ublk.ehrlich.dev/go-ublk"
)

type NullBackend struct {
    size int64
}

func (n *NullBackend) ReadAt(p []byte, off int64) (int, error) {
    // Return zeros (Go slices are zero-initialized)
    clear(p)
    return len(p), nil
}

func (n *NullBackend) WriteAt(p []byte, off int64) (int, error) {
    // Discard all writes
    return len(p), nil
}

func (n *NullBackend) Size() int64     { return n.size }
func (n *NullBackend) Close() error    { return nil }
func (n *NullBackend) Flush() error    { return nil }

func main() {
    backend := &NullBackend{size: 1 << 30} // 1GB

    params := ublk.DefaultParams(backend)
    device, err := ublk.CreateAndServe(context.Background(), params, &ublk.Options{})
    if err != nil {
        log.Fatal(err)
    }

    log.Printf("Device: %s", device.Path)
    select {} // Block forever
}
```

That's it. Five methods, and you have a block device.

## Optional Interfaces

### DiscardBackend — wired

When the kernel sends a TRIM/discard request, `Discard` makes the byte range
available for reuse, either by deallocating it or marking it unused. Implementing
this interface advertises discard support for the backend adapter; without it,
discard is unsupported unless zero-copy is enabled.

**Unrun implementation sketch.** Storage logic is omitted; this is not a complete backend.

<!-- go: context=mybackend -->
```go
func (b *MyBackend) Discard(offset, length int64) error {
    // Mark region as unused, potentially freeing space
    return nil
}
```

### WriteZeroesBackend — wired

When the kernel sends a write-zeroes request, `WriteZeroes` must make the byte
range read back as zeros without requiring a transferred zero buffer. Implementing
this interface advertises write-zeroes support for the backend adapter; zero-copy
also advertises it.

**Unrun implementation sketch.** Storage logic is omitted; this is not a complete backend.

<!-- go: context=mybackend -->
```go
func (b *MyBackend) WriteZeroes(offset, length int64) error {
    // Punch a hole, or write zeros — but the bytes must read back zeroed
    return nil
}
```

### FUABackend

With `EnableFUA`, the kernel can send FUA writes, for example for `O_DSYNC` or
a filesystem journal. `WriteAtFUA` must make that write durable before returning,
without flushing other writes.

### ZeroCopyBackend

With `EnableZeroCopy` (kernel 6.15+), requests are served directly against a
linear file or block device using in-kernel data transfer. `ZeroCopyFile` must
provide a file descriptor and base offset such that the file spans at least
`base + Size()` bytes. The file handles reads, writes, flush, discard and
write-zeroes; `ReadAt`, `WriteAt` and `Flush` are not called.

### IntegrityBackend

With `DeviceParams.Integrity`, reads and writes can carry integrity metadata.
The backend must store and return metadata at the same offset, with `MetadataSize`
bytes per `IntervalSize` bytes of data. Return all `0xff` for unwritten blocks
(the T10 escape value), and make both data and metadata durable on `Flush`.

### IntegrityFUABackend

For FUA writes carrying integrity metadata, implement `IntegrityFUABackend` to
make both data and metadata durable before returning; otherwise the adapter
rejects such requests. A nil metadata slice means the data must be durable and
existing metadata must remain unchanged. Do not retain either slice; calls may
be concurrent, and interrupted writes need not be atomic.

### Raw Handler

Use a `Handler` (or `HandlerFunc`) instead of a `Backend` when you need raw
requests, flags, asynchronous completion, or operations outside the backend
adapter, such as zoned operations. Set `DeviceParams.Handler` and a positive
size. Each request and its data remain valid only until completion; call exactly
one completion method per request, even when completing asynchronously. A handler
must be safe for concurrent calls: inline dispatch serializes them only within
one queue, and queues run in parallel.

## Durability

A completed write is durable only if your backend made it durable. The device
tells the kernel which of those two worlds it lives in, and that decides whether
you ever receive a `Flush`:

- `params.VolatileCache = true` (the default) — writes may still be in a cache
  when `WriteAt` returns. The kernel sends a FLUSH whenever something above needs
  durability (a journal commit, an `fsync`, a barrier), and your `Flush()` must
  make previous writes durable before it returns.
- `params.VolatileCache = false` — you are promising every completed write is
  *already* durable. The kernel then never sends a flush at all: it completes
  empty flushes itself and drops `REQ_PREFLUSH`. Claiming this when it isn't true
  loses data on power failure, with no error anywhere.

The default is the fail-safe one because the library cannot know which world your
backend lives in, and the mistakes are not symmetric: a cache that doesn't exist
costs one no-op round-trip, while hiding one that does costs data. Set it false
only if a returned write is genuinely durable — `ublk-mem` does (RAM has nothing
underneath it to flush to).

`ublk-loop` shows both, honestly: buffered by default (volatile cache, flush →
`fsync`), and `-sync` for `O_DSYNC` (write-through, no flushes needed).

## Included Examples

### ublk-mem — RAM disk, optionally compressed

The smallest useful backend: a `[]byte` behind sharded locks. With `--zip` it
stores 64KB chunks flate-compressed instead, which shows the block layer cannot
tell what a backend does with the bytes — 128MB of compressible data fits in
about 1MB of RAM, and reads back byte-exact.

**Unrun kernel/guest example.** The offline documentation check does not execute this recipe.

```bash
make build
sudo ./bin/ublk-mem --size=512M            # plain RAM disk
sudo ./bin/ublk-mem --size=512M --zip      # compressed in RAM
sudo ./bin/ublk-mem --del=all              # reap devices a killed daemon left behind
```

### ublk-loop — export a file, like losetup

The backend a real user is more likely to write: positional file I/O, sparse
allocation, discard that punches holes and actually returns space to the
filesystem, and an explicit answer to the durability question above.

**Unrun kernel/guest example.** The offline documentation check does not execute this recipe.

```bash
make build
sudo ./bin/ublk-loop --file=/var/tmp/disk.img --size=1G   # creates a sparse file
sudo ./bin/ublk-loop --file=/var/tmp/disk.img --sync      # O_DSYNC, write-through
sudo ./bin/ublk-loop --file=/var/tmp/disk.img --read-only
```

Both examples use only the public API, so they compile the same way outside this
repository. `scripts/vm-loop-e2e.sh` is their test.
The [file backend guide](ublk-loop/README.md) states the persistence contract
and the evidence required to qualify a particular binary.

## Teardown

Both examples share one non-obvious shutdown rule, and copying it matters:

**Always call `Close()` and check its error.** Cancelling the serving context
stops the device gracefully, but it discards the error from that stop and leaves
the device registered. The kernel drains in-flight I/O before `STOP_DEV`
returns, and the queues keep serving until it has.

### Compression lab — offline, without root

```sh
out=${DOCS_EXAMPLE_OUT:-../docs-output}
nice -n 10 go run -p 2 ./examples/ublk-mem --demo --demo-dir="$out/compression"
```

This is an **in-memory backend demo**. It calls the existing RAM and zip backends
without creating a device or accessing `/dev`, using privileges or connecting to
the network. No additional compression dependency is needed. `--demo` returns
before serving or cleanup mode; its fixed workload ignores serving flags such as
`--size` and `--zip`. Serving without `--demo` works as before.

The same deterministic 32 MiB disk receives zeros, repeated text, seeded random
bytes (seed 1016), 34 partial overwrites across chunk boundaries and at the disk
ends, a partial discard with unaligned edges, and a full discard. Each backend
replays the stream independently against a plain byte-slice shadow. Every phase
reads and checks all 32 MiB; any mismatch, short I/O or stored all-zero zip chunk
fails the command. The self-contained HTML has stage playback, a stage selector,
RAM/Zip toggles and a 512-chunk map. `report.json` records exact bytes, per-stage
shadow hashes, verification counts, ratios and nearest-rank p50/p99 latency with
sample counts. `make demo-compression DEMO_DIR=some-directory` selects the output.

The output directory is reserved for `index.html` and `report.json`; unrelated
entries are rejected and preserved. Both artifacts are prepared before an atomic
directory exchange on Linux. A failed write preserves the previous pair. The
filesystem must support `renameat2` with `RENAME_EXCHANGE`; there is no partial
publication fallback. Use one publisher at a time. This does not promise crash
durability.

Stored payload is the sum of compressed slice **lengths**; allocated payload is
their **capacities**, including unused backing storage. Neither includes locks,
slice metadata or compression pools. All-zero zip chunks have no payload or
capacity, and full discard returns both counters to zero. Plain RAM retains its
32 MiB allocation after discard. Logical/payload is JSON `null` at zero payload;
payload/logical remains zero. Go HeapAlloc and Linux peak RSS are separate,
process-wide snapshots including shadow data, inputs, pools and garbage; they
need not fall after discard. RSS is a high-water mark across both backend runs.

Latency measures sequential backend calls with a monotonic wall clock. Read
samples are full-disk verification reads. User/system CPU deltas cover mutation
batches, excluding data generation, shadow replay and verification. These include
instrumentation and scheduling noise, and are **not block-device IOPS** or
persistence, filesystem, kernel-device or durability measurements. Real ublk
integration gates still require a separately prepared device or disposable guest.
