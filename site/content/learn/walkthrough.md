---
title: "Offline walkthrough and real-device checklist"
weight: 20
---

## Scope and prerequisites

Try a file backend, RAM compression and copy-on-write snapshots from a
[go-ublk checkout](/go-ublk/source-installation/). Run the commands from the
repository root. The exercises use regular files and run without elevated
privileges.

## File contract

The existing `examples/ublk-loop/loop.go` implements positional file reads and
writes and maps Flush to file Sync. Its tests create their own regular scratch
files, check round trips and verify flush/close behavior. The integration program
in `main.go` is the complete serving example; it is compiled but never started
by this walkthrough.

```sh
go test -p 2 -count=1 -v ./examples/ublk-loop
```

Look for TestLoopRoundTrip, TestFlush, TestCloseSyncsDataToDisk and
TestSyncWritesO_DSYNC. These cover backend methods and file reopening. They do
not demonstrate a kernel-originated FLUSH or survival of hardware power loss.
Answer the trace questions in [one request](/learn/one-request/) while reading
`loop.go`: the backend receives byte offsets, shares no seek offset, and does not
own the device object that will eventually call it.

## Compression lab

Run the existing offline experiment, which branches before device setup:

```sh
out=${DOCS_EXAMPLE_OUT:-../docs-output}
go run -p 2 ./examples/ublk-mem --demo --demo-dir="$out/compression"
go test -p 2 -count=1 ./examples/ublk-mem
```

Open `../docs-output/compression/index.html`. Compare repeated data with the
seeded payloads. The JSON report contains byte-integrity results and payload
allocation counters. Allocation ratios describe this fixed experiment only;
they are neither total resident memory nor a throughput benchmark. The lab's
shadow checks and deliberate-corruption tests are already in this repository.

## Snapshot playground

```sh
out=${DOCS_EXAMPLE_OUT:-../docs-output}
go run -p 2 ./examples/ublk-snapshot -out "$out/snapshots"
go test -p 2 -count=1 ./examples/ublk-snapshot
```

Open `../docs-output/snapshots/diff.html`. A is frozen; B and C are writable forks.
Compare A→B and A→C. B changes blocks 7, 8, 128 and 2048; C changes 1024, 1025
and 2048. The receipt's hashes and exact byte differences are checked by the
existing tests. After closing all views, no page payload remains reachable.
This is ephemeral copy-on-write, not persistent snapshots or kernel recovery.

**Checkpoint.** Why can closing A leave B usable? **Answer.** The forks retain
their own page mappings; shared payload references outlive a particular view.
The playground's family-wide lock also makes cloning atomic with respect to
writes. This is an example backend ownership rule, separate from request tags.

## Build and inspect the local site

```sh
out=${DOCS_EXAMPLE_OUT:-../docs-output}
"${HUGO:-hugo}" --source site --destination "$out/site" --noBuildLock --minify --panicOnWarning
python3 site/check-links.py "$out/site"
```

Open the generated site in `../docs-output/site/`. Set `DOCS_EXAMPLE_OUT`
to choose a different directory. See [what the examples cover](/learn/validation/).

<h2 id="guest-handoff-requirements-still-to-execute">Real-device checklist</h2>

Use a disposable Linux VM. Record its kernel and the versions of the source
and compiler before running these checks.

1. Verify guest identity and exclusivity. Reserve a unique scratch directory and
   let the server allocate its own previously unused device ID. Never assume ID 0.
2. Start the pinned file exporter using only a newly created scratch backing file.
   Capture the returned device path and ID from that process; verify they belong
   to this invocation. Do not take a user-supplied raw block path as scratch.
3. Write a fixed pattern at a known aligned range and compare a subsequent read
   with an independent hash or byte oracle. Request a flush and verify backend
   instrumentation actually observed it; show the corresponding successful Sync.
4. Capture errors, negotiated flags and readback. Distinguish flush completion
   from crash/power-loss validation. FUA needs a separate observed request test.
5. Close all clients, stop and delete only the created device while queues can
   drain, close the backing file, and verify that the allocated device is gone.
   Keep scratch artifacts when diagnosis is needed. Never reap all devices.
6. Verify device cleanup after both normal shutdown and failure.
