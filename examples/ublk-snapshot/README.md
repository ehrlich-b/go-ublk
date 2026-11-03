# Time-travel RAM

```sh
out=${DOCS_EXAMPLE_OUT:-../docs-output}
nice -n 10 go run -p 2 ./examples/ublk-snapshot -out "$out/snapshots"
# Open "$out/snapshots/diff.html" locally; no server is needed.
```

An example-only, **ephemeral** copy-on-write backend on the public `ublk.Backend`,
`DiscardBackend` and `WriteZeroesBackend` interfaces. It runs entirely offline:
no control device, elevated privileges, QEMU or mounted filesystem is involved.
The disk is always 16 MiB, divided into 4096 pages of 4 KiB.

The script freezes root A, creates writable forks B/C, mutates them, then takes
frozen B1/C1 checkpoints. The five views share untouched page payloads. The
browser lets you choose a pair, filter by block number, and expand hex previews.
The HTML works without a network; with JavaScript disabled all diffs stay visible.
Use `make demo-snapshots SNAPSHOT_OUT=some-directory` to choose an output directory.

The fixed experiment changes only these blocks (indices start at zero):

| Pair | Changed blocks | Cause |
| --- | --- | --- |
| A → B | 7, 8, 128, 2048 | Cross-page write, full-page discard, branch marker |
| A → C | 1024, 1025, 2048 | Cross-page write, different branch marker |
| B → C | 7, 8, 128, 1024, 1025, 2048 | Union of their byte differences |

`receipt.json` includes full-disk SHA-256 hashes, changed-block/byte counts and
allocation counters. Five views address 83,886,080 logical bytes, backed by only
40,960 distinct payload bytes in this experiment. Reference-weighted payload
bytes count shared mappings repeatedly; distinct payload bytes count each live
allocation once. Shared pages have multiple view references. Zero pages are
holes. These are reachable payload counters, **not RSS or total heap usage**;
Go decides when reclaimed allocations return to the allocator/OS.

`snapshot()` atomically creates an independent read-only view; `fork()` creates
an independent writable view. A single family-wide mutex serializes entire I/O
requests, cloning, hashing, reporting and close. Each changed page gets a fresh
payload, so its previous bytes stay immutable. Refcounts count page mappings,
and deleting the last reference removes that payload from the store. `Close`
drops one view and is idempotent; forks outlive their parent. `Discard` and
`WriteZeroes` zero exactly the requested range, preserving partial-page edges.
Out-of-range writes/discards fail in full. Reads follow `io.ReaderAt` short-read
semantics. Snapshot mutation returns a read-only error, including zero-length
requests. Closed-view I/O fails.

`Flush` only synchronizes access to RAM. This example makes no persistence,
power-loss, mounted-filesystem or kernel recovery claims. HTML/JSON exports are
reports, not persistent disk images. All disk contents disappear on process exit.
There is deliberately no command to attach this backend to a kernel device.

Validation: `make test-snapshots` runs 10,000 seeded cross-page operations against
five independent flat byte-array histories (three frozen, two writable), plus
concurrent read/write/snapshot/drop tests, boundary/error cases, allocation
reclamation and exact diff/HTML/JSON checks. `make test-snapshots-race` repeats
these under the race detector. The example also runs in `make test-unit` and
`make test-race`.

## A small memory accounting reference

Each view has 16,777,216 logical bytes and pages are 4,096 bytes. Reproduce
this device-free example with:

```sh
nice -n 10 go test -p 2 -count=1 -v -run '^TestMemoryReference$' ./examples/ublk-snapshot
```

1. Write one nonzero byte to a new sparse disk, freeze it with `snapshot()`,
   and close the original. Only one page has payload; the other pages are holes.
2. Create a writable `fork()` of the frozen view. Both mappings share that page.
3. Change that byte in the fork, then close the frozen view. Copy-on-write makes
   a whole new page; closing the frozen view removes the old page's last reference.

| State | Logical bytes | Distinct payload bytes | Referenced payload bytes | Shared pages |
| --- | ---: | ---: | ---: | ---: |
| Sparse and freeze | 16,777,216 | 4,096 | 4,096 | 0 |
| Fork | 33,554,432 | 4,096 | 8,192 | 1 |
| One-byte copy-on-write | 33,554,432 | 8,192 | 8,192 | 0 |
| Drop frozen view | 16,777,216 | 4,096 | 4,096 | 0 |

Logical bytes sum the addressable size of live views; they are not resident
memory. Distinct payload counts each reachable page allocation once; referenced
payload counts it once per mapping. A shared page is a distinct allocation with
more than one mapping. Payload counts exclude page maps, allocator overhead and
process RSS, and say nothing about when Go returns memory to the OS. The test
checks these rows and rejects a fixture that substitutes logical size for payload.
