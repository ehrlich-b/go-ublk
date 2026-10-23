---
title: "Offline walkthrough and guest handoff"
weight: 20
---

## Scope and prerequisites

This edition supplies a device-free first lesson using the existing examples at
**b04d520**. Go **1.27.3**, `golang.org/x/sys` **v0.28.0**, Python **3.13.5** and
Hugo **0.134.3** are the documentation check tool versions. The source module
requires Go 1.25 or newer. See [installation](/go-ublk/source-installation/).
Use an output directory outside your source checkout; every command below runs
from the repository root. No elevated privileges are needed.

The **real-device journey is INCOMPLETE**. The documentation check does not open
a control device, create devices, load modules or contact a guest. The separate
`make desk-tutorial-check` deliberately exits nonzero to expose this gap.
Do not interpret offline results as kernel conformance.

## File contract

The existing `examples/ublk-loop/loop.go` implements positional file reads and
writes and maps Flush to file Sync. Its tests create their own regular scratch
files, check round trips and verify flush/close behavior. The integration program
in `main.go` is the complete serving example; it is compiled but never started
by this walkthrough.

```sh
nice -n 10 go test -p 2 -count=1 -v ./examples/ublk-loop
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
nice -n 10 go run -p 2 ./examples/ublk-mem --demo --demo-dir="$out/compression"
nice -n 10 go test -p 2 -count=1 ./examples/ublk-mem
```

Open `../docs-output/compression/index.html`. Compare repeated data with the
seeded payloads. The JSON report contains byte-integrity results and payload
allocation counters. Allocation ratios describe this fixed experiment only;
they are neither total resident memory nor a throughput benchmark. The lab's
shadow checks and deliberate-corruption tests are already in this repository.

## Snapshot playground

```sh
out=${DOCS_EXAMPLE_OUT:-../docs-output}
nice -n 10 go run -p 2 ./examples/ublk-snapshot -out "$out/snapshots"
nice -n 10 go test -p 2 -count=1 ./examples/ublk-snapshot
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
nice -n 10 python3 site/check-links.py "$out/site"
```

These commands build the local site and check links without starting a server.
For the complete offline scope, run `make desk-docs-check DOCS_SCOPE=go-ublk
DESK_OUT=../docs-output HUGO=/absolute/path/to/hugo` on one line. This outer
command executes the fenced examples above; it is orchestration, rather than
another recursively executed example. `DOCS_EXAMPLE_OUT` can select an absolute
output directory for each shell example; the checker assigns a distinct directory
to every example. No generated evidence is written into the source checkout.
See the [validation contract](/learn/validation/) for classifications and gaps.

## Guest handoff: requirements still to execute

A complete fresh-user receipt must come from an **existing disposable local
guest**, identify its kernel and source/compiler versions, and show all of the
following in a captured transcript:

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
6. Record cleanup on both success and injected failure, and record the independent
   assessment of the transcript. A missing step keeps the journey INCOMPLETE.

This is a handoff specification, **not an executable guest runner**. No guest
identity or execution permission is configured here. Existing broad VM helper
scripts are not used because their device assumptions and global cleanup do not
satisfy the ownership constraints of this lesson.
